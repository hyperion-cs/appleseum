package api

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/wire"
)

func (a *Server) rawLogSnapshot() wire.RawLogStatus {
	status := wire.RawLogStatus{
		Enabled: rawlog.Enabled(),
		Cli:     a.cfg.RawLogCli,
	}
	if a.cfg.RawLogPath != "" {
		if info, err := rawlog.Stat(a.cfg.RawLogPath); err == nil && !info.IsDir() && info.Size() > 0 {
			status.Available = true
			status.Size = info.Size()
		}
		status.Backups = rawlog.Backups(a.cfg.RawLogPath)
	}
	return status
}

func (a *Server) rawLogStatus(_ *http.Request, _ visit) (wire.RawLogStatus, error) {
	if a.cfg.RawLogPath == "" {
		return wire.RawLogStatus{}, fault.NotFound
	}
	return a.rawLogSnapshot(), nil
}

func (a *Server) setRawLog(_ *http.Request, _ visit, input wire.RawLogRequest) (wire.RawLogStatus, error) {
	if a.cfg.RawLogPath == "" {
		return wire.RawLogStatus{}, fault.NotFound
	}
	if input.Enabled {
		started, err := rawlog.EnsureStarted(a.cfg.RawLogPath)
		if err != nil {
			return wire.RawLogStatus{}, err
		}
		if started {
			rawlog.Log("raw logging enabled from UI")
		}
	} else {
		if a.cfg.RawLogCli {
			return wire.RawLogStatus{}, fault.ActionUnavailable
		}
		if err := rawlog.Stop("raw logging disabled from UI"); err != nil {
			return wire.RawLogStatus{}, err
		}
	}
	return a.rawLogSnapshot(), nil
}

func (a *Server) clearRawLog(_ *http.Request, _ visit) (wire.RawLogStatus, error) {
	if a.cfg.RawLogPath == "" {
		return wire.RawLogStatus{}, fault.NotFound
	}
	if err := rawlog.Clear(a.cfg.RawLogPath); err != nil {
		return wire.RawLogStatus{}, err
	}
	return a.rawLogSnapshot(), nil
}

func (a *Server) downloadRawLog(w http.ResponseWriter, r *http.Request, _ visit) error {
	if a.cfg.RawLogPath == "" {
		return fault.NotFound
	}
	f, err := rawlog.OpenRead(a.cfg.RawLogPath)
	if errors.Is(err, os.ErrNotExist) {
		return fault.NotFound
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.IsDir() || info.Size() == 0 {
		return fault.NotFound
	}
	attachment(w, "application/octet-stream", "debug.log", info.ModTime())
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return nil
	}
	if _, err := io.Copy(w, io.LimitReader(f, info.Size())); err != nil && r.Context().Err() == nil {
		panic(http.ErrAbortHandler)
	}
	return nil
}
