package hosting

import (
	"sync"
	"time"
)

const (
	PublicHostingIdleTimeout   = 30 * time.Minute
	PublicHostingSweepInterval = time.Minute
)

type hostingActivity struct {
	inFlight   int
	lastActive time.Time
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
	return entry != nil && entry.inFlight == 0 && now.Sub(entry.lastActive) >= timeout
}

// Touch records device or creation activity for hostingId.
func (a *Activity) Touch(hostingId string) {
	if hostingId == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entryLocked(hostingId).lastActive = a.clock()
}

// Begin marks an active delivery request for hostingId and returns an idempotent finish callback.
func (a *Activity) Begin(hostingId string) func() {
	if hostingId == "" {
		return func() {}
	}
	a.mu.Lock()
	entry := a.entryLocked(hostingId)
	entry.inFlight++
	entry.lastActive = a.clock()
	a.mu.Unlock()

	var once sync.Once
	return func() {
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
		})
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

// ForgetIdle removes tracked entries only if they are still idle at or past timeout.
func (a *Activity) ForgetIdle(ids []string, timeout time.Duration) {
	if timeout <= 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.clock()
	for _, id := range ids {
		if isIdle(a.hostings[id], now, timeout) {
			delete(a.hostings, id)
		}
	}
}
