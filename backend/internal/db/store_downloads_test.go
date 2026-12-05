package db

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/wire"
	"github.com/hyperion-cs/appleseum/applekit/ipa"
)

func TestStoreDownloadLifecycleAndSourceDetails(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if _, err := s.conn.Exec("INSERT INTO sessions(id,scope,csrf) VALUES('local','local','fixture')"); err != nil {
		t.Fatal(err)
	}
	scope := Scope{}
	id := NewId()
	cdHash := "0123456789abcdef0123456789abcdef01234567"
	item := StoreDownloadInput{
		Id:         id,
		StoreId:    "hyperion-cs/appleseum-store",
		Name:       "РСХБ",
		Bundle:     "ru.rshb.dbo",
		Version:    "22.10.2",
		Build:      "22.10.2",
		MinOs:      "12.0",
		ReleasedAt: "2022-11-08T08:03:06Z",
		CdHash:     cdHash,
		Url:        "https://example.com/rshb.ipa",
		Sha256:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		AppId:      1_117_817_509,
		Size:       100,
	}
	enqueued, err := s.EnqueueStoreDownloads(ctx, scope, "local", []StoreDownloadInput{item})
	if err != nil || enqueued != 1 {
		t.Fatalf("enqueue store download: enqueued=%d err=%v", enqueued, err)
	}
	// Duplicate active store job is deduplicated.
	dupItem := item
	dupItem.Id = NewId()
	if dup, err := s.EnqueueStoreDownloads(ctx, scope, "local", []StoreDownloadInput{dupItem}); err != nil || dup != 0 {
		t.Fatalf("expected active dedup: dup=%d err=%v", dup, err)
	}
	// App Store session queue must ignore store jobs.
	if queued, err := s.Queued(ctx, "local"); err != nil || queued {
		t.Fatalf("apple Queued saw store job: queued=%v err=%v", queued, err)
	}
	if queued, err := s.HasQueuedStoreDownloads(ctx); err != nil || !queued {
		t.Fatalf("HasQueuedStoreDownloads: queued=%v err=%v", queued, err)
	}
	job, ok, err := s.ClaimStoreDownload(ctx)
	if err != nil || !ok || job.Id != id || job.CdHash != cdHash || job.Url != item.Url {
		t.Fatalf("ClaimStoreDownload: ok=%v job=%+v err=%v", ok, job, err)
	}
	// Fail then requeue via Retry (without Apple sign-in).
	if err := s.FinishDownload(ctx, id, wire.Failed, fault.DownloadFailed); err != nil {
		t.Fatal(err)
	}
	appCount, storeCount, err := s.RequeueFailedDownloads(ctx, scope, "local", false, []string{id})
	if err != nil || appCount != 0 || storeCount != 1 {
		t.Fatalf("RequeueFailedDownloads: app=%d store=%d err=%v", appCount, storeCount, err)
	}
	job, ok, err = s.ClaimStoreDownload(ctx)
	if err != nil || !ok {
		t.Fatalf("re-claim after retry: ok=%v err=%v", ok, err)
	}
	partial := filepath.Join(s.Directory(), "packages", id+".partial")
	if err := os.WriteFile(partial, []byte("ipa-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.PublishStoreDownload(ctx, partial, ipa.Metadata{
		Bundle:         "ru.rshb.dbo",
		Name:           "РСХБ",
		DisplayVersion: "22.10.2",
		Version:        "22.10.2",
		MinimumOs:      "12.0",
	}, job, 9); err != nil {
		t.Fatalf("PublishStoreDownload: %v", err)
	}
	detail, err := s.PackageDetailRecord(ctx, scope, id)
	if err != nil || detail.Source != wire.PackageSourceStore || detail.SourceStore != "hyperion-cs/appleseum-store" || detail.ReleasedAt != item.ReleasedAt {
		t.Fatalf("PackageDetailRecord: %+v err=%v", detail, err)
	}
	snap, err := s.StoreLibrarySnapshot(ctx, scope)
	if err != nil || len(snap) != 1 || snap[0].Bundle != "ru.rshb.dbo" || snap[0].CdHash != cdHash {
		t.Fatalf("StoreLibrarySnapshot: %+v err=%v", snap, err)
	}
	// Ready package prevents enqueueing the same version again.
	again := item
	again.Id = NewId()
	if enq, err := s.EnqueueStoreDownloads(ctx, scope, "local", []StoreDownloadInput{again}); err != nil || enq != 0 {
		t.Fatalf("expected ready dedup: enq=%d err=%v", enq, err)
	}
}
