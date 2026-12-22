package rawlog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxBytes          = 8_388_608
	backups           = 2
	maxStartupEntries = 256
)

var current atomic.Pointer[recorder]
var lifecycle sync.Mutex
var logEpoch atomic.Uint64

// Epoch advances on every log start and active clear so periodic samplers can emit a fresh baseline.
func Epoch() uint64 { return logEpoch.Load() }

var (
	startupActive   atomic.Bool
	startupMu       sync.Mutex
	startupStarted  time.Time
	startupSequence atomic.Uint64
	startupLines    []string
	startupReplayed bool
)

// Path returns the raw debug log path inside dataDir.
func Path(dataDir string) string {
	return filepath.Join(dataDir, "logs", "debug.log")
}

type operation struct {
	name  string
	start time.Time
}

type recorder struct {
	ctx           context.Context
	cancel        context.CancelFunc
	started       time.Time
	sequence      atomic.Uint64
	pending       sync.Map
	connections   sync.Map
	accepted      atomic.Uint64
	closed        atomic.Uint64
	output        *rotatingFile
	warned        atomic.Bool
	probesStarted atomic.Bool
}

type rotatingFile struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	identity os.FileInfo
	closed   bool
	limit    int64
	redirect func(*os.File) error
	restore  func() error
}

// BeginStartup records startup diagnostics in memory until Ready freezes the buffer.
func BeginStartup() {
	startupMu.Lock()
	defer startupMu.Unlock()
	startupLines = nil
	startupReplayed = false
	startupStarted = time.Now()
	startupSequence.Store(0)
	startupActive.Store(true)
}

// FreezeStartup stops recording into the in-memory startup buffer while keeping its snapshot.
func FreezeStartup() {
	startupActive.Store(false)
}

// ResetStartup clears the in-memory startup buffer (for tests).
func ResetStartup() {
	startupActive.Store(false)
	startupMu.Lock()
	defer startupMu.Unlock()
	startupLines = nil
	startupReplayed = false
}

func recordStartup(format string, args ...any) {
	startupMu.Lock()
	defer startupMu.Unlock()
	if !startupActive.Load() || len(startupLines) >= maxStartupEntries {
		return
	}
	line := fmt.Sprintf("RAW %s +%.3fs %s\n", time.Now().Format(time.RFC3339Nano), time.Since(startupStarted).Seconds(), fmt.Sprintf(format, args...))
	startupLines = append(startupLines, line)
}

func startupReplayLines(force bool) []string {
	startupMu.Lock()
	defer startupMu.Unlock()
	if len(startupLines) == 0 || (startupReplayed && !force) {
		return nil
	}
	startupReplayed = true
	lines := make([]string, len(startupLines))
	copy(lines, startupLines)
	return lines
}

// Stat returns file info for path using shared-handle semantics on Windows.
func Stat(path string) (os.FileInfo, error) { return statLog(path) }

// OpenRead opens path for reading while the logger may keep writing or rotating it.
func OpenRead(path string) (*os.File, error) { return openLogRead(path) }

// Backups counts existing rotated archive files (<path>.1 .. <path>.N).
func Backups(path string) int {
	if path == "" {
		return 0
	}
	count := 0
	for i := 1; i <= backups; i++ {
		if info, err := statLog(fmt.Sprintf("%s.%d", path, i)); err == nil && !info.IsDir() {
			count++
		}
	}
	return count
}

// Clear removes path and its rotated archives, reopening a fresh active log if currently running.
func Clear(path string) error {
	lifecycle.Lock()
	defer lifecycle.Unlock()
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	var removeErr error
	for i := 1; i <= backups; i++ {
		if err := os.Remove(fmt.Sprintf("%s.%d", abs, i)); err != nil && !errors.Is(err, os.ErrNotExist) && removeErr == nil {
			removeErr = err
		}
	}
	if r := current.Load(); r != nil && r.output != nil && r.output.path == abs {
		r.output.mu.Lock()
		var closeErr error
		if r.output.file != nil {
			closeErr = r.output.file.Close()
			r.output.file, r.output.identity = nil, nil
		}
		if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) && removeErr == nil {
			removeErr = err
		}
		_, reopenErr := r.output.reopen()
		r.output.mu.Unlock()
		if joined := errors.Join(removeErr, closeErr, reopenErr); joined != nil {
			return joined
		}
		logEpoch.Add(1)
		r.log("raw log cleared")
		r.writeHeader(true)
		r.collectEnvironment()
		return nil
	}
	if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) && removeErr == nil {
		removeErr = err
	}
	return removeErr
}

// Start enables raw logging and captures stderr. The returned function stops both.
func Start(path string) (func() error, error) {
	lifecycle.Lock()
	defer lifecycle.Unlock()
	if current.Load() != nil {
		return nil, errors.New("raw logging is already active")
	}
	return startLocked(path)
}

// EnsureStarted enables raw logging if it is not already active.
// It returns true when this call started logging, or false if it was already running.
func EnsureStarted(path string) (bool, error) {
	lifecycle.Lock()
	defer lifecycle.Unlock()
	if current.Load() != nil {
		return false, nil
	}
	if _, err := startLocked(path); err != nil {
		return false, err
	}
	return true, nil
}

func startLocked(path string) (func() error, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, err
	}
	f, err := openLog(abs)
	if err != nil {
		return nil, err
	}
	info, statErr := f.Stat()
	empty := statErr == nil && info.Size() == 0
	redirect, restore, err := captureStderr(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &recorder{
		ctx:     ctx,
		cancel:  cancel,
		started: time.Now(),
		output:  &rotatingFile{path: abs, file: f, limit: maxBytes, redirect: redirect, restore: restore},
	}
	logEpoch.Add(1)
	current.Store(r)
	r.start(empty)
	return r.close, nil
}

// Stop writes an optional final line and closes the active log under one lifecycle lock.
func Stop(reason string) error {
	lifecycle.Lock()
	defer lifecycle.Unlock()
	r := current.Load()
	if r == nil {
		return nil
	}
	if reason != "" {
		r.log("%s", reason)
	}
	return r.closeLocked()
}

// Close finishes the active log after an ordinary application return. Keeping
// it open while a panic unwinds lets the runtime write the crash report there.
func Close() error {
	if r := current.Load(); r != nil {
		return r.close()
	}
	return nil
}

func (r *recorder) close() error {
	lifecycle.Lock()
	defer lifecycle.Unlock()
	return r.closeLocked()
}

func (r *recorder) closeLocked() error {
	if !current.CompareAndSwap(r, nil) {
		return nil
	}
	r.cancel()
	r.output.mu.Lock()
	defer r.output.mu.Unlock()
	r.output.closed = true
	err := r.output.restore()
	var closeErr error
	if r.output.file != nil {
		closeErr = r.output.file.Close()
		r.output.file = nil
	}
	return errors.Join(err, closeErr)
}

func (r *recorder) log(format string, args ...any) {
	line := fmt.Sprintf("RAW %s +%.3fs %s\n", time.Now().Format(time.RFC3339Nano), time.Since(r.started).Seconds(), fmt.Sprintf(format, args...))
	if _, err := r.output.Write([]byte(line)); err != nil && r.warned.CompareAndSwap(false, true) {
		fmt.Fprintf(os.Stdout, "Could not write raw debug log: %v\n", err)
	}
}

func (w *rotatingFile) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return len(p), nil
	}
	if w.identity == nil && w.file != nil {
		info, err := w.file.Stat()
		if err != nil {
			return 0, err
		}
		w.identity = info
	}
	// Check the pathname, not just the open descriptor: users may remove or
	// replace the log while the application keeps running.
	info, err := statLog(w.path)
	if err != nil || w.file == nil || !os.SameFile(w.identity, info) {
		info, err = w.reopen()
		if err != nil {
			return 0, err
		}
	}
	if info.Size()+int64(len(p)) > w.limit {
		if err = w.rotate(); err != nil {
			return 0, err
		}
	}
	return w.file.Write(p)
}

func (w *rotatingFile) reopen() (os.FileInfo, error) {
	// Windows may keep a deleted pathname pending until its last handle is
	// closed. Release our old file before recreating it, and allow a later
	// write to retry if opening the replacement fails.
	if w.file != nil {
		err := w.file.Close()
		w.file, w.identity = nil, nil
		if err != nil {
			return nil, err
		}
	}
	f, err := openLog(w.path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && w.redirect != nil {
		err = w.redirect(f)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	w.file, w.identity = f, info
	return info, nil
}

func (w *rotatingFile) rotate() error {
	for i := backups; i >= 1; i-- {
		destination := fmt.Sprintf("%s.%d", w.path, i)
		if err := os.Remove(destination); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		source := w.path
		if i > 1 {
			source = fmt.Sprintf("%s.%d", w.path, i-1)
		}
		if err := os.Rename(source, destination); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_, err := w.reopen()
	return err
}
