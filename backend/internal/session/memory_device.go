package session

import (
	"bytes"
	"os"
	"sync"

	"github.com/hyperion-cs/appleseum/applekit"
)

type memoryDeviceStore struct {
	mu       sync.Mutex
	has      bool
	record   applekit.DeviceRecord
	baseline *applekit.DeviceRecord
	onSave   func(applekit.DeviceRecord) error
}

func newMemoryDeviceStore(rec applekit.DeviceRecord, hasBaseline bool) *memoryDeviceStore {
	return newMemoryDeviceStoreWithSave(rec, hasBaseline, nil)
}

func newMemoryDeviceStoreWithSave(rec applekit.DeviceRecord, hasBaseline bool, onSave func(applekit.DeviceRecord) error) *memoryDeviceStore {
	copyRec := cloneDeviceRecord(rec)
	s := &memoryDeviceStore{has: true, record: copyRec, onSave: onSave}
	if hasBaseline {
		base := cloneDeviceRecord(rec)
		s.baseline = &base
	}
	return s
}

func cloneDeviceRecord(d applekit.DeviceRecord) applekit.DeviceRecord {
	d.Idms = bytes.Clone(d.Idms)
	d.Amd = bytes.Clone(d.Amd)
	return d
}

func (m *memoryDeviceStore) Load() (applekit.DeviceRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.has {
		return applekit.DeviceRecord{}, os.ErrNotExist
	}
	return cloneDeviceRecord(m.record), nil
}

func (m *memoryDeviceStore) Save(d applekit.DeviceRecord) error {
	m.mu.Lock()
	onSave := m.onSave
	m.mu.Unlock()
	if onSave != nil {
		if err := onSave(cloneDeviceRecord(d)); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.record.Idms)
	clear(m.record.Amd)
	m.record = cloneDeviceRecord(d)
	m.has = true
	return nil
}

func (m *memoryDeviceStore) idmsMatches(d applekit.DeviceRecord) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.has && bytes.Equal(m.record.Idms, d.Idms) && m.record.IdmsGeneration == d.IdmsGeneration && m.record.Routing == d.Routing
}

func (m *memoryDeviceStore) Clear() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onSave = nil
	clear(m.record.Idms)
	clear(m.record.Amd)
	if m.baseline != nil {
		clear(m.baseline.Idms)
		clear(m.baseline.Amd)
		m.baseline = nil
	}
	m.record = applekit.DeviceRecord{}
	m.has = false
}

// mergeInto merges fields unchanged relative to baseline onto current,
// preserving concurrent IdMS/AMD/Settings updates from another browser.
func (m *memoryDeviceStore) mergeInto(current applekit.DeviceRecord) (applekit.DeviceRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.has {
		return current, false
	}
	next := cloneDeviceRecord(m.record)
	if m.baseline != nil && next.Uuid == current.Uuid {
		if bytes.Equal(next.Idms, m.baseline.Idms) {
			next.Idms, next.IdmsGeneration, next.Routing = bytes.Clone(current.Idms), current.IdmsGeneration, current.Routing
		}
		if bytes.Equal(next.Amd, m.baseline.Amd) {
			next.Amd = bytes.Clone(current.Amd)
		}
		if next.Settings == m.baseline.Settings {
			next.Settings = current.Settings
		}
		if next.Storefront == m.baseline.Storefront {
			next.Storefront = current.Storefront
		}
		if next.SyncedName == m.baseline.SyncedName {
			next.SyncedName = current.SyncedName
		}
	}
	changed := next.Uuid != current.Uuid ||
		next.LocalUser != current.LocalUser ||
		next.IdmsGeneration != current.IdmsGeneration ||
		next.Routing != current.Routing ||
		next.Storefront != current.Storefront ||
		next.SyncedName != current.SyncedName ||
		next.Settings != current.Settings ||
		!bytes.Equal(next.Idms, current.Idms) ||
		!bytes.Equal(next.Amd, current.Amd)
	return next, changed
}
