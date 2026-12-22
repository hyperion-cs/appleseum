package rawlog

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartupBufferReplaysOnLateStart(t *testing.T) {
	defer ResetStartup()
	defer Close()

	BeginStartup()
	Log("startup step %s", "alpha")
	end := Begin("startup span")
	end()
	FreezeStartup()

	Log("ignored after freeze")

	path := filepath.Join(t.TempDir(), "logs", "debug.log")
	stop, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	if err := stop(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		"startup replay begin",
		"startup step alpha",
		"begin #1 startup span",
		"end #1 startup span",
		"startup replay end",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	if strings.Contains(text, "ignored after freeze") {
		t.Fatalf("post-freeze line leaked into startup replay: %s", text)
	}

	// Re-starting on a non-empty file must not duplicate startup replay.
	stop2, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := stop2(); err != nil {
		t.Fatal(err)
	}
	afterToggle, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(afterToggle), "startup replay begin"); count != 1 {
		t.Fatalf("startup replay count = %d, want 1: %s", count, afterToggle)
	}
}

type testFaultError string

func (e testFaultError) Error() string     { return string(e) }
func (e testFaultError) FaultCode() string { return string(e) }

func TestErrorFormatsFaultCode(t *testing.T) {
	if got := Error(testFaultError("not_found")); got != "fault=not_found" {
		t.Fatalf("Error(fault) = %q, want fault=not_found", got)
	}
}

func TestDynamicHandlerAndWatchActivateOnLateStart(t *testing.T) {
	defer ResetStartup()
	defer resetProbeTarget()
	defer Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	Watch(ctx, func() {})
	watchersMu.Lock()
	countBefore := len(watchers)
	watchersMu.Unlock()
	if countBefore == 0 {
		t.Fatal("watcher was not registered before rawlog start")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/profile", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := Handler(mux)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/profile", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("disabled handler status = %d, want 200", rec.Code)
	}

	path := filepath.Join(t.TempDir(), "logs", "debug.log")
	started, err := EnsureStarted(path)
	if err != nil {
		t.Fatal(err)
	}
	if !started {
		t.Fatal("EnsureStarted returned false on initial start")
	}
	startedAgain, err := EnsureStarted(path)
	if err != nil {
		t.Fatal(err)
	}
	if startedAgain {
		t.Fatal("EnsureStarted returned true when already active")
	}

	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/profile", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("enabled handler status = %d, want 200", rec2.Code)
	}

	if err := Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "HTTP GET /api/profile status=200") {
		t.Fatalf("late-started handler did not log request: %s", data)
	}

	cancel()
}

func TestClearRemovesActiveAndRotatedLogs(t *testing.T) {
	defer ResetStartup()
	defer Close()

	BeginStartup()
	Log("startup clear marker")
	FreezeStartup()

	dir := t.TempDir()
	path := Path(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".1", []byte("backup 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".2", []byte("backup 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	stop, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	Log("before clear marker")
	if got := Backups(path); got != 2 {
		t.Fatalf("Backups = %d, want 2", got)
	}
	if err := Clear(path); err != nil {
		t.Fatalf("Clear active: %v", err)
	}
	if got := Backups(path); got != 0 {
		t.Fatalf("Backups after clear = %d, want 0", got)
	}
	for _, backup := range []string{path + ".1", path + ".2"} {
		if _, err := os.Stat(backup); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("rotated archive %s still exists: %v", backup, err)
		}
	}
	Log("after clear marker")
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "before clear marker") {
		t.Fatalf("old log survived Clear: %s", text)
	}
	for _, want := range []string{"raw log cleared", "raw logging started", "startup clear marker", "after clear marker"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q after Clear: %s", want, text)
		}
	}

	if err := os.WriteFile(path+".1", []byte("stopped backup\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Clear(path); err != nil {
		t.Fatalf("Clear stopped: %v", err)
	}
	for _, target := range []string{path, path + ".1"} {
		if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("file %s still exists after stopped Clear: %v", target, err)
		}
	}
}

func TestPrivacySanitizers(t *testing.T) {
	mounts := []byte("/dev/disk1 /srv/alice/work ext4 rw,relatime 0 0\n//nas.local/share /mnt/alice cifs username=alice 0 0\nproc /proc proc rw 0 0\n")
	gotMounts := sanitizeMounts(mounts)
	if gotMounts != "fstypes=cifs,ext4,proc" {
		t.Fatalf("sanitizeMounts = %q", gotMounts)
	}
	for _, leak := range []string{"alice", "nas.local", "/mnt", "/srv"} {
		if strings.Contains(gotMounts, leak) {
			t.Fatalf("sanitizeMounts leaked %q: %q", leak, gotMounts)
		}
	}

	resolv := []byte("# corp VPN\nsearch corp.internal home.arpa\ndomain corp.internal\nnameserver 1.1.1.1\noptions edns0\n")
	gotResolv := sanitizeResolvConf(resolv)
	for _, want := range []string{"search <redacted>", "domain <redacted>", "nameserver 1.1.1.1", "options edns0"} {
		if !strings.Contains(gotResolv, want) {
			t.Fatalf("sanitizeResolvConf missing %q: %q", want, gotResolv)
		}
	}
	for _, leak := range []string{"corp", "home.arpa", "VPN"} {
		if strings.Contains(gotResolv, leak) {
			t.Fatalf("sanitizeResolvConf leaked %q: %q", leak, gotResolv)
		}
	}

	dnsErr := Error(&net.DNSError{Name: "Alices-iPhone.local.", Server: "192.168.1.1:53", IsNotFound: true})
	if strings.Contains(dnsErr, "Alice") || !strings.Contains(dnsErr, `name="<local>"`) {
		t.Fatalf("DNSError leaked personal .local hostname: %s", dnsErr)
	}
	appleseumDns := Error(&net.DNSError{Name: "appleseum.local", Server: "192.168.1.1:53"})
	if !strings.Contains(appleseumDns, `name="appleseum.local"`) {
		t.Fatalf("appleseum.local was unexpectedly redacted: %s", appleseumDns)
	}
}

func TestEpochAdvancesOnStartAndActiveClear(t *testing.T) {
	defer ResetStartup()
	defer Close()

	path := Path(t.TempDir())
	before := Epoch()
	closeLog, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	afterStart := Epoch()
	if afterStart <= before {
		t.Fatalf("Epoch() did not advance on Start: before=%d after=%d", before, afterStart)
	}
	if err := Clear(path); err != nil {
		t.Fatal(err)
	}
	afterClear := Epoch()
	if afterClear <= afterStart {
		t.Fatalf("Epoch() did not advance on active Clear: before=%d after=%d", afterStart, afterClear)
	}
	if err := closeLog(); err != nil {
		t.Fatal(err)
	}
}
