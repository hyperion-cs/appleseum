package hosting

import (
	"slices"
	"testing"
	"time"
)

func TestActivityTouchAndExpired(t *testing.T) {
	current := time.Date(2_026, 12, 13, 0, 0, 0, 0, time.UTC)
	act := &Activity{now: func() time.Time { return current }}
	timeout := 30 * time.Minute

	act.Touch("s1", "local", true, true)
	act.Touch("", "local", true, true)
	current = current.Add(29*time.Minute + 59*time.Second)
	if got := act.Expired(timeout); len(got) != 0 {
		t.Fatalf("expected no expired hostings before timeout, got %v", got)
	}

	current = current.Add(time.Second)
	if got := act.Expired(timeout); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("expected [s1] expired at timeout, got %v", got)
	}

	act.Touch("s1", "local", true, true)
	if got := act.Expired(timeout); len(got) != 0 {
		t.Fatalf("expected Touch to reset expiry, got %v", got)
	}

	act.Touch("persistent", "local", false, false)
	current = current.Add(2 * time.Hour)
	if got := act.Expired(timeout); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("expected persistent hosting not to expire, got %v", got)
	}

	act.SetAutoStop("persistent", true, true)
	if got := act.Expired(timeout); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("expected SetAutoStop(true) to reset idle timer, got %v", got)
	}
	current = current.Add(timeout)
	if got := act.Expired(timeout); !slices.Contains(got, "persistent") {
		t.Fatalf("expected persistent to expire after timeout from SetAutoStop(true), got %v", got)
	}
}

func TestActivityBeginProtectsActiveDelivery(t *testing.T) {
	current := time.Date(2_026, 12, 13, 0, 0, 0, 0, time.UTC)
	act := &Activity{now: func() time.Time { return current }}
	timeout := 30 * time.Minute

	act.Touch("s1", "local", true, true)
	finish := act.Begin("s1")
	current = current.Add(45 * time.Minute)
	if got := act.Expired(timeout); len(got) != 0 {
		t.Fatalf("expected active delivery not to expire, got %v", got)
	}

	finish()
	finish() // idempotent
	if got := act.Expired(timeout); len(got) != 0 {
		t.Fatalf("expected completion time to reset idle timer, got %v", got)
	}

	current = current.Add(30 * time.Minute)
	if got := act.Expired(timeout); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("expected [s1] expired 30m after completion, got %v", got)
	}
}

func TestActivityForgetAndSetAutoStopUnknown(t *testing.T) {
	act := &Activity{}

	act.Touch("s1", "local", true, true)
	act.Forget("s1")
	if len(act.hostings) != 0 {
		t.Fatalf("expected all hostings forgotten, got %d", len(act.hostings))
	}

	// SetAutoStop and Begin on an unknown or already-forgotten hosting must not resurrect an entry.
	act.SetAutoStop("s1", false, false)
	act.SetAutoStop("missing", true, true)
	act.Begin("s1")()
	act.Begin("missing")()
	if len(act.hostings) != 0 {
		t.Fatalf("expected SetAutoStop and Begin not to insert missing hostings, got %d", len(act.hostings))
	}
}

func TestActivityAutoStopWaitsForDrainedRequestsAndRespectsToggle(t *testing.T) {
	act := &Activity{}
	act.Touch("s1", "account:1", true, true)

	finishIpa := act.Begin("s1")
	finishIcon := act.Begin("s1")
	act.MarkAutoStopPending("s1", "abc1234")
	if trace, _ := finishIpa(); trace != "" {
		t.Fatalf("auto-stop fired while icon was still in flight: %q", trace)
	}
	if trace, owner := finishIcon(); trace != "abc1234" || owner != "account:1" {
		t.Fatalf("expected (abc1234, account:1) after last in-flight request, got (%q, %q)", trace, owner)
	}

	// AutoStop=false ignores pending auto-stop and clears any pending trace.
	act.Touch("s2", "local", false, false)
	finishS2 := act.Begin("s2")
	act.MarkAutoStopPending("s2", "def5678")
	if trace, _ := finishS2(); trace != "" {
		t.Fatalf("expected no auto-stop when autoStop=false, got %q", trace)
	}

	act.Touch("s3", "local", true, true)
	finishS3 := act.Begin("s3")
	act.MarkAutoStopPending("s3", "ghi9012")
	act.SetAutoStop("s3", false, false)
	if trace, _ := finishS3(); trace != "" {
		t.Fatalf("expected SetAutoStop(false) to clear pending auto-stop, got %q", trace)
	}
}
