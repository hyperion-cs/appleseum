package rawlog

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyperion-cs/appleseum/applekit"
)

func TestDnsFailureKeepsTransportCauseWithoutUrl(t *testing.T) {
	err := &url.Error{
		Op:  "Get",
		URL: "https://private-credential@example.com/private-token",
		Err: &net.DNSError{
			Name:        "example.com",
			Server:      "192.0.2.53:53",
			IsTimeout:   true,
			IsTemporary: true,
			UnwrapErr:   &net.OpError{Op: "read", Net: "udp", Err: context.DeadlineExceeded},
		},
	}
	got := Error(err)
	for _, want := range []string{`name="example.com"`, `server="192.0.2.53:53"`, "timeout=true", "operation=read", "network=udp", "cause=deadline"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "private-") || strings.Contains(got, "https://") {
		t.Fatalf("URL leaked: %s", got)
	}
}

func TestDnsFallbackRecordsAttemptsAndVpnHintWithoutUrl(t *testing.T) {
	path := filepath.Join(t.TempDir(), "debug.log")
	closeLog, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	observeDns(applekit.DnsEvent{Kind: "failure", Host: "example.com", Strategy: "system", Network: "system", Duration: time.Second,
		Err: &url.Error{URL: "https://private-credential@example.com/private-token", Err: context.DeadlineExceeded}})
	observeDns(applekit.DnsEvent{Kind: "fallback", Strategy: "system-tcp", Previous: "system", Provider: "system", Network: "tcp", VpnPossible: true})
	if err := closeLog(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"apple DNS failure", "apple DNS fallback", `host="example.com"`, "duration=1s", "error=deadline", "VPN", "trying the system DNS over TCP"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("missing %q in %s", want, data)
		}
	}
	if strings.Contains(string(data), "private-") {
		t.Fatal("DNS diagnostic leaked a URL")
	}
}

func TestStoreAdminRouteAnonymization(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"/api/store-admin/stores", "/api/store-admin/stores"},
		{"/api/store-admin/stores/secret-owner/secret-repo", "/api/store-admin/stores/<repo>"},
		{"/api/store-admin/stores/secret-owner/secret-repo/token", "/api/store-admin/stores/<repo>/token"},
		{"/api/store-admin/stores/secret-owner/secret-repo/token/check", "/api/store-admin/stores/<repo>/token/check"},
		{"/api/store-admin/stores/secret-owner/secret-repo/sync", "/api/store-admin/stores/<repo>/sync"},
		{"/api/store-admin/stores/secret-owner/secret-repo/push", "/api/store-admin/stores/<repo>/push"},
		{"/api/store-admin/stores/secret-owner/secret-repo/icons/0123456789abcdef.png", "/api/store-admin/stores/<repo>/icons/<icon>"},
		{"/api/store-admin/stores/secret-owner/secret-repo/check/upload", "/api/store-admin/stores/<repo>/check/upload"},
		{"/api/store-admin/stores/secret-owner/secret-repo/check/library/lib-secret-id", "/api/store-admin/stores/<repo>/check/library/<id>"},
		{"/api/store-admin/stores/secret-owner/secret-repo/add/upload", "/api/store-admin/stores/<repo>/add/upload"},
		{"/api/store-admin/stores/secret-owner/secret-repo/add/library/lib-secret-id", "/api/store-admin/stores/<repo>/add/library/<id>"},
		{"/api/store-admin/stores/secret-owner/secret-repo/versions/ru.secret.app/0123456789abcdef0123456789abcdef01234567", "/api/store-admin/stores/<repo>/versions/<version>"},
		{"/api/store-admin/stores/secret-owner/secret-repo/tags", "/api/store-admin/stores/<repo>/tags"},
		{"/api/store-admin/stores/secret-owner/secret-repo/tags/secret-tag-id", "/api/store-admin/stores/<repo>/tags/<id>"},
		{"/api/store-admin/stores/secret-owner/secret-repo/apps/ru.secret.app", "/api/store-admin/stores/<repo>/apps/<app>"},
		{"/api/store-admin/stores/secret-owner/secret-repo/publish", "/api/store-admin/stores/<repo>/publish"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest("GET", tc.path+"?token=ghp_secret", nil)
		got := route(req)
		if got != tc.want {
			t.Fatalf("route(%q) = %q, want %q", tc.path, got, tc.want)
		}
		for _, leaked := range []string{"secret", "ru.secret.app", "0123456789abcdef"} {
			if strings.Contains(got, leaked) {
				t.Fatalf("route(%q) leaked %q in %q", tc.path, leaked, got)
			}
		}
	}
}

func TestHandlerLogsRoutePatternAndStatusWithoutValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "debug.log")
	closeLog, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/library/unbind/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil && !strings.Contains(err.Error(), "not supported") {
			t.Errorf("ResponseController unwrap failed: %v", err)
		}
		w.WriteHeader(http.StatusConflict)
	})
	mux.HandleFunc("DELETE /api/drm-keys/{dsid}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /packages/{hosting}/{file}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})

	handler := Handler(mux)
	for _, tc := range []struct {
		method string
		target string
	}{
		{http.MethodPost, "/api/library/unbind/01900000-0000-7000-8000-000000000099?token=secret"},
		{http.MethodDelete, "/api/drm-keys/987654321"},
		{http.MethodGet, "/packages/01900000-0000-7000-8000-000000000001/01900000-0000-7000-8000-000000000002.ipa?t=abcdef1"},
	} {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
	}

	if err := closeLog(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"HTTP POST /api/library/unbind/{id} status=409",
		"HTTP DELETE /api/drm-keys/{dsid} status=204",
		"HTTP GET /packages/{hosting}/{file}.ipa status=200",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	for _, leak := range []string{"01900000", "987654321", "secret", "abcdef1"} {
		if strings.Contains(text, leak) {
			t.Fatalf("raw HTTP log leaked %q: %s", leak, text)
		}
	}
}

func TestRouteStripsUrlPrefixWithoutLeakingPrefix(t *testing.T) {
	SetUrlPrefix("/QNCCxnoSGmzp")
	defer SetUrlPrefix("")

	if got := route(httptest.NewRequest(http.MethodGet, "/QNCCxnoSGmzp/api/health", nil)); got != "/api/health" {
		t.Fatalf("route with urlPrefix = %q, want /api/health", got)
	}
	if got := route(httptest.NewRequest(http.MethodPost, "/QNCCxnoSGmzp/api/custom/path", nil)); got != "/api/<other>" {
		t.Fatalf("other route with urlPrefix = %q, want /api/<other>", got)
	}
	if got := route(httptest.NewRequest(http.MethodGet, "/QNCCxnoSGmzp/", nil)); got != "<frontend-or-file>" {
		t.Fatalf("root route with urlPrefix = %q, want <frontend-or-file>", got)
	}
	if got := route(httptest.NewRequest(http.MethodGet, "/QNCCxnoSGmzp", nil)); got != "<frontend-or-file>" {
		t.Fatalf("exact urlPrefix route = %q, want <frontend-or-file>", got)
	}
}

func TestHandlerLogsHostingUserAgentAndRangeOnlyOnDeliveryRoutes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "debug.log")
	closeLog, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	SetUrlPrefix("/prefix")
	defer SetUrlPrefix("")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifests/{manifest}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /packages/{hosting}/{file}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
	})
	mux.HandleFunc("GET /api/profile", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := Handler(mux)
	longUa := "appstored/1\r\n" + strings.Repeat("X", 280) + "\r\ninjected=1"

	for _, tc := range []struct {
		target string
		ua     string
		rng    string
	}{
		{"/manifests/secret-manifest-id.plist", "itunesstored/1.0 iOS/27.2.1 model/iPhone12,3 build/24B156", ""},
		{"/packages/01900000-0000-7000-8000-000000000001/01900000-0000-7000-8000-000000000002.ipa", "appstored/1 CFNetwork/3826.500.131 Darwin/26.2.0", "bytes=0-65535"},
		{"/packages/01900000-0000-7000-8000-000000000001/01900000-0000-7000-8000-000000000002.png", longUa, ""},
		{"/api/profile", "SecretCustomBrowser/1.0", "bytes=0-10"},
		{"/api/health", "SecretCustomBrowser/1.0", "bytes=0-10"},
		{"/prefix/manifests/secret-id.plist", "appstored/1 CFNetwork/3826.500.131 Darwin/26.2.0", ""},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.target, nil)
		if tc.ua != "" {
			req.Header.Set("User-Agent", tc.ua)
		}
		if tc.rng != "" {
			req.Header.Set("Range", tc.rng)
		}
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}

	if err := closeLog(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	for _, want := range []string{
		`HTTP GET /manifests/{manifest} status=200`,
		`ua="itunesstored/1.0 iOS/27.2.1 model/iPhone12,3 build/24B156"`,
		`HTTP GET /packages/{hosting}/{file}.ipa status=206`,
		`ua="appstored/1 CFNetwork/3826.500.131 Darwin/26.2.0" range="bytes=0-65535"`,
		`HTTP GET /packages/{hosting}/{file}.png status=206`,
		`..."`,
		`HTTP GET /api/profile status=200`,
		`HTTP GET <frontend-or-file> status=404`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, `HTTP GET /manifests/{manifest} status=200`) && strings.Contains(line, "range=") {
			t.Fatalf("unexpected range= on manifest without Range header: %s", line)
		}
		if strings.Contains(line, "injected=1") && !strings.Contains(line, "...") {
			t.Fatalf("long UA was not truncated: %s", line)
		}
		if strings.Contains(line, `HTTP GET /packages/{hosting}/{file}.png status=206`) && strings.Contains(line, "range=") {
			t.Fatalf("unexpected range= on png without Range header: %s", line)
		}
		if strings.Contains(line, "HTTP GET /api/profile") && strings.Contains(line, "range=") {
			t.Fatalf("unexpected range= on non-hosting route: %s", line)
		}
		if strings.Contains(line, "HTTP GET /api/health") {
			t.Fatalf("expected fast 200 GET /api/health to be suppressed: %s", line)
		}
		if strings.Contains(line, "HTTP GET <frontend-or-file> status=404") && !strings.Contains(line, `ua="appstored/1 CFNetwork/3826.500.131 Darwin/26.2.0"`) {
			t.Fatalf("missing ua= on prefixed 404 manifest route: %s", line)
		}
	}
	for _, leak := range []string{"secret-manifest-id", "secret-id", "/prefix", "SecretCustomBrowser", "\ninjected=1", "\r"} {
		if strings.Contains(text, leak) {
			t.Fatalf("raw HTTP log leaked %q: %s", leak, text)
		}
	}
}

func TestBoundedHeaderValuePreservesValidContentAndSplitsUtf8Cleanly(t *testing.T) {
	// Invalid leading byte must not rewind the truncation point to the beginning.
	invalidPrefix := "\xff" + strings.Repeat("a", maxRawUserAgentBytes+20)
	got := boundedHeaderValue(invalidPrefix, maxRawUserAgentBytes)
	if len(got) != maxRawUserAgentBytes+3 || !strings.HasSuffix(got, "...") || !strings.Contains(got, "aaaa") {
		t.Fatalf("invalid leading byte over-truncated value: len=%d got=%q", len(got), got)
	}

	// Splitting a multi-byte UTF-8 rune on the boundary drops only the trailing partial rune.
	// 'я' is 2 bytes; place it across bytes [maxRawUserAgentBytes-1, maxRawUserAgentBytes+1).
	split := strings.Repeat("a", maxRawUserAgentBytes-1) + "яz"
	gotSplit := boundedHeaderValue(split, maxRawUserAgentBytes)
	wantSplit := strings.Repeat("a", maxRawUserAgentBytes-1) + "..."
	if gotSplit != wantSplit {
		t.Fatalf("utf8 boundary split: got len=%d %q, want len=%d %q", len(gotSplit), gotSplit, len(wantSplit), wantSplit)
	}
}

type badDiagError struct{ text string }

func (e badDiagError) Error() string      { return "opaque" }
func (e badDiagError) Diagnostic() string { return e.text }

type wrappedDiagError struct {
	diag  string
	cause error
}

func (e wrappedDiagError) Error() string      { return "wrapped" }
func (e wrappedDiagError) Diagnostic() string { return e.diag }
func (e wrappedDiagError) Unwrap() error      { return e.cause }

func TestErrorFormatsDiagnosticsAndSafeCauses(t *testing.T) {
	loginErr := &applekit.LoginError{
		Stage:     "grandslam",
		Reason:    "device_rejected",
		Status:    200,
		Failure:   "-29004",
		Message:   "hsc_433",
		Model:     "MacBookPro18,1",
		OsVersion: "26.5",
		Build:     "25F71",
		Darwin:    "25.5.0",
	}
	got := Error(loginErr)
	for _, want := range []string{
		"login stage=grandslam reason=device_rejected status=200 failure=-29004 message=hsc_433",
		"model=MacBookPro18,1 os=26.5 build=25F71 darwin=25.5.0",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("LoginError diagnostic missing %q in %q", want, got)
		}
	}

	wrapped := wrappedDiagError{
		diag:  "login stage=grandslam reason=certificate model=MacBookPro18,1",
		cause: &url.Error{Op: "Post", URL: "https://gsa.apple.com/?secret=1", Err: x509.UnknownAuthorityError{}},
	}
	gotWrapped := Error(wrapped)
	if !strings.Contains(gotWrapped, "login stage=grandslam reason=certificate model=MacBookPro18,1") ||
		!strings.Contains(gotWrapped, "cause=tls_unknown_authority") ||
		strings.Contains(gotWrapped, "secret") {
		t.Fatalf("unexpected wrapped diagnostic: %q", gotWrapped)
	}

	sessionErr := &applekit.SessionRejection{
		Operation: "purchases",
		Reason:    "authentication",
		Status:    401,
		Age:       2*time.Hour + 500*time.Millisecond,
		Idle:      30 * time.Second,
		AgeKnown:  true,
	}
	gotSession := Error(sessionErr)
	if gotSession != "session_rejection operation=purchases reason=authentication status=401 age=2h0m1s idle=30s" {
		t.Fatalf("unexpected SessionRejection diagnostic: %q", gotSession)
	}

	for _, tc := range []struct {
		err  error
		want string
	}{
		{&url.Error{Op: "Get", URL: "https://secret", Err: errors.New("boom")}, "*errors.errorString"},
		{x509.UnknownAuthorityError{}, "tls_unknown_authority"},
		{x509.CertificateInvalidError{Reason: x509.Expired}, "tls_cert_invalid reason=1"},
		{x509.HostnameError{Host: "example.com"}, "tls_hostname_mismatch"},
		{tls.RecordHeaderError{Msg: "bad"}, "tls_record_header"},
		{io.EOF, "eof"},
		{io.ErrUnexpectedEOF, "unexpected_eof"},
		{badDiagError{text: "line1\nline2"}, "rawlog.badDiagError"},
		{badDiagError{text: strings.Repeat("a", 513)}, "rawlog.badDiagError"},
	} {
		if got := Error(tc.err); got != tc.want {
			t.Fatalf("Error(%T) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestHandlerSuppressesFastQuietRoutesAndLogsErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "debug.log")
	closeLog, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("fail") == "1" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	handler := Handler(mux)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/state", nil))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/health", nil))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/state?fail=1", nil))

	if err := closeLog(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "begin #") {
		t.Fatalf("expected quiet routes to omit begin lines, got:\n%s", text)
	}
	if strings.Contains(text, "HTTP GET /api/state status=200") || strings.Contains(text, "HTTP GET /api/health status=200") {
		t.Fatalf("expected fast 200 quiet routes to be omitted, got:\n%s", text)
	}
	if !strings.Contains(text, "HTTP GET /api/state status=500") {
		t.Fatalf("expected 500 GET /api/state to be logged, got:\n%s", text)
	}
}

func TestShouldLogHeartbeat(t *testing.T) {
	if shouldLogHeartbeat(0, 5*time.Second, 10*time.Second) {
		t.Fatal("idle heartbeat logged too early")
	}
	if !shouldLogHeartbeat(1, 5*time.Second, 5*time.Second) {
		t.Fatal("heartbeat with pending work suppressed")
	}
	if !shouldLogHeartbeat(0, 6*time.Second, 5*time.Second) {
		t.Fatal("heartbeat with slow gap suppressed")
	}
	if !shouldLogHeartbeat(0, 5*time.Second, 30*time.Second) {
		t.Fatal("idle heartbeat interval did not fire")
	}
}
