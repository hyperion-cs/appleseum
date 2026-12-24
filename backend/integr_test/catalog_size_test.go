package integration_test

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"

	"appleseum/backend/internal/wire"
)

func TestCatalogUsesSavedIpaSizesInDisplayAndPaging(t *testing.T) {
	dir := t.TempDir()
	h := launch(t, dir, nil)
	defer h.close()
	h.login(t, "first")
	h.refresh(t)
	db, err := sql.Open("sqlite", filepath.Join(dir, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ownerAnch string
	if err = db.QueryRow("SELECT anch FROM accounts LIMIT 1").Scan(&ownerAnch); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT OR IGNORE INTO accounts(anch,vault) VALUES('other',X'')"); err != nil {
		t.Fatal(err)
	}
	for i, file := range []struct {
		app, size int64
		owner     string
	}{{1, 100, ownerAnch}, {2, 300, ownerAnch}, {2, 400, ownerAnch}, {4, 200, "other"}} {
		_, err = db.Exec("INSERT INTO packages(id,app_id,name,account_anch,bundle,version,size,created_at) VALUES(?,?,?,?,?,?,?,?)", fmt.Sprintf("01900000-0000-7000-8000-%012d", i+1), file.app, "Fixture", file.owner, "test.app", "1", file.size, "2026-11-04T12:00:00Z")
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, direction := range []string{"asc", "desc"} {
		seen := map[string]bool{}
		cursor := ""
		hasLast := false
		seenNil := false
		var last int64
		var pages []wire.CatalogPage
		for {
			var page wire.CatalogPage
			h.request(t, "GET", "/api/catalog?limit=3&sort=size&direction="+direction+cursor, nil, 200, &page)
			pages = append(pages, page)
			for _, app := range page.Items {
				if seen[app.Id] {
					t.Fatal("size cursor repeated app", app.Id)
				}
				seen[app.Id] = true
				if app.Size == nil {
					seenNil = true
				} else {
					if seenNil {
						t.Fatal("unknown size appeared before known size", direction, app.Id)
					}
					if hasLast && (direction == "asc" && *app.Size < last || direction == "desc" && *app.Size > last) {
						t.Fatal("display size and sort/cursor disagree", app.Id, *app.Size, last)
					}
					last = *app.Size
					hasLast = true
					if expected, ok := map[string]int64{"1": 100, "2": 400, "3": 3_000_000, "4": 200}[app.Id]; ok && *app.Size != expected {
						t.Fatal("wrong size source", app.Id, *app.Size, expected)
					}
				}
				if app.Id == "6" && app.Size != nil {
					t.Fatal("invented size for unknown delisted app")
				}
			}
			if !page.Next {
				break
			}
			cursor = "&cursor=" + url.QueryEscape(page.Items[len(page.Items)-1].Cursor)
		}
		if len(seen) != 32 {
			t.Fatal("size paging lost apps", len(seen))
		}
		if !seenNil {
			t.Fatal("expected unknown size rows in fixture", direction)
		}
		if direction == "asc" {
			for i := 1; i < len(pages); i++ {
				hasNil := false
				for _, app := range pages[i].Items {
					if app.Size == nil {
						hasNil = true
						break
					}
				}
				if !hasNil {
					continue
				}
				var prev wire.CatalogPage
				h.request(t, "GET", "/api/catalog?limit=3&sort=size&direction=asc&move=prev&cursor="+url.QueryEscape(pages[i].Items[0].Cursor), nil, 200, &prev)
				if len(prev.Items) != len(pages[i-1].Items) {
					t.Fatalf("prev page length mismatch: got %d want %d", len(prev.Items), len(pages[i-1].Items))
				}
				for j := range prev.Items {
					if prev.Items[j].Id != pages[i-1].Items[j].Id {
						t.Fatalf("prev page item mismatch at %d: got %s want %s", j, prev.Items[j].Id, pages[i-1].Items[j].Id)
					}
				}
				break
			}
		}
	}
	if _, err = db.Exec("DELETE FROM packages WHERE app_id IN (1,2)"); err != nil {
		t.Fatal(err)
	}
	var page wire.CatalogPage
	h.request(t, "GET", "/api/catalog?limit=128", nil, 200, &page)
	for _, app := range page.Items {
		if app.Id == "1" && (app.InLibrary || app.Size == nil || *app.Size != 1_000_000) {
			t.Fatal("deletion did not restore store size", app)
		}
		if app.Id == "2" && (app.InLibrary || app.Size != nil) {
			t.Fatal("deleted IPA size remained", app)
		}
	}
}
