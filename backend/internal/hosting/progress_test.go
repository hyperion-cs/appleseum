package hosting

import (
	"encoding/json"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"appleseum/backend/internal/wire"
)

func TestProgressWeightsEveryPackageBySize(t *testing.T) {
	p := new(Progress)
	p.Manifest("hosting", "trace01", []Package{{Id: "small", Size: 100}, {Id: "large", Size: 900}}, "")(true)
	// The untouched large package must already contribute to the denominator.
	// Retrying the tail of the small one cannot increase its coverage.
	for range 2 {
		transfer := p.File("hosting", "trace01", "small", 100, "")
		transfer.Sent(80, 100)
		transfer.Finish(true)
	}
	if got := p.Snapshot("hosting", "trace01"); got.Percent != 2 || got.Stage != wire.InstallTransferring {
		t.Fatalf("tail and retry: %+v", got)
	}
	transfer := p.File("hosting", "trace01", "small", 100, "")
	transfer.Sent(0, 90)
	transfer.Finish(true)
	if got := p.Snapshot("hosting", "trace01"); got.Percent != 10 || got.Stage != wire.InstallTransferring {
		t.Fatalf("small file: %+v", got)
	}
	transfer = p.File("hosting", "trace01", "large", 900, "")
	transfer.Sent(0, 450)
	if got := p.Snapshot("hosting", "trace01"); got.Percent != 55 || got.Stage != wire.InstallTransferring {
		t.Fatalf("weighted progress: %+v", got)
	}
	transfer.Sent(450, 900)
	if got := p.Snapshot("hosting", "trace01"); got.Percent != 99 || got.Stage != wire.InstallTransferring {
		t.Fatalf("response still active: %+v", got)
	}
	transfer.Finish(true)
	if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallComplete || got.Percent != 100 {
		t.Fatalf("completion: %+v", got)
	}
	if p.Snapshot("hosting", "trace02").Stage != wire.InstallWaiting || p.Snapshot("other", "trace01").Stage != wire.InstallWaiting {
		t.Fatal("attempts are not isolated")
	}
	transfer = p.File("hosting", "trace01", "small", 100, "")
	if p.Snapshot("hosting", "trace01").Stage == wire.InstallComplete {
		t.Fatal("retry still appears complete")
	}
	transfer.Finish(true)
}

func TestProgressStages(t *testing.T) {
	p := new(Progress)
	if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallWaiting {
		t.Fatalf("unknown attempt: %+v", got)
	}
	finish := p.Manifest("hosting", "trace01", []Package{{Id: "one", Size: 100}}, "")
	if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallManifest {
		t.Fatalf("manifest in flight: %+v", got)
	}
	finish(true)
	if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallWaitingIpa || got.Percent != 0 {
		t.Fatalf("manifest sent: %+v", got)
	}
}

func TestProgressSnapshotDoesNotGrowWithPackageCount(t *testing.T) {
	snapshot := func(count int) []byte {
		p := new(Progress)
		packages := make([]Package, count)
		for i := range packages {
			packages[i] = Package{Id: string(rune('a' + i)), Size: 100}
		}
		p.Manifest("hosting", "trace01", packages, "")(true)
		raw, err := json.Marshal(p.Snapshot("hosting", "trace01"))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if string(snapshot(1)) != string(snapshot(100)) {
		t.Fatal("snapshot grew with the package list")
	}
}

func TestProgressExpiryAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := new(Progress)
		p.Manifest("hosting", "trace01", []Package{{Id: "one", Size: 100}}, "")(true)
		transfer := p.File("hosting", "trace01", "one", 100, "")
		transfer.Sent(0, 43)
		transfer.Finish(false)
		time.Sleep(interruptionDelay)
		synctest.Wait()
		if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallInterrupted || got.Percent != 43 {
			t.Fatalf("interruption: %+v", got)
		}
		transfer = p.File("hosting", "trace01", "one", 100, "")
		if p.Snapshot("hosting", "trace01").Stage != wire.InstallTransferring {
			t.Fatal("retry still interrupted")
		}
		time.Sleep(2 * progressLifetime)
		synctest.Wait()
		if p.Snapshot("hosting", "trace01").Stage != wire.InstallTransferring {
			t.Fatal("active transfer expired")
		}
		transfer.Sent(43, 100)
		transfer.Finish(true)
		time.Sleep(progressLifetime - time.Second)
		synctest.Wait()
		if p.Snapshot("hosting", "trace01").Stage != wire.InstallComplete {
			t.Fatal("completion disappeared early")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallWaiting {
			t.Fatalf("idle record retained: %+v", got)
		}
		p.Manifest("hosting", "trace02", nil, "")(false)
		if got := p.Snapshot("hosting", "trace02"); got.Stage != wire.InstallFailed {
			t.Fatalf("failed manifest: %+v", got)
		}
		time.Sleep(progressLifetime)
		synctest.Wait()
		if p.Snapshot("hosting", "trace02").Stage != wire.InstallWaiting {
			t.Fatal("failed manifest retained")
		}
	})
}

func TestConcurrentProgress(t *testing.T) {
	p := new(Progress)
	p.Manifest("hosting", "trace01", []Package{{Id: "one", Size: 100}}, "")(true)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			transfer := p.File("hosting", "trace01", "one", 100, "")
			transfer.Sent(int64(i*5), int64(i*5+5))
			p.Snapshot("hosting", "trace01")
			transfer.Finish(true)
		})
	}
	wg.Wait()
	if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallComplete || got.Percent != 100 {
		t.Fatalf("concurrent coverage: %+v", got)
	}
}

func TestCanceledParallelRequestDoesNotUndoCompletion(t *testing.T) {
	p := new(Progress)
	p.Manifest("hosting", "trace01", []Package{{Id: "one", Size: 100}}, "")(true)
	canceled := p.File("hosting", "trace01", "one", 100, "")
	full := p.File("hosting", "trace01", "one", 100, "")
	full.Sent(0, 100)
	full.Finish(true)
	canceled.Finish(false)
	if p.Snapshot("hosting", "trace01").Stage != wire.InstallComplete {
		t.Fatal("a canceled parallel request undid full delivery")
	}
}

// iOS skips apps it already has, so their IPAs are never requested.
func TestProgressSettlesPackagesTheDeviceSkips(t *testing.T) {
	complete := func(skipped int) wire.InstallationProgress {
		return wire.InstallationProgress{Stage: wire.InstallComplete, Percent: 100, Skipped: skipped}
	}
	t.Run("one installed app", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := new(Progress)
			p.Manifest("hosting", "trace01", []Package{{Id: "new", Size: 900}, {Id: "installed", Size: 100}}, "")(true)
			transfer := p.File("hosting", "trace01", "new", 900, "")
			transfer.Sent(0, 900)
			transfer.Finish(true)
			time.Sleep(settleDelay - time.Second)
			synctest.Wait()
			if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallTransferring || got.Percent != 90 {
				t.Fatalf("settled too early: %+v", got)
			}
			time.Sleep(time.Second)
			synctest.Wait()
			if got := p.Snapshot("hosting", "trace01"); got != complete(1) {
				t.Fatalf("skipped app kept the attempt open: %+v", got)
			}
		})
	})
	t.Run("every app installed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := new(Progress)
			p.Manifest("hosting", "trace01", []Package{{Id: "one", Size: 100}, {Id: "two", Size: 100}}, "")(true)
			if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallWaitingIpa {
				t.Fatalf("manifest sent: %+v", got)
			}
			time.Sleep(settleDelay)
			synctest.Wait()
			if got := p.Snapshot("hosting", "trace01"); got != complete(2) {
				t.Fatalf("nothing requested: %+v", got)
			}
		})
	})
	t.Run("late request restarts the quiet period", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := new(Progress)
			p.Manifest("hosting", "trace01", []Package{{Id: "first", Size: 100}, {Id: "second", Size: 100}, {Id: "installed", Size: 100}}, "")(true)
			time.Sleep(settleDelay - time.Second)
			transfer := p.File("hosting", "trace01", "first", 100, "")
			transfer.Sent(0, 100)
			transfer.Finish(true)
			time.Sleep(settleDelay - time.Second)
			synctest.Wait()
			if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallTransferring {
				t.Fatalf("settled while the device was still downloading: %+v", got)
			}
			transfer = p.File("hosting", "trace01", "second", 100, "")
			transfer.Sent(0, 100)
			transfer.Finish(true)
			time.Sleep(settleDelay)
			synctest.Wait()
			if got := p.Snapshot("hosting", "trace01"); got != complete(1) {
				t.Fatalf("after the last download: %+v", got)
			}
		})
	})
	t.Run("an unfinished file is not skipped", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := new(Progress)
			p.Manifest("hosting", "trace01", []Package{{Id: "broken", Size: 100}, {Id: "installed", Size: 100}}, "")(true)
			transfer := p.File("hosting", "trace01", "broken", 100, "")
			transfer.Sent(0, 40)
			transfer.Finish(false)
			time.Sleep(2 * settleDelay)
			synctest.Wait()
			if got := p.Snapshot("hosting", "trace01"); got.Stage != wire.InstallInterrupted || got.Percent != 20 || got.Skipped != 0 {
				t.Fatalf("interrupted delivery: %+v", got)
			}
		})
	})
}

func TestProgressFinishReportsFullDeliveryOnceAndAutoStopScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := new(Progress)
		p.Manifest("h1", "trace01", []Package{{Id: "a", Size: 100}, {Id: "b", Size: 100}}, "")(true)
		t1 := p.File("h1", "trace01", "a", 100, "")
		t1.Sent(0, 100)
		if t1.Finish(true) {
			t.Fatal("completedAll reported while second package was not requested")
		}
		t2 := p.File("h1", "trace01", "b", 100, "")
		t2.Sent(0, 50)
		if t2.Finish(false) {
			t.Fatal("completedAll reported on broken transfer")
		}
		t2 = p.File("h1", "trace01", "b", 100, "")
		t2.Sent(0, 100)
		if !t2.Finish(true) {
			t.Fatal("expected completedAll when all packages finished")
		}
		t3 := p.File("h1", "trace01", "b", 100, "")
		t3.Sent(0, 100)
		if t3.Finish(true) {
			t.Fatal("completedAll reported twice for same attempt")
		}

		p.MarkAutoStopped("h1", "trace01", "account:one")
		snap, owner, ok := p.AutoStoppedSnapshot("h1", "trace01")
		if !ok || owner != "account:one" || snap.Stage != wire.InstallComplete || snap.Percent != 100 || !snap.AutoStopped {
			t.Fatalf("unexpected auto-stopped snapshot for owner: %+v, owner=%q ok=%t", snap, owner, ok)
		}
		p.ClearAutoStopped("h1", "trace01")
		if _, _, ok := p.AutoStoppedSnapshot("h1", "trace01"); ok {
			t.Fatal("expected ClearAutoStopped to revert auto-stop marker")
		}
		p.MarkAutoStopped("h1", "trace01", "account:one")
		time.Sleep(progressLifetime)
		synctest.Wait()
		if _, _, ok := p.AutoStoppedSnapshot("h1", "trace01"); ok {
			t.Fatal("expired auto-stopped snapshot remained available")
		}
	})
}

func TestProgressOverlappingManifestCompletesOnFinish(t *testing.T) {
	p := new(Progress)
	finish1 := p.Manifest("h1", "trace01", []Package{{Id: "a", Size: 100}}, "")
	finish2 := p.Manifest("h1", "trace01", []Package{{Id: "a", Size: 100}}, "")
	finish1(true)

	tr := p.File("h1", "trace01", "a", 100, "")
	tr.Sent(0, 100)
	if tr.Finish(true) {
		t.Fatal("completedAll reported while second manifest GET was still in flight")
	}
	if !finish2(true) {
		t.Fatal("expected overlapping manifest finish to report completion once")
	}

	finish3 := p.Manifest("h1", "trace01", []Package{{Id: "a", Size: 100}}, "")
	if finish3(true) {
		t.Fatal("completedAll reported twice on subsequent manifest finish")
	}
}

func TestObserveSnapshotAndAutoStoppedHosting(t *testing.T) {
	p := new(Progress)
	// Single foreign in-flight attempt is followed.
	p.Manifest("h1", "ph11111", []Package{{Id: "a", Size: 100}}, "")(true)
	if got := p.ObserveSnapshot("h1", "qr11111"); got.Stage != wire.InstallWaitingIpa || got.Trace != "ph11111" || got.Ambiguous {
		t.Fatalf("single foreign in-flight: %+v", got)
	}

	// Second concurrent foreign attempt makes passive observation ambiguous.
	p.Manifest("h1", "ph22222", []Package{{Id: "a", Size: 100}}, "")(true)
	if got := p.ObserveSnapshot("h1", "qr11111"); got.Stage != wire.InstallWaiting || !got.Ambiguous || got.Trace != "" {
		t.Fatalf("two concurrent foreign attempts: %+v", got)
	}

	// Matching preferTrace still takes precedence even when other attempts are active.
	p.Manifest("h1", "qr11111", []Package{{Id: "a", Size: 100}}, "")(true)
	if got := p.ObserveSnapshot("h1", "qr11111"); got.Stage != wire.InstallWaitingIpa || got.Trace != "qr11111" || got.Ambiguous {
		t.Fatalf("preferred trace precedence: %+v", got)
	}

	// Finish qr11111 on a separate hosting session to verify ambiguity clears back to the lone active attempt.
	p2 := new(Progress)
	p2.Manifest("h2", "ph11111", []Package{{Id: "a", Size: 100}}, "")(true)
	p2.Manifest("h2", "ph22222", []Package{{Id: "a", Size: 100}}, "")(true)
	if got := p2.ObserveSnapshot("h2", "qr22222"); !got.Ambiguous {
		t.Fatalf("expected ambiguous for h2: %+v", got)
	}
	t1 := p2.File("h2", "ph11111", "a", 100, "")
	t1.Sent(0, 100)
	t1.Finish(true)
	if got := p2.ObserveSnapshot("h2", "qr22222"); got.Stage != wire.InstallWaitingIpa || got.Trace != "ph22222" || got.Ambiguous {
		t.Fatalf("expected fallback to sole active attempt ph22222: %+v", got)
	}

	// When no attempt is in flight, newest terminal attempt by seq is returned.
	t2 := p2.File("h2", "ph22222", "a", 100, "")
	t2.Sent(0, 100)
	t2.Finish(true)
	if got := p2.ObserveSnapshot("h2", "qr22222"); got.Stage != wire.InstallComplete || got.Trace != "ph22222" {
		t.Fatalf("expected newest completed attempt ph22222: %+v", got)
	}

	// AutoStoppedHostingSnapshot falls back to the newest auto-stopped trace for the hosting.
	p2.MarkAutoStopped("h2", "ph11111", "account:one")
	p2.MarkAutoStopped("h2", "ph22222", "account:one")
	snap, owner, ok := p2.AutoStoppedHostingSnapshot("h2", "qr22222")
	if !ok || owner != "account:one" || !snap.AutoStopped || snap.Trace != "ph22222" || snap.Stage != wire.InstallComplete {
		t.Fatalf("auto-stopped fallback: ok=%t owner=%q snap=%+v", ok, owner, snap)
	}
	snap, owner, ok = p2.AutoStoppedHostingSnapshot("h2", "ph11111")
	if !ok || owner != "account:one" || snap.Trace != "ph11111" {
		t.Fatalf("auto-stopped prefer trace: ok=%t owner=%q snap=%+v", ok, owner, snap)
	}
}
