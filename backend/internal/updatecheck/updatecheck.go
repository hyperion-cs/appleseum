package updatecheck

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"appleseum/backend/internal/httpclient"
	"appleseum/backend/internal/product"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/wire"
)

const (
	defReleaseUrl    = "https://api.github.com/repos/hyperion-cs/appleseum/releases/latest"
	requestTimeout   = 5 * time.Second
	successCacheTtl  = time.Hour
	failureCacheTtl  = 10 * time.Minute
	maxResponseBytes = 262_144
)

// Config configures the GitHub release update checker.
type Config struct {
	ReleaseUrl     string
	CurrentVersion string
	HttpClient     *http.Client
	Now            func() time.Time
	Disabled       bool
}

type semver struct {
	major, minor, patch int
	pre                 string
	hasPre              bool
	normalized          string
}

type releasePayload struct {
	TagName     string `json:"tag_name"`
	PublishedAt string `json:"published_at"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
}

// Service checks GitHub for a newer stable release with bounded caching and ETag reuse.
type Service struct {
	releaseUrl   string
	http         *http.Client
	now          func() time.Time
	disabled     bool
	current      semver
	currentValid bool
	currentRaw   string

	fetchMu sync.Mutex

	mu            sync.Mutex
	hasCache      bool
	lastOk        bool
	checkedAt     time.Time
	latestVersion string
	latestSemver  semver
	publishedAt   string
	etag          string
}

// New creates a release update checker from cfg.
func New(cfg Config) *Service {
	releaseUrl := strings.TrimSpace(cfg.ReleaseUrl)
	if releaseUrl == "" {
		releaseUrl = defReleaseUrl
	}
	currentVer := strings.TrimSpace(cfg.CurrentVersion)
	if currentVer == "" {
		currentVer = product.Version
	}
	parsed, valid := parseSemver(currentVer)
	currentRaw := currentVer
	if valid {
		currentRaw = parsed.normalized
	}
	httpClient := httpclient.New(httpclient.Options{
		Base:      cfg.HttpClient,
		Timeout:   requestTimeout,
		UserAgent: product.UserAgentFor(currentRaw),
	})
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Service{
		releaseUrl:   releaseUrl,
		http:         httpClient,
		now:          now,
		disabled:     cfg.Disabled,
		current:      parsed,
		currentValid: valid,
		currentRaw:   currentRaw,
	}
}

// Check returns whether a newer official release is available, never returning errors to callers.
func (s *Service) Check(ctx context.Context) wire.UpdateStatus {
	if s.disabled || !s.currentValid {
		return wire.UpdateStatus{CurrentVersion: s.currentRaw}
	}

	s.mu.Lock()
	if status, fresh := s.cachedLocked(s.now()); fresh {
		s.mu.Unlock()
		return status
	}
	s.mu.Unlock()

	s.fetchMu.Lock()
	defer s.fetchMu.Unlock()

	s.mu.Lock()
	now := s.now()
	if status, fresh := s.cachedLocked(now); fresh {
		s.mu.Unlock()
		return status
	}
	etag := ""
	if s.latestVersion != "" {
		etag = s.etag
	}
	s.mu.Unlock()

	ok, nextLatest, nextSemver, nextPublishedAt, nextEtag := s.fetchLatest(ctx, etag)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.hasCache = true
	s.checkedAt = s.now()
	if !ok {
		s.lastOk = false
		return wire.UpdateStatus{CurrentVersion: s.currentRaw}
	}
	s.lastOk = true
	if nextLatest != "" {
		s.latestVersion = nextLatest
		s.latestSemver = nextSemver
		s.publishedAt = nextPublishedAt
	}
	if nextEtag != "" {
		s.etag = nextEtag
	}
	return s.statusLocked()
}

func (s *Service) cachedLocked(now time.Time) (wire.UpdateStatus, bool) {
	if !s.hasCache {
		return wire.UpdateStatus{}, false
	}
	ttl := failureCacheTtl
	if s.lastOk {
		ttl = successCacheTtl
	}
	if now.Sub(s.checkedAt) >= ttl {
		return wire.UpdateStatus{}, false
	}
	return s.statusLocked(), true
}

func (s *Service) statusLocked() wire.UpdateStatus {
	if !s.lastOk || !isSemverNewer(s.latestSemver, s.current) {
		return wire.UpdateStatus{CurrentVersion: s.currentRaw}
	}
	return wire.UpdateStatus{
		Available:      true,
		CurrentVersion: s.currentRaw,
		LatestVersion:  s.latestVersion,
		PublishedAt:    s.publishedAt,
	}
}

func (s *Service) fetchLatest(ctx context.Context, etag string) (ok bool, latest string, parsed semver, publishedAt, nextEtag string) {
	status := 0
	logErr := "none"
	available := false
	outcome := ""
	defer func() {
		switch {
		case outcome != "":
			rawlog.Log("updatecheck status=%d outcome=%s error=%s", status, outcome, logErr)
		case status == http.StatusOK && logErr == "none":
			rawlog.Log("updatecheck status=200 available=%t error=none", available)
		default:
			rawlog.Log("updatecheck status=%d error=%s", status, logErr)
		}
	}()

	reqCtx, cancel := context.WithTimeout(rawlog.TraceHttp(ctx, "updatecheck"), requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, s.releaseUrl, nil)
	if err != nil {
		logErr = rawlog.Error(err)
		return false, "", semver{}, "", ""
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := s.http.Do(req)
	if err != nil {
		logErr = rawlog.Error(err)
		return false, "", semver{}, "", ""
	}
	defer resp.Body.Close()

	status = resp.StatusCode
	switch status {
	case http.StatusNotModified:
		outcome = "not_modified"
		return true, "", semver{}, "", strings.TrimSpace(resp.Header.Get("ETag"))
	case http.StatusOK:
	default:
		logErr = "http_status"
		return false, "", semver{}, "", ""
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		logErr = rawlog.Error(err)
		return false, "", semver{}, "", ""
	}
	if len(body) > maxResponseBytes {
		outcome = "body_too_large"
		logErr = "body_too_large"
		return false, "", semver{}, "", ""
	}
	var payload releasePayload
	if err := json.Unmarshal(body, &payload); err != nil {
		logErr = rawlog.Error(err)
		return false, "", semver{}, "", ""
	}
	if payload.Draft || payload.Prerelease {
		logErr = "ignored_release"
		return false, "", semver{}, "", ""
	}
	parsed, valid := parseReleaseTag(payload.TagName)
	if !valid {
		logErr = "invalid_tag"
		return false, "", semver{}, "", ""
	}
	available = isSemverNewer(parsed, s.current)
	return true, parsed.normalized, parsed, strings.TrimSpace(payload.PublishedAt), strings.TrimSpace(resp.Header.Get("ETag"))
}

func parseReleaseTag(raw string) (semver, bool) {
	s := strings.TrimSpace(raw)
	prefix := product.Name + "-"
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		s = s[len(prefix):]
	}
	return parseSemver(s)
}

func parseSemver(raw string) (semver, bool) {
	s := strings.TrimSpace(raw)
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		s = s[1:]
	}
	s, _, _ = strings.Cut(s, "+")
	core, pre, hasPre := strings.Cut(s, "-")
	if hasPre && pre == "" {
		return semver{}, false
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	var nums [3]int
	for i, part := range parts {
		if !isDigits(part) {
			return semver{}, false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return semver{}, false
		}
		nums[i] = n
	}
	normalized := fmt.Sprintf("%d.%d.%d", nums[0], nums[1], nums[2])
	if hasPre {
		normalized += "-" + pre
	}
	return semver{
		major:      nums[0],
		minor:      nums[1],
		patch:      nums[2],
		pre:        pre,
		hasPre:     hasPre,
		normalized: normalized,
	}, true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isSemverNewer(latest, current semver) bool {
	if latest.major != current.major {
		return latest.major > current.major
	}
	if latest.minor != current.minor {
		return latest.minor > current.minor
	}
	if latest.patch != current.patch {
		return latest.patch > current.patch
	}
	return !latest.hasPre && current.hasPre
}
