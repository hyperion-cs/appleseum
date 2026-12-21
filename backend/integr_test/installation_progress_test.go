package integration_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"

	server "appleseum/backend/internal/app"
	"appleseum/backend/internal/wire"
)

func TestInstallationProgressFlow(t *testing.T) {
	h := launch(t, t.TempDir(), nil)
	defer h.close()
	var ids []string
	sizes := map[string]int64{}
	var total int64
	for _, name := range []string{"One", "Two"} {
		data := importFixture(t, "test.progress."+name, name)
		id := doImport(t, h.client, importRequest(t, h.http.URL, h.csrf, "file.ipa", data), 201)
		ids = append(ids, id)
		sizes[id] = int64(len(data))
		total += int64(len(data))
	}
	var hosting wire.Hosting
	h.request(t, "POST", "/api/hostings", wire.HostingRequest{Ids: ids, AutoStop: new(false)}, 201, &hosting)
	if hosting.AutoStop {
		t.Fatal("expected AutoStop=false when explicitly disabled")
	}
	read := func(trace string) wire.InstallationProgress {
		t.Helper()
		var got wire.InstallationProgress
		raw := h.request(t, "GET", "/api/hostings/"+hosting.Id+"/progress/"+trace, nil, 200, &got)
		if bytes.Contains(raw, []byte(`"files"`)) || bytes.Contains(raw, []byte(`"name"`)) {
			t.Fatal("progress exposes an unbounded file list")
		}
		return got
	}
	if got := read("abc1234"); got.Stage != wire.InstallWaiting {
		t.Fatal(got)
	}
	request := func(method, path, ranges string, status int) []byte {
		t.Helper()
		req, _ := http.NewRequest(method, path, nil)
		if ranges != "" {
			req.Header.Set("Range", ranges)
		}
		response, err := h.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status {
			t.Fatalf("delivery: %d %s %v", response.StatusCode, body, err)
		}
		return body
	}
	manifestPath := "/manifests/" + hosting.Id + ".plist?trace_id=abc1234"
	request("HEAD", h.dist.URL+manifestPath, "", 200)
	if read("abc1234").Stage != wire.InstallWaiting {
		t.Fatal("HEAD created an installation attempt")
	}
	raw := request("GET", h.dist.URL+manifestPath, "", 200)
	var manifest struct {
		Items []struct {
			Assets []struct {
				Url string `plist:"url"`
			} `plist:"assets"`
		} `plist:"items"`
	}
	if _, err := plist.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	got := read("abc1234")
	if got.Stage != wire.InstallWaitingIpa || got.Percent != 0 {
		t.Fatalf("manifest state: %+v", got)
	}
	var sent int64
	for i, item := range manifest.Items {
		asset, err := url.Parse(item.Assets[0].Url)
		if err != nil || asset.Query().Get("trace_id") != "abc1234" {
			t.Fatalf("trace missing: %v %v", asset, err)
		}
		path := h.http.URL + asset.RequestURI()
		request("HEAD", path, "", 200)
		if i == 0 && read("abc1234").Stage != wire.InstallWaitingIpa {
			t.Fatal("HEAD counted as an IPA download")
		}
		request("GET", path, "bytes=0-9", 206)
		first := read("abc1234").Percent
		expected := int(float64(sent+10) / float64(total) * 100)
		if first != expected {
			t.Fatalf("weighted progress: got %d, want %d", first, expected)
		}
		request("GET", path, "bytes=0-9", 206)
		if read("abc1234").Percent != first {
			t.Fatal("retry increased coverage")
		}
		request("GET", path, "", 200)
		id := strings.TrimSuffix(asset.Path[strings.LastIndex(asset.Path, "/")+1:], ".ipa")
		sent += sizes[id]
		if i == 0 && read("abc1234").Stage == wire.InstallComplete {
			t.Fatal("completed before all packages were sent")
		}
	}
	if got := read("abc1234"); got.Stage != wire.InstallComplete || got.Percent != 100 {
		t.Fatal("attempt not completed")
	}
	if got := read("xyz9876"); got.Stage != wire.InstallWaiting {
		t.Fatal("other trace saw progress")
	}
	request("GET", h.dist.URL+"/manifests/"+hosting.Id+".plist?trace_id=invalid!", "", 400)
	h.request(t, "GET", "/api/hostings/"+hosting.Id+"/progress/invalid!", nil, 404, nil)
	h.request(t, "POST", "/api/hostings/stop", wire.Selection{Ids: []string{hosting.Id}}, 204, nil)
	h.request(t, "GET", "/api/hostings/"+hosting.Id+"/progress/abc1234", nil, 404, nil)
}

func TestInstallationProgressReportsDeviceFromUserAgent(t *testing.T) {
	h := launch(t, t.TempDir(), nil)
	defer h.close()
	data := importFixture(t, "test.progress.device", "DeviceApp")
	id := doImport(t, h.client, importRequest(t, h.http.URL, h.csrf, "file.ipa", data), 201)

	var hosting wire.Hosting
	h.request(t, "POST", "/api/hostings", wire.HostingRequest{Ids: []string{id}, AutoStop: new(false)}, 201, &hosting)

	fetchManifest := func(trace, ua string) {
		t.Helper()
		req, _ := http.NewRequest("GET", h.dist.URL+"/manifests/"+hosting.Id+".plist?trace_id="+trace, nil)
		req.Header.Set("User-Agent", ua)
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("manifest status %d", resp.StatusCode)
		}
	}

	fetchManifest("dev0001", "com.apple.appstored/1.0 iOS/27.2.1 model/iPhone12,3 hwp/t8030 build/24B156 (6; dt:205) AMS/1")
	var withDevice wire.InstallationProgress
	h.request(t, "GET", "/api/hostings/"+hosting.Id+"/progress/dev0001", nil, 200, &withDevice)
	want := wire.InstallDevice{Name: "iPhone 11 Pro", OsName: "iOS", OsVersion: "27.2.1"}
	if withDevice.Device == nil || *withDevice.Device != want {
		t.Fatalf("device = %+v, want %+v", withDevice.Device, want)
	}

	fetchManifest("dev0002", "appstored/1 CFNetwork/3826.500.131 Darwin/26.2.0")
	var shortUa wire.InstallationProgress
	h.request(t, "GET", "/api/hostings/"+hosting.Id+"/progress/dev0002", nil, 200, &shortUa)
	if shortUa.Device != nil {
		t.Fatalf("expected nil device for short CFNetwork UA, got %+v", shortUa.Device)
	}
}

func TestInstallationProgressRespectsHostingScope(t *testing.T) {
	_, ts, _ := publicAppWithSharedApps(t, true)
	one, two := newBrowser(t, ts), newBrowser(t, ts)
	one.login("one@example.test", "fixture")
	two.login("two@example.test", "fixture")
	item := one.download("1")
	var hosting wire.Hosting
	one.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, 201, &hosting)
	one.request("GET", "/api/hostings/"+hosting.Id+"/progress/abc1234", nil, 200, nil)
	two.request("GET", "/api/hostings/"+hosting.Id+"/progress/abc1234", nil, 404, nil)
}

func TestInstallationAutoStopAfterDelivery(t *testing.T) {
	h := launch(t, t.TempDir(), nil)
	defer func() { h.close() }()

	var ids []string
	for _, name := range []string{"One", "Two"} {
		data := importFixture(t, "test.autostop."+name, name)
		ids = append(ids, doImport(t, h.client, importRequest(t, h.http.URL, h.csrf, "file.ipa", data), 201))
	}

	var hosting wire.Hosting
	h.request(t, "POST", "/api/hostings", wire.Selection{Ids: ids}, 201, &hosting)
	if !hosting.AutoStop {
		t.Fatal("expected AutoStop=true by default")
	}

	getDelivery := func(path string, status int) {
		t.Helper()
		resp, err := h.client.Get(path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != status {
			t.Fatalf("GET %s status=%d, want %d", path, resp.StatusCode, status)
		}
	}

	getDelivery(h.dist.URL+"/manifests/"+hosting.Id+".plist?trace_id=abc1234", 200)
	// First IPA completes: second is still pending, so hosting stays active.
	getDelivery(h.http.URL+"/packages/"+hosting.Id+"/"+ids[0]+".ipa?trace_id=abc1234", 200)
	var state wire.State
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if state.HostingCount != 1 {
		t.Fatalf("hosting stopped after partial delivery: count=%d", state.HostingCount)
	}

	// Second IPA completes: hosting auto-stops, while progress endpoint keeps returning autoStopped=true.
	getDelivery(h.http.URL+"/packages/"+hosting.Id+"/"+ids[1]+".ipa?trace_id=abc1234", 200)
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if state.HostingCount != 0 {
		t.Fatalf("hosting did not auto-stop after full delivery: count=%d", state.HostingCount)
	}
	h.request(t, "GET", "/api/hostings/"+hosting.Id, nil, 404, nil)

	var snap wire.InstallationProgress
	h.request(t, "GET", "/api/hostings/"+hosting.Id+"/progress/abc1234", nil, 200, &snap)
	if snap.Stage != wire.InstallComplete || snap.Percent != 100 || !snap.AutoStopped {
		t.Fatalf("unexpected auto-stopped progress snapshot: %+v", snap)
	}
}

func TestHostingUpdateAndLocalIdleSweeper(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	app, err := newTestServer(server.Config{
		DataDir:              dir,
		HostingIdleTimeout:   150 * time.Millisecond,
		HostingSweepInterval: 25 * time.Millisecond,
		Artwork:              func(context.Context, string) ([]byte, error) { return testIcon(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	h := &harness{artworkCalls: &atomic.Int32{}, app: app, http: httptest.NewServer(app.Handler()), dist: httptest.NewServer(app.Distribution()), client: client}
	var initState wire.State
	h.request(t, "GET", "/api/state", nil, 200, &initState)
	h.csrf = initState.Csrf
	defer func() { h.close() }()

	id1 := doImport(t, h.client, importRequest(t, h.http.URL, h.csrf, "one.ipa", importFixture(t, "test.local.sweep.1", "One")), 201)
	id2 := doImport(t, h.client, importRequest(t, h.http.URL, h.csrf, "two.ipa", importFixture(t, "test.local.sweep.2", "Two")), 201)

	var persistent, autoExpire wire.Hosting
	h.request(t, "POST", "/api/hostings", wire.Selection{Ids: []string{id1}}, 201, &persistent)
	h.request(t, "POST", "/api/hostings", wire.Selection{Ids: []string{id2}}, 201, &autoExpire)

	var updated wire.Hosting
	h.request(t, "PUT", "/api/hostings/"+persistent.Id, wire.HostingUpdateRequest{AutoStop: false}, 200, &updated)
	if updated.AutoStop || updated.Id != persistent.Id {
		t.Fatalf("unexpected update result: %+v", updated)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var state wire.State
		h.request(t, "GET", "/api/state", nil, 200, &state)
		if state.HostingCount == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	var page wire.HostingPage
	h.request(t, "GET", "/api/hostings", nil, 200, &page)
	if page.Total != 1 || page.Items[0].Id != persistent.Id || page.Items[0].AutoStop {
		t.Fatalf("expected only persistent hosting to survive local idle sweep: %+v", page)
	}
}

func TestInstallationProgressObserveFallback(t *testing.T) {
	t.Run("local single foreign, ambiguous, and auto-stop", func(t *testing.T) {
		h := launch(t, t.TempDir(), nil)
		defer h.close()
		data := importFixture(t, "test.progress.observe", "ObserveApp")
		id := doImport(t, h.client, importRequest(t, h.http.URL, h.csrf, "file.ipa", data), 201)

		var hosting wire.Hosting
		h.request(t, "POST", "/api/hostings", wire.HostingRequest{Ids: []string{id}, AutoStop: new(true)}, 201, &hosting)

		getManifest := func(trace, ua string) {
			t.Helper()
			req, _ := http.NewRequest("GET", h.dist.URL+"/manifests/"+hosting.Id+".plist?trace_id="+trace, nil)
			if ua != "" {
				req.Header.Set("User-Agent", ua)
			}
			resp, err := h.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			_, _ = io.Copy(io.Discard, resp.Body)
			if resp.StatusCode != 200 {
				t.Fatalf("manifest status %d", resp.StatusCode)
			}
		}

		ua := "com.apple.appstored/1.0 iOS/27.2.1 model/iPhone12,3 hwp/t8030 build/24B156 (6; dt:205) AMS/1"
		getManifest("ph11111", ua)

		var strict wire.InstallationProgress
		h.request(t, "GET", "/api/hostings/"+hosting.Id+"/progress/qr11111", nil, 200, &strict)
		if strict.Stage != wire.InstallWaiting || strict.Device != nil {
			t.Fatalf("strict trace should not see foreign attempt: %+v", strict)
		}

		var observed wire.InstallationProgress
		h.request(t, "GET", "/api/hostings/"+hosting.Id+"/progress/qr11111?observe=1", nil, 200, &observed)
		wantDevice := wire.InstallDevice{Name: "iPhone 11 Pro", OsName: "iOS", OsVersion: "27.2.1"}
		if observed.Stage != wire.InstallWaitingIpa || observed.Trace != "ph11111" || observed.Ambiguous || observed.Device == nil || *observed.Device != wantDevice {
			t.Fatalf("observe single foreign attempt: %+v", observed)
		}

		getManifest("ph22222", ua)
		var ambiguous wire.InstallationProgress
		h.request(t, "GET", "/api/hostings/"+hosting.Id+"/progress/qr11111?observe=1", nil, 200, &ambiguous)
		if ambiguous.Stage != wire.InstallWaiting || !ambiguous.Ambiguous {
			t.Fatalf("expected ambiguous for two concurrent foreign attempts: %+v", ambiguous)
		}

		resp, err := h.client.Get(h.http.URL + "/packages/" + hosting.Id + "/" + id + ".ipa?trace_id=ph11111")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("package status %d", resp.StatusCode)
		}

		var autoStopped wire.InstallationProgress
		h.request(t, "GET", "/api/hostings/"+hosting.Id+"/progress/qr11111?observe=1", nil, 200, &autoStopped)
		if autoStopped.Stage != wire.InstallComplete || !autoStopped.AutoStopped || autoStopped.Trace != "ph11111" || autoStopped.Device == nil || *autoStopped.Device != wantDevice {
			t.Fatalf("expected auto-stopped foreign snapshot via observe=1: %+v", autoStopped)
		}
	})

	t.Run("public scope prevents foreign observer", func(t *testing.T) {
		_, ts, _ := publicAppWithSharedApps(t, true)
		one, two := newBrowser(t, ts), newBrowser(t, ts)
		one.login("one@example.test", "fixture")
		two.login("two@example.test", "fixture")
		item := one.download("1")
		var hosting wire.Hosting
		one.request("POST", "/api/hostings", wire.Selection{Ids: []string{item.Id}}, 201, &hosting)
		one.request("GET", "/api/hostings/"+hosting.Id+"/progress/qr11111?observe=1", nil, 200, nil)
		two.request("GET", "/api/hostings/"+hosting.Id+"/progress/qr11111?observe=1", nil, 404, nil)
	})
}
