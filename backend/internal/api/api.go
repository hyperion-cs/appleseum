// Package api is the HTTP face of the server: it admits requests, checks who
// makes them and translates between JSON and the operations of the packages below.
package api

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	applehosting "github.com/hyperion-cs/appleseum/applekit/hosting"

	"appleseum/backend/internal/db"
	"appleseum/backend/internal/debuglog"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/hosting"
	"appleseum/backend/internal/library"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/session"
	"appleseum/backend/internal/storeadmin"
	"appleseum/backend/internal/storeclient"
	"appleseum/backend/internal/updatecheck"
	"appleseum/backend/internal/vault"
	"appleseum/backend/internal/wire"
)

const (
	contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"
	sessionKeyHeader      = "X-Session-Key"
	csrfHeader            = "X-CSRF-Token"
	sessionResetHeader    = "X-Appleseum-Session-Reset"
)

type Config struct {
	Public, ReverseProxy, SharedLibrary, Admin, StoreAdmin bool
	UrlPrefix                                              string
	// StoreAdminService manages store repositories when StoreAdmin is true.
	StoreAdminService *storeadmin.Service
	// StoreClient fetches public store catalogs and downloads store IPAs.
	StoreClient *storeclient.Service
	// UpdateChecker checks GitHub for newer releases.
	UpdateChecker *updatecheck.Service
	// Install describes the addresses installation links may use.
	Install applehosting.Config
	// Web holds the built interface; nil serves the API only.
	Web fs.FS
	// Lookup resolves a manifest host before hosting; nil uses the system resolver.
	Lookup     func(context.Context, string) ([]net.IPAddr, error)
	Report     func(operation string, err error)
	RawLogPath string
	RawLogCli  bool
}

// Server answers the JSON API and serves the interface and hosted files.
type Server struct {
	cfg             Config
	registry        *session.Registry
	db              *db.Db
	library         *library.Service
	debug           *debuglog.Service
	storeAdmin      *storeadmin.Service
	store           *storeclient.Service
	updates         *updatecheck.Service
	limiter         *Limiter
	mux             *http.ServeMux
	routes          []route
	progress        hosting.Progress
	hostingActivity hosting.Activity

	// Requests in flight; Wait returns after the last one that was accepted.
	mu           sync.Mutex
	stopping     bool
	active       int
	lastActivity time.Time
	flights      sync.WaitGroup
}

func New(cfg Config, registry *session.Registry, s *db.Db, lib *library.Service, debug *debuglog.Service, limiter *Limiter) *Server {
	a := &Server{cfg: cfg, registry: registry, db: s, library: lib, debug: debug, storeAdmin: cfg.StoreAdminService, store: cfg.StoreClient, updates: cfg.UpdateChecker, limiter: limiter, mux: http.NewServeMux(), lastActivity: time.Now()}
	a.routes = a.table()
	for _, rt := range a.routes {
		a.mux.HandleFunc(rt.pattern, func(w http.ResponseWriter, r *http.Request) { a.serve(w, r, rt) })
	}
	a.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { a.fail(w, fault.NotFound) })
	if cfg.Web != nil {
		a.mux.Handle("/", a.static())
	}
	return a
}

func (a *Server) reverseProxy() bool { return a.cfg.Public || a.cfg.ReverseProxy }

func (a *Server) report(operation string, err error) { a.cfg.Report(operation, err) }

func (a *Server) prefixed(path string) string {
	if a.cfg.UrlPrefix == "" || path == "" || !strings.HasPrefix(path, "/") {
		return path
	}
	if path == a.cfg.UrlPrefix || strings.HasPrefix(path, a.cfg.UrlPrefix+"/") {
		return path
	}
	return a.cfg.UrlPrefix + path
}

func (a *Server) iconUrl(name string) string {
	return a.prefixed(library.IconUrl(name))
}

func (a *Server) csp() string {
	if !a.cfg.Install.WebrtcEnabled() {
		return contentSecurityPolicy
	}
	port := cmp.Or(a.cfg.Install.HttpPort, "80")
	return strings.Replace(contentSecurityPolicy, "connect-src 'self'", "connect-src 'self' http://*.local:"+port, 1)
}

func (a *Server) stripUrlPrefix(next http.Handler, redirectRoot bool) http.Handler {
	if a.cfg.UrlPrefix == "" {
		return next
	}
	prefix := a.cfg.UrlPrefix
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == prefix {
			if !redirectRoot || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
				http.NotFound(w, r)
				return
			}
			target := prefix + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, prefix+"/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + rest
		if r.URL.RawPath != "" {
			rawRest, rawOk := strings.CutPrefix(r.URL.RawPath, prefix+"/")
			if !rawOk {
				http.NotFound(w, r)
				return
			}
			r2.URL.RawPath = "/" + rawRest
		}
		defer func() { r.Pattern = r2.Pattern }()
		next.ServeHTTP(w, r2)
	})
}

// Handler serves the interface, the API and, behind a reverse proxy, manifests.
func (a *Server) Handler() http.Handler {
	front := a.debug.Trace("API", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.allowed(r.Host, false) {
			a.fail(w, fault.InvalidRequest)
			return
		}
		header := w.Header()
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("X-Frame-Options", "DENY")
		header.Set("Content-Security-Policy", a.csp())
		a.mux.ServeHTTP(w, r)
	}))
	packages := a.delivery()
	dispatch := func(w http.ResponseWriter, r *http.Request) {
		if id, host, ok := a.matchWebrtcPrepare(r); ok {
			a.debug.Trace("Hosting", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				a.prepareHostingWebrtc(w, r, id, host)
			})).ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/packages/") || a.reverseProxy() && strings.HasPrefix(r.URL.Path, "/manifests/") {
			// A large IPA transfer may outlive the API's write timeout.
			http.NewResponseController(w).SetWriteDeadline(time.Time{})
			packages.ServeHTTP(w, r)
			return
		}
		front.ServeHTTP(w, r)
	}
	return a.tracked(a.stripUrlPrefix(http.HandlerFunc(dispatch), true))
}

// Distribution serves installation manifests and hosted files on the HTTPS listener.
func (a *Server) Distribution() http.Handler {
	return a.tracked(a.stripUrlPrefix(a.delivery(), false))
}

// BeginShutdown refuses new requests; Wait returns when accepted ones finished.
func (a *Server) BeginShutdown() {
	a.mu.Lock()
	a.stopping = true
	a.mu.Unlock()
}

func (a *Server) Wait() { a.flights.Wait() }

func (a *Server) touchHosting(id, owner string, autoStop bool) {
	a.hostingActivity.Touch(id, owner, autoStop, a.cfg.Public || autoStop)
}

func (a *Server) setHostingAutoStop(id string, autoStop bool) {
	a.hostingActivity.SetAutoStop(id, autoStop, a.cfg.Public || autoStop)
}

func (a *Server) markHostingAutoStopPending(id, trace string) {
	a.hostingActivity.MarkAutoStopPending(id, trace)
}

func (a *Server) trackHostingDelivery(id string) func() {
	finish := a.hostingActivity.Begin(id)
	return func() {
		if trace, owner := finish(); trace != "" {
			a.finishAutoStop(id, trace, owner)
		}
	}
}

func (a *Server) forgetHostings(ids ...string) {
	a.hostingActivity.Forget(ids...)
}

func (a *Server) finishAutoStop(hostingId, trace, owner string) {
	// Mark before deleting so concurrent progress polls cannot observe NotFound mid-transition.
	a.progress.MarkAutoStopped(hostingId, trace, owner)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	removed, err := a.db.ExpireAutoStopHosting(ctx, hostingId)
	if err != nil {
		a.progress.ClearAutoStopped(hostingId, trace)
		a.report("hosting_auto_stop", err)
		return
	}
	if !removed {
		a.progress.ClearAutoStopped(hostingId, trace)
		return
	}
	a.hostingActivity.Forget(hostingId)
	rawlog.Log("hosting auto-stopped after delivery")
}

// SweepIdleHostings stops idle hosting sessions eligible for expiry after at least timeout.
func (a *Server) SweepIdleHostings(ctx context.Context, timeout time.Duration) error {
	if timeout <= 0 {
		return nil
	}
	expired := a.hostingActivity.Expired(timeout)
	if len(expired) == 0 {
		return nil
	}
	removed, err := a.db.ExpireHostings(ctx, expired, !a.cfg.Public)
	if err != nil {
		return err
	}
	a.hostingActivity.Forget(removed...)
	if len(removed) > 0 {
		rawlog.Log("hostings auto-stopped count=%d timeout=%s", len(removed), timeout)
	}
	return nil
}

// RunHostingSweeper periodically expires inactive eligible hosting sessions until ctx is canceled.
func (a *Server) RunHostingSweeper(ctx context.Context, timeout, interval time.Duration) {
	timeout = cmp.Or(timeout, hosting.HostingIdleTimeout)
	interval = cmp.Or(interval, hosting.HostingSweepInterval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := a.SweepIdleHostings(ctx, timeout); err != nil && ctx.Err() == nil {
				a.report("hostings_expiry", err)
			}
		}
	}
}

func (a *Server) tracked(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		if a.stopping {
			a.mu.Unlock()
			a.fail(w, fault.ServerUnavailable)
			return
		}
		a.active++
		a.lastActivity = time.Now()
		a.flights.Add(1)
		a.mu.Unlock()
		defer func() {
			a.mu.Lock()
			a.active--
			a.lastActivity = time.Now()
			a.mu.Unlock()
			a.flights.Done()
		}()
		handler.ServeHTTP(w, r)
	})
}

// Activity returns the number of in-flight HTTP requests and the last request timestamp.
func (a *Server) Activity() (int, time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.active, a.lastActivity
}

// visit is one admitted request: its workspace and who makes it.
type visit struct {
	space  *session.Workspace
	actor  session.Actor
	locked bool
	token  string
}

// refusal is a transport-level rejection whose status differs from its code's usual one.
type refusal struct {
	status int
	code   fault.Code
}

func (e refusal) Error() string { return string(e.code) }

func (e refusal) Unwrap() error { return e.code }

var (
	errForbidden = refusal{http.StatusForbidden, fault.InvalidRequest}
	errMediaType = refusal{http.StatusUnsupportedMediaType, fault.InvalidRequest}
	errMethod    = refusal{http.StatusMethodNotAllowed, fault.InvalidRequest}
)

// serve runs a route for one request: admission to a workspace, the session
// key, the rate limit, the CSRF check, access, and only then the handler.
func (a *Server) serve(w http.ResponseWriter, r *http.Request, rt route) {
	if rt.pattern == "GET /api/health" {
		if !a.limiter.Allow(rt.class, addressIdentity(r)) {
			a.fail(w, fault.RateLimited)
			return
		}
		writeJson(w, http.StatusOK, wire.Health{Ok: true})
		return
	}
	space, kept, fresh, err := a.admit(w, r)
	if err != nil {
		if r.Context().Err() == nil {
			a.fail(w, err)
		}
		return
	}
	defer space.Finish()
	release, locked, err := a.unlock(space, r)
	if err != nil {
		if r.Context().Err() == nil {
			a.fail(w, err)
		}
		return
	}
	defer release()
	actor := space.Actor()
	if a.cfg.Public && rt.pattern != "POST /api/logout" && rt.pattern != "POST /api/login" {
		if !locked {
			SetSessionCookieForPrefix(w, a.cfg.UrlPrefix, kept, time.Now(), session.Lifetime, !actor.Ephemeral)
		}
		if fresh {
			w.Header().Set(sessionResetHeader, "1")
		}
	} else if a.cfg.Public && fresh && rt.pattern != "POST /api/logout" {
		w.Header().Set(sessionResetHeader, "1")
	}
	v := visit{space: space, actor: actor, locked: locked, token: kept}
	if err = a.check(r, rt, v); err == nil {
		err = rt.handle(w, r, v)
	}
	// Nobody reads the answer to a request that has gone away.
	if err != nil && r.Context().Err() == nil {
		a.fail(w, err)
	}
}

func (a *Server) admit(_ http.ResponseWriter, r *http.Request) (*session.Workspace, string, bool, error) {
	token := ""
	if cookie, err := r.Cookie(SessionCookieName(a.cfg.UrlPrefix)); a.cfg.Public && err == nil {
		token = cookie.Value
	}
	return a.registry.Admit(r.Context(), token)
}

// unlock leases the saved sessionVault to the request, with the browser's key in public mode.
func (a *Server) unlock(space *session.Workspace, r *http.Request) (func(), bool, error) {
	var key []byte
	if value := r.Header.Get(sessionKeyHeader); a.cfg.Public && value != "" {
		var err error
		if key, err = base64.RawURLEncoding.DecodeString(value); err != nil || len(key) != vault.KeySize {
			return nil, false, fault.InvalidRequest
		}
		defer clear(key)
	}
	release, locked, err := space.Acquire(r.Context(), key)
	if err != nil {
		return nil, false, err
	}
	if release == nil {
		release = func() {}
	}
	return release, locked, nil
}

func (a *Server) check(r *http.Request, rt route, v visit) error {
	if !a.limiter.Allow(rt.class, rateIdentity(r, rt.class, v.actor)) {
		return fault.RateLimited
	}
	if rt.access == debugging && !a.debug.Enabled() {
		return fault.NotFound
	}
	if rt.access == rawDebug && v.actor.Public && !v.actor.Service {
		return fault.NotFound
	}
	// The journal holds credentials in transit, so even reading it needs the token.
	if r.Method != http.MethodGet && r.Method != http.MethodHead || rt.access == debugging || rt.access == rawDebug {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(csrfHeader)), []byte(v.space.Csrf())) != 1 {
			return errForbidden
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != a.origin(r) {
			return errForbidden
		}
	}
	// Browser-native resource loads (icons, file exports) carry the session cookie without X-Session-Key;
	// they use the already-hydrated workspace in memory, while cold/unauthenticated requests stay hidden (404).
	if v.locked && a.cfg.Public && !v.actor.Service && rt.access != hiddenReader && rt.pattern != "GET /api/state" && rt.pattern != "POST /api/logout" {
		return fault.SessionKeyRequired
	}
	return rt.access.allows(v.actor)
}

// rateIdentity counts a signed-in account as one client wherever it connects
// from; sign-in attempts and file transfers are counted per address.
func rateIdentity(r *http.Request, class RateClass, actor session.Actor) string {
	if actor.SignedIn && class != Login && class != LoginPeer && class != Files {
		return "account:" + actor.Owner
	}
	return addressIdentity(r)
}

func addressIdentity(r *http.Request) string {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	return "ip:" + ip
}

func (a *Server) scheme(r *http.Request) string {
	if a.reverseProxy() || r.TLS != nil {
		return "https"
	}
	return "http"
}

func (a *Server) origin(r *http.Request) string {
	return (&url.URL{Scheme: a.scheme(r), Host: r.Host}).String()
}
