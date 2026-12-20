package hosting

import (
	"sync"
	"time"
)

const (
	HostingIdleTimeout   = 30 * time.Minute
	HostingSweepInterval = time.Minute
)

type hostingActivity struct {
	inFlight      int
	autoStop      bool
	idleExpire    bool
	owner         string
	autoStopTrace string
	lastActive    time.Time
}

// Activity tracks in-flight delivery requests and last device activity per hosting session.
type Activity struct {
	mu       sync.Mutex
	now      func() time.Time
	hostings map[string]*hostingActivity
}

func (a *Activity) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *Activity) entryLocked(hostingId string) *hostingActivity {
	if a.hostings == nil {
		a.hostings = make(map[string]*hostingActivity)
	}
	entry := a.hostings[hostingId]
	if entry == nil {
		entry = &hostingActivity{}
		a.hostings[hostingId] = entry
	}
	return entry
}

func isIdle(entry *hostingActivity, now time.Time, timeout time.Duration) bool {
	return entry != nil && entry.idleExpire && entry.inFlight == 0 && now.Sub(entry.lastActive) >= timeout
}

// Touch records device or creation activity for hostingId and sets its owner and auto-stop/idle policies.
func (a *Activity) Touch(hostingId, owner string, autoStop, idleExpire bool) {
	if hostingId == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := a.entryLocked(hostingId)
	entry.lastActive = a.clock()
	entry.owner = owner
	entry.autoStop = autoStop
	entry.idleExpire = idleExpire
	if !autoStop {
		entry.autoStopTrace = ""
	}
}

// SetAutoStop updates auto-stop and idle expiry for hostingId, resetting the idle timer when enabled.
func (a *Activity) SetAutoStop(hostingId string, autoStop, idleExpire bool) {
	if hostingId == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := a.hostings[hostingId]
	if entry == nil {
		return
	}
	entry.autoStop = autoStop
	entry.idleExpire = idleExpire
	if !autoStop {
		entry.autoStopTrace = ""
	}
	if idleExpire {
		entry.lastActive = a.clock()
	}
}

// MarkAutoStopPending marks hostingId to auto-stop once all in-flight deliveries finish,
// ignoring sessions that do not have auto-stop enabled.
func (a *Activity) MarkAutoStopPending(hostingId, trace string) {
	if hostingId == "" || trace == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := a.hostings[hostingId]
	if entry == nil || !entry.autoStop {
		return
	}
	entry.autoStopTrace = trace
}

// Begin marks an active delivery request for hostingId and returns an idempotent finish callback.
// Once inFlight reaches zero for a pending auto-stop session, finish returns its trace id and owner.
func (a *Activity) Begin(hostingId string) func() (autoStopTrace, owner string) {
	if hostingId == "" {
		return func() (string, string) { return "", "" }
	}
	a.mu.Lock()
	entry := a.hostings[hostingId]
	if entry == nil {
		a.mu.Unlock()
		return func() (string, string) { return "", "" }
	}
	entry.inFlight++
	entry.lastActive = a.clock()
	a.mu.Unlock()

	var once sync.Once
	return func() (string, string) {
		var drainedTrace, owner string
		once.Do(func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			current := a.hostings[hostingId]
			if current == nil {
				return
			}
			if current.inFlight > 0 {
				current.inFlight--
			}
			current.lastActive = a.clock()
			if current.inFlight == 0 && current.autoStop && current.autoStopTrace != "" {
				drainedTrace = current.autoStopTrace
				owner = current.owner
				current.autoStopTrace = ""
			}
		})
		return drainedTrace, owner
	}
}

// Expired returns hosting IDs with no in-flight deliveries that have been idle for at least timeout.
func (a *Activity) Expired(timeout time.Duration) []string {
	if timeout <= 0 {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.clock()
	var expired []string
	for id, entry := range a.hostings {
		if isIdle(entry, now, timeout) {
			expired = append(expired, id)
		}
	}
	return expired
}

// Forget removes tracked entries for the given hosting IDs.
func (a *Activity) Forget(ids ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, id := range ids {
		delete(a.hostings, id)
	}
}
