package integration_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"appleseum/backend/internal/wire"
)

func TestHostingsRejectExactSetsAndAllowOverlap(t *testing.T) {
	dir := t.TempDir()
	h := launch(t, dir, nil)
	defer func() { h.close() }()
	ids := []string{}
	for i := 1; i <= 3; i++ {
		id := doImport(t, h.client, importRequest(t, h.http.URL, h.csrf, "file.ipa", importFixture(t, fmt.Sprintf("test.hosting.%d", i), fmt.Sprintf("App %d", i))), 201)
		ids = append(ids, id)
	}
	var single, triple, pair, otherPair, repeated wire.Hosting
	h.request(t, "POST", "/api/hostings", wire.Selection{Ids: ids[:1]}, 201, &single)
	h.request(t, "POST", "/api/hostings", wire.Selection{Ids: ids}, 201, &triple)
	h.request(t, "POST", "/api/hostings", wire.Selection{Ids: ids[:2]}, 201, &pair)
	h.request(t, "POST", "/api/hostings", wire.Selection{Ids: ids[1:]}, 201, &otherPair)
	if single.Id == triple.Id || pair.Id == otherPair.Id {
		t.Fatal("different sets were treated as identical")
	}
	for _, input := range []wire.Selection{{Ids: []string{ids[2], ids[0], ids[1]}}, {Filter: &wire.Filter{}}} {
		var failure struct{ Code string }
		h.request(t, "POST", "/api/hostings", input, 409, &failure)
		if failure.Code != "hosting_duplicate" {
			t.Fatalf("identical set did not return a duplicate error: %+v", failure)
		}
	}
	var failure struct{ Code string }
	h.request(t, "POST", "/api/hostings", wire.Selection{Filter: &wire.Filter{Query: "App 1"}}, 409, &failure)
	if failure.Code != "hosting_duplicate" {
		t.Fatal("selection by query bypassed set deduplication")
	}
	h.request(t, "POST", "/api/hostings", wire.Selection{Ids: []string{ids[1], ids[0]}}, 409, &failure)
	if failure.Code != "hosting_duplicate" {
		t.Fatal("reordered set bypassed hosting deduplication")
	}
	var state wire.State
	h.request(t, "GET", "/api/state", nil, 200, &state)
	if state.HostingCount != 4 {
		t.Fatalf("wrong number of unique hostings: %d", state.HostingCount)
	}
	h.request(t, "POST", "/api/hostings/stop", wire.Selection{Ids: []string{single.Id}}, 204, nil)
	h.request(t, "POST", "/api/hostings", wire.Selection{Ids: ids[:1]}, 201, &repeated)
	if repeated.Id == single.Id {
		t.Fatal("stopped hosting was reused")
	}
}

func TestConcurrentBrowserHostingRequests(t *testing.T) {
	const count = 8

	cases := []struct {
		name        string
		secondLogin string
		wantCreated int
	}{
		{name: "same owner creates one hosting", secondLogin: "one@example.test", wantCreated: 1},
		{name: "different owners create independent hostings", secondLogin: "two@example.test", wantCreated: 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ts, _ := publicAppWithSharedApps(t, true)
			one, two := newBrowser(t, ts), newBrowser(t, ts)
			one.login("one@example.test", "fixture")
			two.login(tc.secondLogin, "fixture")
			item := one.download("1")
			browsers := []*browser{one, two}
			body, err := json.Marshal(wire.Selection{Ids: []string{item.Id}})
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				status  int
				hosting wire.Hosting
				code    string
				err     error
			}
			start, results := make(chan struct{}), make(chan result, count)
			for i := range count {
				b := browsers[i%len(browsers)]
				go func() {
					<-start
					request, err := http.NewRequest("POST", ts.URL+"/api/hostings", bytes.NewReader(body))
					if err != nil {
						results <- result{err: err}
						return
					}
					request.Header.Set("Content-Type", "application/json")
					request.Host = publicHost
					request.Header.Set("Origin", "https://"+publicHost)
					request.Header.Set("X-CSRF-Token", b.csrf)
					response, err := b.client.Do(request)
					if err != nil {
						results <- result{err: err}
						return
					}
					defer response.Body.Close()
					got := result{status: response.StatusCode}
					if response.StatusCode == 409 {
						var failure struct{ Code string }
						got.err = json.NewDecoder(response.Body).Decode(&failure)
						got.code = failure.Code
					} else {
						got.err = json.NewDecoder(response.Body).Decode(&got.hosting)
					}
					results <- got
				}()
			}
			close(start)
			created, blocked := 0, 0
			hostingIds := make(map[string]bool)
			for range count {
				got := <-results
				if got.err == nil && got.status == 409 && got.code == "hosting_duplicate" {
					blocked++
					continue
				}
				if got.err != nil || got.status != 201 || got.hosting.Id == "" {
					t.Fatalf("concurrent hosting failed: %+v", got)
				}
				created++
				hostingIds[got.hosting.Id] = true
			}
			if created != tc.wantCreated || len(hostingIds) != tc.wantCreated || blocked != count-tc.wantCreated || one.state().HostingCount != 1 || two.state().HostingCount != 1 {
				t.Fatalf("unexpected concurrent hosting result: created=%d unique=%d blocked=%d counts=(%d,%d)", created, len(hostingIds), blocked, one.state().HostingCount, two.state().HostingCount)
			}
		})
	}
}
