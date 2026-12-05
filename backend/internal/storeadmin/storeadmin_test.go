package storeadmin

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit/ipa"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/storeindex"
	"appleseum/backend/internal/wire"
)

type mockGithubServer struct {
	mu              sync.Mutex
	expectedTok     string
	nextRelId       int64
	nextAssetId     int64
	releases        []githubRelease
	assetBodies     map[int64][]byte
	cdnAuthLeaks    int
	emptyRepo       bool
	patchFailStatus int
	patchFailBody   string
	lastMakeLatest  string
	apiSrv          *httptest.Server
	cdnSrv          *httptest.Server
}

func newMockGithubServer(t *testing.T, expectedTok string) *mockGithubServer {
	t.Helper()
	m := &mockGithubServer{
		expectedTok: expectedTok,
		nextRelId:   100,
		nextAssetId: 1_000,
		assetBodies: make(map[int64][]byte),
	}
	m.cdnSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			m.mu.Lock()
			m.cdnAuthLeaks++
			m.mu.Unlock()
		}
		idStr := strings.TrimPrefix(r.URL.Path, "/cdn/")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		m.mu.Lock()
		body, ok := m.assetBodies[id]
		m.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(m.cdnSrv.Close)

	m.apiSrv = httptest.NewServer(http.HandlerFunc(m.handleApi))
	t.Cleanup(m.apiSrv.Close)
	return m
}

func (m *mockGithubServer) handleApi(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	if auth != "" && auth != "Bearer "+m.expectedTok {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
		return
	}

	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/user":
		if auth == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeMockJson(w, http.StatusOK, githubUserInfo{Login: "store-maintainer"})

	case r.Method == http.MethodGet && path == "/repos/hyperion-cs/appleseum-store":
		if auth == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeMockJson(w, http.StatusOK, githubRepoInfo{
			FullName:    "hyperion-cs/appleseum-store",
			Permissions: githubRepoPermissions{Push: true, Pull: true},
		})

	case r.Method == http.MethodGet && path == "/repos/hyperion-cs/appleseum-store/branches":
		m.mu.Lock()
		empty := m.emptyRepo
		m.mu.Unlock()
		if empty {
			writeMockJson(w, http.StatusOK, []any{})
			return
		}
		writeMockJson(w, http.StatusOK, []map[string]string{{"name": "main"}})

	case r.Method == http.MethodGet && path == "/repos/hyperion-cs/appleseum-store/releases":
		m.mu.Lock()
		var out []githubRelease
		for _, rel := range m.releases {
			if rel.Draft && auth == "" {
				continue
			}
			cp := rel
			cp.Assets = append([]githubAsset(nil), rel.Assets...)
			out = append(out, cp)
		}
		m.mu.Unlock()
		writeMockJson(w, http.StatusOK, out)

	case r.Method == http.MethodPost && path == "/repos/hyperion-cs/appleseum-store/releases":
		if auth == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			TagName string `json:"tag_name"`
			Name    string `json:"name"`
			Body    string `json:"body"`
			Draft   bool   `json:"draft"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		m.nextRelId++
		rel := githubRelease{
			Id:        m.nextRelId,
			TagName:   req.TagName,
			Name:      req.Name,
			Body:      req.Body,
			Draft:     req.Draft,
			HtmlUrl:   m.apiSrv.URL + "/releases/tag/" + req.TagName,
			UploadUrl: fmt.Sprintf("%s/upload/%d{?name,label}", m.apiSrv.URL, m.nextRelId),
		}
		m.releases = append([]githubRelease{rel}, m.releases...)
		m.mu.Unlock()
		writeMockJson(w, http.StatusCreated, rel)

	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/repos/hyperion-cs/appleseum-store/releases/"):
		if auth == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		idStr := strings.TrimPrefix(path, "/repos/hyperion-cs/appleseum-store/releases/")
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var req struct {
			TagName    string `json:"tag_name"`
			Name       string `json:"name"`
			Body       string `json:"body"`
			Draft      *bool  `json:"draft"`
			MakeLatest string `json:"make_latest"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		if req.Draft != nil && !*req.Draft {
			m.lastMakeLatest = req.MakeLatest
			if m.emptyRepo {
				m.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"Validation Failed","errors":[{"resource":"Release","code":"invalid","field":"target_commitish"}]}`))
				return
			}
			if m.patchFailStatus != 0 {
				failStatus := m.patchFailStatus
				failBody := m.patchFailBody
				m.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(failStatus)
				_, _ = w.Write([]byte(failBody))
				return
			}
		}
		var updated githubRelease
		found := false
		for i := range m.releases {
			if m.releases[i].Id != id {
				continue
			}
			m.releases[i].TagName = req.TagName
			m.releases[i].Name = req.Name
			m.releases[i].Body = req.Body
			if req.Draft != nil {
				m.releases[i].Draft = *req.Draft
			}
			m.releases[i].HtmlUrl = m.apiSrv.URL + "/releases/tag/" + req.TagName
			updated = m.releases[i]
			found = true
			break
		}
		m.mu.Unlock()
		if !found {
			http.NotFound(w, r)
			return
		}
		writeMockJson(w, http.StatusOK, updated)

	case r.Method == http.MethodPost && strings.HasPrefix(path, "/upload/"):
		if auth == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		idStr := strings.TrimPrefix(path, "/upload/")
		relId, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		name := r.URL.Query().Get("name")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		var asset githubAsset
		found := false
		for i := range m.releases {
			if m.releases[i].Id != relId {
				continue
			}
			for _, existing := range m.releases[i].Assets {
				if existing.Name == name {
					m.mu.Unlock()
					w.WriteHeader(http.StatusUnprocessableEntity)
					return
				}
			}
			m.nextAssetId++
			assetId := m.nextAssetId
			m.assetBodies[assetId] = body
			asset = githubAsset{
				Id:                 assetId,
				Name:               name,
				Size:               int64(len(body)),
				Url:                fmt.Sprintf("%s/repos/hyperion-cs/appleseum-store/releases/assets/%d", m.apiSrv.URL, assetId),
				BrowserDownloadUrl: fmt.Sprintf("%s/cdn/%d", m.cdnSrv.URL, assetId),
			}
			m.releases[i].Assets = append(m.releases[i].Assets, asset)
			found = true
			break
		}
		m.mu.Unlock()
		if !found {
			http.NotFound(w, r)
			return
		}
		writeMockJson(w, http.StatusCreated, asset)

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/hyperion-cs/appleseum-store/releases/assets/"):
		idStr := strings.TrimPrefix(path, "/repos/hyperion-cs/appleseum-store/releases/assets/")
		assetId, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("%s/cdn/%d", m.cdnSrv.URL, assetId), http.StatusFound)

	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/repos/hyperion-cs/appleseum-store/releases/assets/"):
		if auth == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		idStr := strings.TrimPrefix(path, "/repos/hyperion-cs/appleseum-store/releases/assets/")
		assetId, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		for i := range m.releases {
			for j, a := range m.releases[i].Assets {
				if a.Id == assetId {
					m.releases[i].Assets = append(m.releases[i].Assets[:j], m.releases[i].Assets[j+1:]...)
					break
				}
			}
		}
		delete(m.assetBodies, assetId)
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	default:
		http.NotFound(w, r)
	}
}

func writeMockJson(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func TestStoreAdminFullLifecycle(t *testing.T) {
	const pat = "github_pat_synthetic_store_admin_token"
	ctx := context.Background()
	mockGh := newMockGithubServer(t, pat)

	curNow := time.Date(2_026, time.December, 4, 12, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	localKey := bytes.Repeat([]byte{0x42}, 32)

	// Synthetic inspector inspects real ZIP contents (sinf traces, tail manifest, icon, metadata marker)
	// while bypassing Apple Root CA certificate requirement.
	inspectFn := syntheticZipInspector(t)

	svc, err := New(Config{
		DataDir:    dataDir,
		LocalKey:   localKey,
		ApiBaseUrl: mockGh.apiSrv.URL,
		Now:        func() time.Time { return curNow },
		InspectFn:  inspectFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Real Apple-unsigned IPA rejection check via defInspectIpa.
	unsignedIpa := writeTestZipFile(t, filepath.Join(t.TempDir(), "unsigned.ipa"), []zipEntrySpec{
		{name: "Payload/Bad.app/Info.plist", body: []byte(`<plist><dict><key>CFBundleIdentifier</key><string>com.bad</string><key>CFBundleVersion</key><string>1</string><key>CFBundleExecutable</key><string>Bad</string></dict></plist>`)},
		{name: "Payload/Bad.app/Bad", body: []byte("not-macho")},
	})
	realRes, _, err := inspectCandidate(unsignedIpa, storeindex.Index{}, false, nil)
	if err != nil || realRes.Valid || len(realRes.Errors) == 0 {
		t.Fatalf("expected defInspectIpa to reject invalid IPA, got valid=%v errors=%v err=%v", realRes.Valid, realRes.Errors, err)
	}

	// Rejected token must fail verification without being persisted.
	badChk, err := svc.SetToken(ctx, "hyperion-cs", "appleseum-store", "invalid-pat")
	if err != nil || badChk.Ok || badChk.CanWrite {
		t.Fatalf("expected invalid token rejection, got chk=%+v err=%v", badChk, err)
	}
	beforeSave, err := svc.Overview(ctx, "hyperion-cs", "appleseum-store")
	if err != nil || beforeSave.HasToken || beforeSave.TokenSource != wire.StoreTokenNone {
		t.Fatalf("expected invalid token not to be persisted: %+v err=%v", beforeSave, err)
	}
	if _, err := svc.Sync(ctx, "hyperion-cs", "appleseum-store"); !errors.Is(err, fault.StoreTokenRequired) {
		t.Fatalf("expected StoreTokenRequired on Sync without token, got %v", err)
	}

	// Token management: never leaked in Overview or plaintext store.db.
	chk, err := svc.SetToken(ctx, "hyperion-cs", "appleseum-store", pat)
	if err != nil || !chk.Ok || !chk.CanWrite || chk.Login != "store-maintainer" {
		t.Fatalf("SetToken check failed: %+v err=%v", chk, err)
	}
	storeDbRaw, err := os.ReadFile(filepath.Join(dataDir, "store-admin", "hyperion-cs__appleseum-store", "store.db"))
	if err != nil || bytes.Contains(storeDbRaw, []byte(pat)) {
		t.Fatalf("plaintext PAT found in store.db or read err=%v", err)
	}

	ov, err := svc.Sync(ctx, "hyperion-cs", "appleseum-store")
	if err != nil {
		t.Fatal(err)
	}
	ovJson, _ := json.Marshal(ov)
	if bytes.Contains(ovJson, []byte(pat)) || !ov.HasToken || ov.TokenSource != wire.StoreTokenDb {
		t.Fatalf("unexpected overview token state: %s", string(ovJson))
	}

	// Dirty IPA (has .sinf + non-tail AppleseumManifest.json) triggers warnings on CheckIpa and auto-repack on AddIpa.
	iconAlpha := makeTestPngBytes(t, color.NRGBA{R: 0x11, G: 0x88, B: 0xee, A: 0xff})
	iconBeta := makeTestPngBytes(t, color.NRGBA{R: 0xdd, G: 0x33, B: 0x44, A: 0xff})

	dirtyAlpha := buildSyntheticStoreIpa(t, syntheticIpaSpec{
		bundleId:   "com.example.alpha",
		appId:      100_001,
		name:       "Alpha App",
		artistName: "Alpha LLC",
		version:    "1.0.0",
		build:      "100",
		minimumOs:  "15.0",
		releasedAt: "2024-11-18T14:25:00Z",
		cdHash:     strings.Repeat("a1", 20),
		iconPng:    iconAlpha,
		withSinf:   true,
		tailFirst:  true, // puts manifest before CodeResources -> needs repack!
	})
	checkAlpha, err := svc.CheckIpa(ctx, "hyperion-cs", "appleseum-store", dirtyAlpha, false)
	if err != nil || !checkAlpha.Valid || !checkAlpha.NeedsRepack || len(checkAlpha.Warnings) == 0 || checkAlpha.ReleasedAt != "2024-11-18T14:25:00Z" {
		t.Fatalf("expected valid dirty IPA with repack warning and releasedAt, got %+v err=%v", checkAlpha, err)
	}

	ov, err = svc.AddIpa(ctx, "hyperion-cs", "appleseum-store", dirtyAlpha, wire.StoreAddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !ov.HasLocalChanges || ov.PendingUploads != 1 || ov.DraftReleaseId != "2026-12-04-001" || len(ov.Index.Apps) != 1 {
		t.Fatalf("unexpected overview after local AddIpa 1: %+v", ov)
	}
	if got := ov.Index.Apps[0].Versions[0].ReleasedAt; got != "2024-11-18T14:25:00Z" {
		t.Fatalf("expected ReleasedAt preserved across repack, got %q", got)
	}
	mockGh.mu.Lock()
	relCountBeforePush := len(mockGh.releases)
	mockGh.mu.Unlock()
	if relCountBeforePush != 0 {
		t.Fatalf("expected zero GitHub releases before PushDraft, got %d", relCountBeforePush)
	}

	// Duplicate cdHash must fail with StoreDuplicateCdHash.
	if _, err := svc.AddIpa(ctx, "hyperion-cs", "appleseum-store", dirtyAlpha, wire.StoreAddOptions{AllowSameVersion: true}); !errors.Is(err, fault.StoreDuplicateCdHash) {
		t.Fatalf("expected StoreDuplicateCdHash, got %v", err)
	}

	// Same (bundleId, version, build) with different cdHash fails unless AllowSameVersion=true.
	altAlpha := buildSyntheticStoreIpa(t, syntheticIpaSpec{
		bundleId:   "com.example.alpha",
		appId:      100_001,
		name:       "Alpha App",
		artistName: "Alpha LLC",
		version:    "1.0.0",
		build:      "100",
		minimumOs:  "15.0",
		cdHash:     strings.Repeat("a2", 20),
		iconPng:    iconAlpha,
	})
	if _, err := svc.AddIpa(ctx, "hyperion-cs", "appleseum-store", altAlpha, wire.StoreAddOptions{}); !errors.Is(err, fault.StoreDuplicateVersion) {
		t.Fatalf("expected StoreDuplicateVersion, got %v", err)
	}
	if ov, err = svc.AddIpa(ctx, "hyperion-cs", "appleseum-store", altAlpha, wire.StoreAddOptions{AllowSameVersion: true}); err != nil {
		t.Fatal(err)
	}
	if len(ov.Index.Apps[0].Versions) != 2 || ov.PendingUploads != 2 || ov.HasDraft || ov.DraftUrl != "" {
		t.Fatalf("expected 2 versions, 2 pending uploads, and no remote draft URL yet, got %+v", ov)
	}

	// Remove one locally staged version -> must clean its staged file and decrement PendingUploads.
	if ov, err = svc.RemoveVersion(ctx, "hyperion-cs", "appleseum-store", "com.example.alpha", strings.Repeat("a2", 20)); err != nil {
		t.Fatal(err)
	}
	if len(ov.Index.Apps[0].Versions) != 1 || ov.PendingUploads != 1 {
		t.Fatalf("expected 1 version and 1 pending upload after local removal, got %+v", ov)
	}

	cleanBeta := buildSyntheticStoreIpa(t, syntheticIpaSpec{
		bundleId:   "ru.example.beta",
		appId:      200_002,
		name:       "Beta App",
		artistName: "Beta LLC",
		version:    "2.0",
		build:      "20",
		minimumOs:  "16.0",
		cdHash:     strings.Repeat("b1", 20),
		iconPng:    iconBeta,
	})
	if ov, err = svc.SaveTag(ctx, "hyperion-cs", "appleseum-store", wire.StoreTagSaveRequest{
		Name:    "Alpha Suite",
		Color:   storeindex.TagColorPurple,
		Weight:  50,
		Aliases: []string{"Alpha", "Beta"},
		Apps:    []string{"com.example.alpha"},
	}); err != nil {
		t.Fatal(err)
	}
	if len(ov.Index.Tags) != 1 || !storeindex.ValidTagId(ov.Index.Tags[0].Id) || ov.Index.Tags[0].Color != storeindex.TagColorPurple || ov.Index.Tags[0].Weight != 50 {
		t.Fatalf("expected valid UUIDv4 purple tag with weight 50 for Alpha Suite, got %+v", ov.Index.Tags)
	}
	alphaTagId := ov.Index.Tags[0].Id
	if ov, err = svc.AddIpa(ctx, "hyperion-cs", "appleseum-store", cleanBeta, wire.StoreAddOptions{TagIds: []string{alphaTagId}}); err != nil {
		t.Fatal(err)
	}
	if ov, err = svc.SaveTag(ctx, "hyperion-cs", "appleseum-store", wire.StoreTagSaveRequest{
		Id:      alphaTagId,
		Name:    "Alpha Suite Renamed",
		Color:   storeindex.TagColorGreen,
		Aliases: []string{"Alpha", "Beta"},
		Apps:    []string{"com.example.alpha", "ru.example.beta"},
	}); err != nil {
		t.Fatal(err)
	}
	if ov.Index.Tags[0].Id != alphaTagId || ov.Index.Tags[0].Name != "Alpha Suite Renamed" || ov.Index.Tags[0].Color != storeindex.TagColorGreen {
		t.Fatalf("expected tag rename/color update preserving id %q, got %+v", alphaTagId, ov.Index.Tags[0])
	}
	if ov, err = svc.SaveTag(ctx, "hyperion-cs", "appleseum-store", wire.StoreTagSaveRequest{
		Id:      alphaTagId,
		Name:    "Alpha Suite",
		Color:   storeindex.TagColorPurple,
		Aliases: []string{"Alpha", "Beta"},
		Apps:    []string{"com.example.alpha", "ru.example.beta"},
	}); err != nil {
		t.Fatal(err)
	}
	// UpdateApp edits display name and private search aliases while preserving public tags.
	if ov, err = svc.UpdateApp(ctx, "hyperion-cs", "appleseum-store", "ru.example.beta", wire.StoreAppUpdateRequest{
		Name:    "Beta Manual Name",
		Tags:    []string{alphaTagId},
		Aliases: []string{"Beta Private"},
	}); err != nil {
		t.Fatal(err)
	}
	betaApp, _, ok := storeindex.FindApp(*ov.Index, "ru.example.beta")
	if !ok || betaApp.Name != "Beta Manual Name" || len(betaApp.Aliases) != 1 || betaApp.Aliases[0] != "Beta Private" || len(betaApp.Tags) != 1 {
		t.Fatalf("unexpected app after UpdateApp: %+v", betaApp)
	}

	// Publish must reject while unsynced local changes exist.
	if _, err := svc.Publish(ctx, "hyperion-cs", "appleseum-store"); !errors.Is(err, fault.StoreLocalChanges) {
		t.Fatalf("expected StoreLocalChanges before PushDraft, got %v", err)
	}

	// Explicit PushDraft uploads all staged IPAs and clears local dirty state & temporary IPA files.
	if ov, err = svc.PushDraft(ctx, "hyperion-cs", "appleseum-store"); err != nil {
		t.Fatal(err)
	}
	if !ov.HasDraft || ov.HasLocalChanges || ov.PendingUploads != 0 || ov.DraftTag != "2026-12-04-001" || ov.DraftUrl == "" {
		t.Fatalf("unexpected overview after PushDraft: %+v", ov)
	}
	stagedLeft, err := os.ReadDir(filepath.Join(dataDir, "store-admin", "hyperion-cs__appleseum-store", "ipa"))
	if err != nil || len(stagedLeft) != 0 {
		t.Fatalf("expected local ipa/ dir empty after PushDraft, got len=%d err=%v", len(stagedLeft), err)
	}

	// Advance clock to next day before Publish -> draft must retag to 2026-12-05-001.
	curNow = curNow.Add(24 * time.Hour)
	pub1, err := svc.Publish(ctx, "hyperion-cs", "appleseum-store")
	if err != nil {
		t.Fatal(err)
	}
	if pub1.ReleaseId != "2026-12-05-001" || pub1.Url == "" {
		t.Fatalf("expected retagged publish 2026-12-05-001 with URL, got %+v", pub1)
	}
	ovAfterPub, err := svc.Overview(ctx, "hyperion-cs", "appleseum-store")
	if err != nil || ovAfterPub.HasDraft || ovAfterPub.DraftUrl != "" || ovAfterPub.LatestUrl != pub1.Url {
		t.Fatalf("unexpected overview after Publish: %+v err=%v", ovAfterPub, err)
	}

	// Verify published release 1 assets & index.yaml & SHA256SUMS.
	mockGh.mu.Lock()
	rel1 := mockGh.releases[0]
	var rel1IpaCount int
	var rel1IndexBytes, rel1IconsBytes, rel1SumsBytes []byte
	for _, a := range rel1.Assets {
		switch {
		case a.Name == storeindex.IndexArchiveFilename:
			rel1IndexBytes = mockGh.assetBodies[a.Id]
		case a.Name == storeindex.IconsArchiveFilename:
			rel1IconsBytes = mockGh.assetBodies[a.Id]
		case a.Name == storeindex.ChecksumsFilename:
			rel1SumsBytes = mockGh.assetBodies[a.Id]
		case strings.HasSuffix(a.Name, ".ipa"):
			rel1IpaCount++
		}
	}
	mockGh.mu.Unlock()
	if rel1.Draft || rel1.TagName != "2026-12-05-001" || rel1IpaCount != 2 {
		t.Fatalf("unexpected published release 1: draft=%v tag=%q ipas=%d", rel1.Draft, rel1.TagName, rel1IpaCount)
	}
	idx1, err := storeindex.ReadIndexZip(rel1IndexBytes)
	if err != nil || idx1.ReleaseId != "2026-12-05-001" || len(idx1.Apps) != 2 {
		t.Fatalf("unexpected published index 1: err=%v idx=%+v", err, idx1)
	}
	icons1, err := storeindex.ReadIconsZip(rel1IconsBytes)
	if err != nil || len(icons1) != 2 {
		t.Fatalf("unexpected published icons 1: len=%d err=%v", len(icons1), err)
	}
	if !strings.Contains(string(rel1SumsBytes), "  index.zip\n") || !strings.Contains(string(rel1SumsBytes), "  icons.zip\n") {
		t.Fatalf("missing archive entries in SHA256SUMS:\n%s", string(rel1SumsBytes))
	}

	// Cycle 2: Sync, then remove published version ru.example.beta locally, PushDraft, and Publish.
	if _, err := svc.Sync(ctx, "hyperion-cs", "appleseum-store"); err != nil {
		t.Fatal(err)
	}
	ov2, err := svc.RemoveVersion(ctx, "hyperion-cs", "appleseum-store", "ru.example.beta", strings.Repeat("b1", 20))
	if err != nil {
		t.Fatal(err)
	}
	if !ov2.HasLocalChanges || ov2.HasDraft || len(ov2.Index.Apps) != 1 || len(ov2.Index.Apps[0].Tags) != 1 || ov2.Index.Apps[0].Tags[0] != alphaTagId {
		t.Fatalf("unexpected overview after local published version removal: %+v", ov2)
	}
	if !strings.HasPrefix(ov2.Index.Apps[0].Versions[0].File.Path, "2026-12-05-001/") {
		t.Fatalf("expected published alpha path to remain on 2026-12-05-001, got %q", ov2.Index.Apps[0].Versions[0].File.Path)
	}
	if !strings.Contains(ov2.ReleaseNotes, "### Removed") || !strings.Contains(ov2.ReleaseNotes, "`ru.example.beta`") {
		t.Fatalf("expected removed version in release notes:\n%s", ov2.ReleaseNotes)
	}
	if _, err := svc.Publish(ctx, "hyperion-cs", "appleseum-store"); !errors.Is(err, fault.StoreLocalChanges) {
		t.Fatalf("expected StoreLocalChanges before second PushDraft, got %v", err)
	}
	ov2, err = svc.PushDraft(ctx, "hyperion-cs", "appleseum-store")
	if err != nil || !ov2.HasDraft || ov2.HasLocalChanges {
		t.Fatalf("unexpected overview after second PushDraft: err=%v ov=%+v", err, ov2)
	}
	pub2, err := svc.Publish(ctx, "hyperion-cs", "appleseum-store")
	if err != nil || pub2.ReleaseId != "2026-12-05-002" {
		t.Fatalf("unexpected second publish: %+v err=%v", pub2, err)
	}

	// Out-of-band remote change before PushDraft must fail with StoreSyncConflict.
	if _, err := svc.DeleteTag(ctx, "hyperion-cs", "appleseum-store", alphaTagId); err != nil {
		t.Fatal(err)
	}
	mockGh.mu.Lock()
	mockGh.releases = append([]githubRelease{{Id: 999, TagName: "2026-12-05-099", Draft: true}}, mockGh.releases...)
	mockGh.mu.Unlock()
	if _, err := svc.PushDraft(ctx, "hyperion-cs", "appleseum-store"); !errors.Is(err, fault.StoreSyncConflict) {
		t.Fatalf("expected StoreSyncConflict when GitHub changed remotely, got %v", err)
	}
	mockGh.mu.Lock()
	mockGh.releases = mockGh.releases[1:]
	mockGh.mu.Unlock()

	mockGh.mu.Lock()
	var rel2IconsBytes []byte
	for _, a := range mockGh.releases[0].Assets {
		if a.Name == storeindex.IconsArchiveFilename {
			rel2IconsBytes = mockGh.assetBodies[a.Id]
		}
	}
	// Release 1 still intact with 2 IPAs.
	var rel1CheckIpas int
	for _, a := range mockGh.releases[1].Assets {
		if strings.HasSuffix(a.Name, ".ipa") {
			rel1CheckIpas++
		}
	}
	leaks := mockGh.cdnAuthLeaks
	mockGh.mu.Unlock()

	icons2, err := storeindex.ReadIconsZip(rel2IconsBytes)
	if err != nil || len(icons2) != 1 {
		t.Fatalf("expected orphan icon pruned in release 2 icons.zip, got len=%d err=%v", len(icons2), err)
	}
	if rel1CheckIpas != 2 {
		t.Fatalf("expected release 1 to stay immutable with 2 IPAs, got %d", rel1CheckIpas)
	}
	if leaks != 0 {
		t.Fatalf("Authorization or Cookie leaked to external CDN redirect %d times", leaks)
	}
}

type syntheticIpaSpec struct {
	bundleId   string
	appId      uint64
	name       string
	artistName string
	version    string
	build      string
	minimumOs  string
	releasedAt string
	cdHash     string
	iconPng    []byte
	withSinf   bool
	tailFirst  bool
}

type zipEntrySpec struct {
	name string
	body []byte
}

func buildSyntheticStoreIpa(t *testing.T, spec syntheticIpaSpec) string {
	t.Helper()
	manifestRaw, err := ipa.EncodePortableManifest([]ipa.PortableSinfRecipe{{
		SinfPath:  "Payload/App.app/SC_Info/App.sinf",
		InnerKey:  bytes.Repeat([]byte{0x11}, 16),
		InnerIviv: bytes.Repeat([]byte{0x22}, 16),
		Righ:      make([]byte, 80),
	}})
	if err != nil {
		t.Fatal(err)
	}
	releasedAtTag := ""
	if spec.releasedAt != "" {
		releasedAtTag = fmt.Sprintf(`<key>releasedAt</key><string>%s</string>`, spec.releasedAt)
	}
	meta := fmt.Sprintf(
		`<plist><dict><key>bundleId</key><string>%s</string><key>itemId</key><integer>%d</integer><key>name</key><string>%s</string><key>artistName</key><string>%s</string><key>version</key><string>%s</string><key>build</key><string>%s</string><key>minimumOs</key><string>%s</string>%s<key>cdHash</key><string>%s</string></dict></plist>`,
		spec.bundleId, spec.appId, spec.name, spec.artistName, spec.version, spec.build, spec.minimumOs, releasedAtTag, spec.cdHash,
	)
	entries := []zipEntrySpec{
		{name: "Payload/App.app/Info.plist", body: []byte(meta)},
		{name: "Payload/App.app/AppIcon60x60@2x.png", body: spec.iconPng},
	}
	if spec.withSinf {
		entries = append(entries, zipEntrySpec{name: "Payload/App.app/SC_Info/App.sinf", body: []byte("bound-sinf")})
	}
	if spec.tailFirst {
		entries = append(entries,
			zipEntrySpec{name: ipa.PortableManifestFilename, body: manifestRaw},
			zipEntrySpec{name: "Payload/App.app/_CodeSignature/CodeResources", body: []byte("<plist><dict/></plist>")},
		)
	} else {
		entries = append(entries,
			zipEntrySpec{name: "Payload/App.app/_CodeSignature/CodeResources", body: []byte("<plist><dict/></plist>")},
			zipEntrySpec{name: ipa.PortableManifestFilename, body: manifestRaw},
		)
	}
	return writeTestZipFile(t, filepath.Join(t.TempDir(), spec.bundleId+"-"+spec.build+".ipa"), entries)
}

func syntheticZipInspector(t *testing.T) InspectIpaFunc {
	t.Helper()
	return func(ipaPath string) (InspectResult, error) {
		zr, err := zip.OpenReader(ipaPath)
		if err != nil {
			return InspectResult{}, err
		}
		defer zr.Close()

		var metaXml string
		var iconRaw []byte
		var hasSinf, hasManifest bool
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				return InspectResult{}, err
			}
			body, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return InspectResult{}, err
			}
			switch {
			case f.Name == "Payload/App.app/Info.plist":
				metaXml = string(body)
			case strings.HasSuffix(f.Name, ".png"):
				iconRaw = body
			case strings.HasSuffix(f.Name, ".sinf"):
				hasSinf = true
			case f.Name == ipa.PortableManifestFilename:
				hasManifest = true
			}
		}
		if metaXml == "" || !hasManifest {
			return InspectResult{}, errors.New("missing synthetic metadata or manifest")
		}
		extract := func(key string) string {
			tag := "<key>" + key + "</key>"
			_, after, ok := strings.Cut(metaXml, tag)
			if !ok {
				return ""
			}
			if _, val, ok := strings.Cut(after, "<string>"); ok {
				res, _, _ := strings.Cut(val, "</string>")
				return res
			}
			if _, val, ok := strings.Cut(after, "<integer>"); ok {
				res, _, _ := strings.Cut(val, "</integer>")
				return res
			}
			return ""
		}
		itemId, _ := strconv.ParseInt(extract("itemId"), 10, 64)
		privacy := ipa.FilePrivacyClean
		if hasSinf {
			privacy = ipa.FilePrivacySinfTraces
		}
		atTail := len(zr.File) > 0 && zr.File[len(zr.File)-1].Name == ipa.PortableManifestFilename
		return InspectResult{
			Details: ipa.Details{
				Metadata: ipa.Metadata{
					Bundle:         extract("bundleId"),
					DisplayVersion: extract("version"),
					Version:        extract("build"),
					Name:           extract("name"),
					MinimumOs:      extract("minimumOs"),
					ReleasedAt:     extract("releasedAt"),
				},
				ItemId:     itemId,
				ArtistName: extract("artistName"),
				CodeSign: ipa.CodeSignDetails{
					Status:    ipa.CodeSignAppleAppStore,
					Integrity: ipa.CodeSignIntegrityValid,
					CdHash:    extract("cdHash"),
					CryptId:   1,
				},
				MetadataPrivacy:        ipa.MetadataAbsent,
				Privacy:                privacy,
				PortableManifest:       ipa.PortableValid,
				PortableManifestAtTail: atTail,
				PortableRecipeCount:    1,
			},
			Verify:  ipa.FairPlayVerifyVerified,
			IconRaw: iconRaw,
		}, nil
	}
}

func makeTestPngBytes(t *testing.T, fill color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			img.SetNRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeTestZipFile(t *testing.T, dst string, entries []zipEntrySpec) string {
	t.Helper()
	f, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, e := range entries {
		w, err := zw.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestAddIpaProgressAndSanitizedRawlog(t *testing.T) {
	mockGh := newMockGithubServer(t, "github_pat_super_secret_value")

	logPath := filepath.Join(t.TempDir(), "debug.log")
	stopRaw, err := rawlog.Start(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stopRaw()
	}()

	dataDir := t.TempDir()
	localKey := bytes.Repeat([]byte{0x42}, 32)
	svc, err := New(Config{
		DataDir:    dataDir,
		LocalKey:   localKey,
		ApiBaseUrl: mockGh.apiSrv.URL,
		HttpClient: mockGh.apiSrv.Client(),
		Now:        func() time.Time { return time.Date(2_026, time.December, 5, 11, 0, 0, 0, time.UTC) },
		InspectFn:  syntheticZipInspector(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	ctx := context.Background()
	if _, err := svc.SetToken(ctx, "hyperion-cs", "appleseum-store", "github_pat_super_secret_value"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Sync(ctx, "hyperion-cs", "appleseum-store"); err != nil {
		t.Fatal(err)
	}

	ipaPath := buildSyntheticStoreIpa(t, syntheticIpaSpec{
		bundleId:   "ru.secret.app",
		appId:      123_456,
		name:       "Secret App",
		artistName: "Secret Bank",
		version:    "1.0.0",
		build:      "10",
		minimumOs:  "15.0",
		cdHash:     strings.Repeat("a1", 20),
		iconPng:    makeTestPngBytes(t, color.NRGBA{R: 0x10, G: 0x90, B: 0x30, A: 0xff}),
	})
	if _, err := svc.CheckIpa(ctx, "hyperion-cs", "appleseum-store", ipaPath, false); err != nil {
		t.Fatal(err)
	}

	var addStages []wire.StoreAddStage
	if _, err := svc.AddIpaWithProgress(ctx, "hyperion-cs", "appleseum-store", ipaPath, wire.StoreAddOptions{}, func(ev wire.StoreAddEvent) {
		addStages = append(addStages, ev.Stage)
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(addStages, []wire.StoreAddStage{wire.StoreAddPreparing}) {
		t.Fatalf("unexpected local AddIpaWithProgress stages = %v", addStages)
	}

	var stages []wire.StoreAddStage
	var events []wire.StoreAddEvent
	if _, err := svc.PushDraftWithProgress(ctx, "hyperion-cs", "appleseum-store", func(ev wire.StoreAddEvent) {
		events = append(events, ev)
		if len(stages) == 0 || stages[len(stages)-1] != ev.Stage {
			stages = append(stages, ev.Stage)
		}
	}); err != nil {
		t.Fatal(err)
	}

	wantOrder := []wire.StoreAddStage{wire.StoreAddSyncing, wire.StoreAddUploading, wire.StoreAddUpdating}
	if !slices.Equal(stages, wantOrder) {
		t.Fatalf("unexpected PushDraftWithProgress stages = %v, want %v", stages, wantOrder)
	}
	sawUploadProgress := false
	for _, ev := range events {
		if ev.Stage == wire.StoreAddUploading {
			if ev.Progress < 0 || ev.Progress > 99 || ev.Sent > ev.Total || ev.FileIndex != 1 || ev.FileCount != 1 {
				t.Fatalf("invalid upload progress event: %+v", ev)
			}
			if ev.Sent > 0 {
				sawUploadProgress = true
			}
		}
	}
	if !sawUploadProgress {
		t.Fatalf("expected byte progress events during upload, got %+v", events)
	}

	if err := stopRaw(); err != nil {
		t.Fatal(err)
	}
	rawBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(rawBytes)
	for _, want := range []string{"store-admin set token", "store-admin sync", "store-admin check ipa", "store-admin add ipa", "store-admin push draft", "github op=upload-asset"} {
		if !strings.Contains(logText, want) {
			t.Fatalf("missing %q in raw debug log:\n%s", want, logText)
		}
	}
	for _, secret := range []string{"github_pat_super_secret_value", "store-maintainer", "ru.secret.app", ipaPath} {
		if strings.Contains(logText, secret) {
			t.Fatalf("raw debug log leaked sensitive value %q:\n%s", secret, logText)
		}
	}
}

func TestComputeDraftDiffIncludesTagsWithoutLatest(t *testing.T) {
	tagId := storeindex.NewTagId()
	idx := storeindex.Index{
		Version:   1,
		ReleaseId: "2026-12-05-001",
		Tags: []storeindex.Tag{
			{Id: tagId, Name: "РСХБ", Color: storeindex.TagColorGreen},
		},
		Apps: []storeindex.App{
			{
				BundleId: "ru.rshb.dbo",
				Tags:     []string{tagId},
				Versions: []storeindex.Version{
					{
						Version: "22.10.2",
						Build:   "22.10.2",
						File:    storeindex.AssetFile{Path: "2026-12-05-001/ru.rshb.dbo-22.10.2-11223344.ipa"},
					},
				},
			},
		},
	}
	diff := computeDraftDiff("2026-12-05-001", nil, idx)
	if !slices.Equal(diff.TagsUpdated, []string{"РСХБ"}) {
		t.Fatalf("expected TagsUpdated=[РСХБ], got %v", diff.TagsUpdated)
	}
	if len(diff.AppsUpdated) != 0 {
		t.Fatalf("expected empty AppsUpdated on initial release, got %v", diff.AppsUpdated)
	}
	notes := storeindex.FormatReleaseNotes(idx, diff)
	for _, want := range []string{
		"- [РСХБ]: `ru.rshb.dbo` v22.10.2\n",
		"### Tags updated\n- РСХБ\n",
	} {
		if !strings.Contains(notes, want) {
			t.Fatalf("missing %q in release notes:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "### Apps updated") {
		t.Fatalf("did not expect Apps updated section on initial release:\n%s", notes)
	}
}

func TestComputeDraftDiffSkipsNewAppsAndTracksExistingAppUpdates(t *testing.T) {
	tagId := storeindex.NewTagId()
	latest := storeindex.Index{
		Version:   1,
		ReleaseId: "2026-12-04-001",
		Tags: []storeindex.Tag{
			{Id: tagId, Name: "Банки", Color: storeindex.TagColorBlue},
		},
		Apps: []storeindex.App{
			{
				BundleId: "com.example.existing",
				Name:     "Existing App",
				Tags:     []string{tagId},
				Versions: []storeindex.Version{
					{
						Version: "1.0.0",
						Build:   "1",
						CdHash:  "cd-existing",
						File:    storeindex.AssetFile{Path: "2026-12-04-001/com.example.existing-1.0.0-11111111.ipa"},
					},
				},
			},
		},
	}
	active := storeindex.Index{
		Version:   1,
		ReleaseId: "2026-12-05-001",
		Tags:      latest.Tags,
		Apps: []storeindex.App{
			{
				BundleId: "com.example.existing",
				Name:     "Existing App Renamed",
				Tags:     []string{tagId},
				Aliases:  []string{"alias"},
				Versions: latest.Apps[0].Versions,
			},
			{
				BundleId: "com.example.brandnew",
				Name:     "Brand New App",
				Tags:     []string{tagId},
				Aliases:  []string{"newalias"},
				Versions: []storeindex.Version{
					{
						Version: "2.0.0",
						Build:   "2",
						CdHash:  "cd-new",
						File:    storeindex.AssetFile{Path: "2026-12-05-001/com.example.brandnew-2.0.0-22222222.ipa"},
					},
				},
			},
		},
	}

	diff := computeDraftDiff("2026-12-05-001", &latest, active)
	if !slices.Equal(diff.AppsUpdated, []string{"com.example.existing"}) {
		t.Fatalf("expected AppsUpdated=[com.example.existing], got %v", diff.AppsUpdated)
	}
}

func TestEmptyTagPreservedAndDraftDeleteClearsReleaseNotes(t *testing.T) {
	const pat = "github_pat_synthetic_store_admin_token"
	ctx := context.Background()
	mockGh := newMockGithubServer(t, pat)
	curNow := time.Date(2_026, time.December, 5, 12, 0, 0, 0, time.UTC)

	svc, err := New(Config{
		DataDir:    t.TempDir(),
		LocalKey:   bytes.Repeat([]byte{0x42}, 32),
		ApiBaseUrl: mockGh.apiSrv.URL,
		Now:        func() time.Time { return curNow },
		InspectFn:  syntheticZipInspector(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	if _, err := svc.SetToken(ctx, "hyperion-cs", "appleseum-store", pat); err != nil {
		t.Fatal(err)
	}
	ipaPath := buildSyntheticStoreIpa(t, syntheticIpaSpec{
		bundleId:  "com.example.alpha",
		appId:     100_001,
		name:      "Alpha App",
		version:   "1.0.0",
		build:     "100",
		minimumOs: "15.0",
		cdHash:    strings.Repeat("a1", 20),
		iconPng:   makeTestPngBytes(t, color.NRGBA{R: 0x11, G: 0x88, B: 0xee, A: 0xff}),
	})
	if _, err := svc.AddIpa(ctx, "hyperion-cs", "appleseum-store", ipaPath, wire.StoreAddOptions{}); err != nil {
		t.Fatal(err)
	}
	ov, err := svc.SaveTag(ctx, "hyperion-cs", "appleseum-store", wire.StoreTagSaveRequest{
		Name:  "РСХБ",
		Color: storeindex.TagColorAmber,
		Apps:  []string{"com.example.alpha"},
	})
	if err != nil || len(ov.Index.Tags) != 1 {
		t.Fatalf("expected 1 tag after SaveTag, got %+v err=%v", ov.Index.Tags, err)
	}
	tagId := ov.Index.Tags[0].Id

	// Detaching all apps from the tag must keep the tag in Index and ReleaseNotes.
	ov, err = svc.SaveTag(ctx, "hyperion-cs", "appleseum-store", wire.StoreTagSaveRequest{
		Id:    tagId,
		Name:  "РСХБ",
		Color: storeindex.TagColorAmber,
		Apps:  []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Index.Tags) != 1 || ov.Index.Tags[0].Id != tagId || len(ov.Index.Apps[0].Tags) != 0 {
		t.Fatalf("expected empty tag preserved with id %q, got tags=%+v appTags=%+v", tagId, ov.Index.Tags, ov.Index.Apps[0].Tags)
	}
	if !slices.Contains(ov.Diff.TagsUpdated, "РСХБ") || !strings.Contains(ov.ReleaseNotes, "### Tags updated\n- РСХБ\n") {
		t.Fatalf("expected empty tag kept in diff/releaseNotes, got diff=%+v notes:\n%s", ov.Diff, ov.ReleaseNotes)
	}

	// Explicitly deleting that draft-only tag (no LatestTag yet) must also clear it from TagsUpdated / ReleaseNotes.
	ov, err = svc.DeleteTag(ctx, "hyperion-cs", "appleseum-store", tagId)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Index.Tags) != 0 {
		t.Fatalf("expected tag deleted, got %+v", ov.Index.Tags)
	}
	if len(ov.Diff.TagsUpdated) != 0 || strings.Contains(ov.ReleaseNotes, "### Tags updated") || strings.Contains(ov.ReleaseNotes, "РСХБ") {
		t.Fatalf("expected draft-only deleted tag cleared from releaseNotes, got diff=%+v notes:\n%s", ov.Diff, ov.ReleaseNotes)
	}
}

func TestStorePublishErrorsAndRetagNotes(t *testing.T) {
	const pat = "github_pat_publish_test"
	ctx := context.Background()
	curNow := time.Date(2_026, 12, 5, 10, 0, 0, 0, time.UTC)

	mockGh := newMockGithubServer(t, pat)
	mockGh.emptyRepo = true

	svc, err := New(Config{
		DataDir:    t.TempDir(),
		LocalKey:   bytes.Repeat([]byte{0x44}, 32),
		ApiBaseUrl: mockGh.apiSrv.URL,
		Now:        func() time.Time { return curNow },
		InspectFn:  syntheticZipInspector(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	if _, err := svc.SetToken(ctx, "hyperion-cs", "appleseum-store", pat); err != nil {
		t.Fatal(err)
	}
	ipaPath := buildSyntheticStoreIpa(t, syntheticIpaSpec{
		bundleId:  "com.example.alpha",
		appId:     100_001,
		name:      "Alpha App",
		version:   "1.0.0",
		build:     "100",
		minimumOs: "15.0",
		cdHash:    strings.Repeat("a1", 20),
		iconPng:   makeTestPngBytes(t, color.NRGBA{R: 0x11, G: 0x88, B: 0xee, A: 0xff}),
	})
	if _, err := svc.AddIpa(ctx, "hyperion-cs", "appleseum-store", ipaPath, wire.StoreAddOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PushDraft(ctx, "hyperion-cs", "appleseum-store"); err != nil {
		t.Fatal(err)
	}

	// Empty GitHub repository rejects publish with 422 -> StoreRepoEmpty, keeping draft intact.
	if _, err := svc.Publish(ctx, "hyperion-cs", "appleseum-store"); fault.Of(err) != fault.StoreRepoEmpty {
		t.Fatalf("expected fault.Of(err)==StoreRepoEmpty on empty repo publish, got code=%s err=%v", fault.Of(err), err)
	}
	mockGh.mu.Lock()
	draftStillPresent := len(mockGh.releases) == 1 && mockGh.releases[0].Draft
	mockGh.emptyRepo = false
	mockGh.patchFailStatus = http.StatusUnprocessableEntity
	mockGh.patchFailBody = `{"message":"Validation Failed","errors":[{"resource":"Release","code":"already_exists","field":"tag_name"}]}`
	mockGh.mu.Unlock()
	if !draftStillPresent {
		t.Fatalf("expected draft release to remain intact after empty-repo failure")
	}

	// Non-empty repo returning HTTP 422 must map to StoreGithubRejected, not StoreGithubUnavailable.
	if _, err := svc.Publish(ctx, "hyperion-cs", "appleseum-store"); fault.Of(err) != fault.StoreGithubRejected {
		t.Fatalf("expected fault.Of(err)==StoreGithubRejected on 422 publish error, got code=%s err=%v", fault.Of(err), err)
	}

	// Clear injected 422 and advance the clock to the next day to exercise retag + notes + make_latest.
	mockGh.mu.Lock()
	mockGh.patchFailStatus = 0
	mockGh.patchFailBody = ""
	mockGh.mu.Unlock()
	curNow = time.Date(2_026, 12, 6, 9, 15, 0, 0, time.UTC)

	pub, err := svc.Publish(ctx, "hyperion-cs", "appleseum-store")
	if err != nil {
		t.Fatalf("Publish after clearing failure: %v", err)
	}
	if pub.ReleaseId != "2026-12-06-001" {
		t.Fatalf("expected retagged releaseId 2026-12-06-001, got %q", pub.ReleaseId)
	}
	mockGh.mu.Lock()
	makeLatest := mockGh.lastMakeLatest
	publishedRel := mockGh.releases[0]
	var indexRaw []byte
	for _, a := range publishedRel.Assets {
		if a.Name == storeindex.IndexArchiveFilename {
			indexRaw = mockGh.assetBodies[a.Id]
		}
	}
	mockGh.mu.Unlock()
	if makeLatest != "true" {
		t.Fatalf("expected make_latest=true on publish, got %q", makeLatest)
	}
	if publishedRel.Draft || publishedRel.TagName != "2026-12-06-001" {
		t.Fatalf("expected published release with new tag, got draft=%t tag=%q", publishedRel.Draft, publishedRel.TagName)
	}
	if !strings.Contains(publishedRel.Body, "Release `2026-12-06-001`") || strings.Contains(publishedRel.Body, "2026-12-05-001") {
		t.Fatalf("expected release notes updated to new tag, got:\n%s", publishedRel.Body)
	}
	idx, err := storeindex.ReadIndexZip(indexRaw)
	if err != nil {
		t.Fatal(err)
	}
	if idx.ReleaseId != "2026-12-06-001" {
		t.Fatalf("expected index releaseId updated, got releaseId=%q", idx.ReleaseId)
	}
}

func TestInspectCandidatePrefersItemName(t *testing.T) {
	ipaPath := writeTestZipFile(t, filepath.Join(t.TempDir(), "tcssme.ipa"), []zipEntrySpec{
		{name: "Payload/App.app/Info.plist", body: []byte("stub")},
	})
	res, _, err := inspectCandidate(ipaPath, storeindex.Index{}, false, func(string) (InspectResult, error) {
		return InspectResult{
			Details: ipa.Details{
				ItemId:   1_239_730_629,
				ItemName: "Tinkoff Business",
				Metadata: ipa.Metadata{
					Bundle:         "ru.tcsbank.TCSSME",
					Version:        "76717",
					DisplayVersion: "2.84",
					Name:           "TCSSME",
				},
				CodeSign: ipa.CodeSignDetails{
					Status:    ipa.CodeSignAppleAppStore,
					Integrity: ipa.CodeSignIntegrityValid,
					CdHash:    strings.Repeat("ab", 20),
				},
				Privacy: ipa.FilePrivacyClean,
			},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Valid || res.Name != "Tinkoff Business" {
		t.Fatalf("expected valid check preferring ItemName, got valid=%v name=%q errors=%v", res.Valid, res.Name, res.Errors)
	}
}
