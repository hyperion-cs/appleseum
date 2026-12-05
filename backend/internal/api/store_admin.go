package api

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/library"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/storeadmin"
	"appleseum/backend/internal/storeindex"
	"appleseum/backend/internal/wire"
)

const (
	storeUploadTimeout = 30 * time.Minute
	storeLibraryLimit  = 200
)

func (a *Server) storeAdminLibrary(r *http.Request, v visit) (wire.LibraryPage, error) {
	if a.storeAdmin == nil {
		return wire.LibraryPage{}, fault.NotFound
	}
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	items, err := a.db.ReadyPackages(r.Context(), v.actor.Scope(), search, storeLibraryLimit)
	if err != nil {
		return wire.LibraryPage{}, err
	}
	for i := range items {
		items[i].Icon = library.IconUrl(items[i].Icon)
	}
	return wire.LibraryPage{
		Total: int64(len(items)),
		Items: items,
	}, nil
}

func (a *Server) storeAdminList(r *http.Request, _ visit) (wire.StoreList, error) {
	if a.storeAdmin == nil {
		return wire.StoreList{}, fault.NotFound
	}
	return a.storeAdmin.ListStores(r.Context())
}

func (a *Server) storeAdminAddStore(r *http.Request, _ visit, input wire.StoreRepoRef) (wire.StoreOverview, error) {
	if a.storeAdmin == nil {
		return wire.StoreOverview{}, fault.NotFound
	}
	return a.storeAdmin.AddStore(r.Context(), input.Owner, input.Repo)
}

func (a *Server) storeAdminRemoveStore(r *http.Request, _ visit) (none, error) {
	if a.storeAdmin == nil {
		return none{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return none{}, err
	}
	return none{}, a.storeAdmin.RemoveStore(owner, repo)
}

func (a *Server) storeAdminOverview(r *http.Request, _ visit) (wire.StoreOverview, error) {
	if a.storeAdmin == nil {
		return wire.StoreOverview{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return wire.StoreOverview{}, err
	}
	return a.storeAdmin.Overview(r.Context(), owner, repo)
}

func (a *Server) storeAdminSetToken(r *http.Request, _ visit, input wire.StoreTokenRequest) (wire.StoreTokenCheckResult, error) {
	if a.storeAdmin == nil {
		return wire.StoreTokenCheckResult{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return wire.StoreTokenCheckResult{}, err
	}
	return a.storeAdmin.SetToken(r.Context(), owner, repo, input.Token)
}

func (a *Server) storeAdminDeleteToken(r *http.Request, _ visit) (none, error) {
	if a.storeAdmin == nil {
		return none{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return none{}, err
	}
	return none{}, a.storeAdmin.DeleteToken(r.Context(), owner, repo)
}

func (a *Server) storeAdminCheckToken(r *http.Request, _ visit) (wire.StoreTokenCheckResult, error) {
	if a.storeAdmin == nil {
		return wire.StoreTokenCheckResult{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return wire.StoreTokenCheckResult{}, err
	}
	return a.storeAdmin.CheckToken(r.Context(), owner, repo)
}

func (a *Server) storeAdminSync(r *http.Request, _ visit) (wire.StoreOverview, error) {
	if a.storeAdmin == nil {
		return wire.StoreOverview{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return wire.StoreOverview{}, err
	}
	return a.storeAdmin.Sync(r.Context(), owner, repo)
}

func (a *Server) storeAdminIcon(w http.ResponseWriter, r *http.Request, _ visit) error {
	if a.storeAdmin == nil {
		return fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return err
	}
	name := r.PathValue("name")
	if !storeindex.ValidIconName(name) {
		return fault.NotFound
	}
	raw, err := a.storeAdmin.IconBytes(owner, repo, name)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age="+yearSeconds+", immutable")
	_, _ = w.Write(raw)
	return nil
}

func (a *Server) storeAdminCheckLibrary(r *http.Request, v visit) (wire.StoreCheckResult, error) {
	if a.storeAdmin == nil {
		return wire.StoreCheckResult{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return wire.StoreCheckResult{}, err
	}
	defer a.library.LockFilesRead()()
	path, err := a.resolveLibraryIpaPath(r, v.actor.Scope(), r.PathValue("id"))
	if err != nil {
		return wire.StoreCheckResult{}, err
	}
	allowSame := queryBool(r, "allowSameVersion")
	return a.storeAdmin.CheckIpa(r.Context(), owner, repo, path, allowSame)
}

func (a *Server) storeAdminAddLibrary(w http.ResponseWriter, r *http.Request, v visit) error {
	if a.storeAdmin == nil {
		return fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return err
	}
	opts, err := decode[wire.StoreAddOptions](w, r)
	if err == nil {
		err = opts.Validate()
	}
	if err != nil {
		return err
	}
	defer a.library.LockFilesRead()()
	path, err := a.resolveLibraryIpaPath(r, v.actor.Scope(), r.PathValue("id"))
	if err != nil {
		return err
	}
	return a.runStoreAdd(w, r, owner, repo, path, opts)
}

func (a *Server) storeAdminCheckUpload(w http.ResponseWriter, r *http.Request, _ visit) error {
	if a.storeAdmin == nil {
		return fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return err
	}
	tmpPath, err := a.receiveStoreUpload(w, r)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)

	res, err := a.storeAdmin.CheckIpa(r.Context(), owner, repo, tmpPath, queryBool(r, "allowSameVersion"))
	if err != nil {
		return err
	}
	writeJson(w, http.StatusOK, res)
	return nil
}

func (a *Server) storeAdminAddUpload(w http.ResponseWriter, r *http.Request, _ visit) error {
	if a.storeAdmin == nil {
		return fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return err
	}
	opts := wire.StoreAddOptions{
		TagIds:           splitQueryCsv(r, "tagIds"),
		AllowSameVersion: queryBool(r, "allowSameVersion"),
	}
	if err := opts.Validate(); err != nil {
		return err
	}
	tmpPath, err := a.receiveStoreUpload(w, r)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)

	return a.runStoreAdd(w, r, owner, repo, tmpPath, opts)
}

func (a *Server) runStoreAdd(w http.ResponseWriter, r *http.Request, owner, repo, ipaPath string, opts wire.StoreAddOptions) error {
	return runStoreStream(w, r, wire.StoreAddPreparing, func(emit func(wire.StoreAddEvent)) (wire.StoreOverview, error) {
		return a.storeAdmin.AddIpaWithProgress(r.Context(), owner, repo, ipaPath, opts, emit)
	})
}

func (a *Server) storeAdminPushDraft(w http.ResponseWriter, r *http.Request, _ visit) error {
	if a.storeAdmin == nil {
		return fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return err
	}
	return runStoreStream(w, r, wire.StoreAddSyncing, func(emit func(wire.StoreAddEvent)) (wire.StoreOverview, error) {
		return a.storeAdmin.PushDraftWithProgress(r.Context(), owner, repo, emit)
	})
}

func runStoreStream(w http.ResponseWriter, r *http.Request, initialStage wire.StoreAddStage, fn func(emit func(wire.StoreAddEvent)) (wire.StoreOverview, error)) error {
	stream := &storeAddStream{
		w:         w,
		enabled:   r.Header.Get("Accept") == eventStream,
		lastStage: initialStage,
	}
	if stream.enabled {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	}
	ov, err := fn(stream.emit)
	switch {
	case r.Context().Err() != nil:
	case err != nil && stream.started:
		stream.send(wire.StoreAddEvent{Stage: stream.lastStage, Progress: stream.lastProgress, Error: fault.Of(err)})
	case err != nil:
		return err
	case stream.enabled:
		stream.send(wire.StoreAddEvent{Stage: wire.StoreAddDone, Progress: 100, Overview: &ov})
	default:
		writeJson(w, http.StatusOK, ov)
	}
	return nil
}

type storeAddStream struct {
	w            http.ResponseWriter
	enabled      bool
	started      bool
	failed       bool
	lastStage    wire.StoreAddStage
	lastProgress int
}

func (s *storeAddStream) emit(ev wire.StoreAddEvent) {
	if !s.enabled || s.failed {
		return
	}
	if ev.Stage == wire.StoreAddUploading {
		ev.Progress = min(99, max(0, ev.Progress))
	} else {
		ev.Progress = 0
	}
	s.lastStage = ev.Stage
	s.lastProgress = ev.Progress
	s.send(ev)
}

func (s *storeAddStream) send(event wire.StoreAddEvent) {
	if s.failed {
		return
	}
	if !s.started {
		s.started = true
		header := s.w.Header()
		header.Set("Content-Type", eventStream+"; charset=utf-8")
		header.Set("Cache-Control", "no-store")
		header.Set("X-Accel-Buffering", "no")
	}
	if json.NewEncoder(s.w).Encode(event) != nil || http.NewResponseController(s.w).Flush() != nil {
		s.failed = true
	}
}

func (a *Server) storeAdminRemoveVersion(r *http.Request, _ visit) (wire.StoreOverview, error) {
	if a.storeAdmin == nil {
		return wire.StoreOverview{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return wire.StoreOverview{}, err
	}
	bundleId := r.PathValue("bundleId")
	cdHash := r.PathValue("cdHash")
	if bundleId == "" || !wire.Text(bundleId, wire.MaxBundleIdLength) || !storeindex.ValidCdHash(cdHash) {
		return wire.StoreOverview{}, fault.InvalidRequest
	}
	return a.storeAdmin.RemoveVersion(r.Context(), owner, repo, bundleId, cdHash)
}

func (a *Server) storeAdminSaveTag(r *http.Request, _ visit, input wire.StoreTagSaveRequest) (wire.StoreOverview, error) {
	if a.storeAdmin == nil {
		return wire.StoreOverview{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return wire.StoreOverview{}, err
	}
	return a.storeAdmin.SaveTag(r.Context(), owner, repo, input)
}

func (a *Server) storeAdminDeleteTag(r *http.Request, _ visit) (wire.StoreOverview, error) {
	if a.storeAdmin == nil {
		return wire.StoreOverview{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return wire.StoreOverview{}, err
	}
	tagId := r.PathValue("id")
	if !storeindex.ValidTagId(tagId) {
		return wire.StoreOverview{}, fault.InvalidRequest
	}
	return a.storeAdmin.DeleteTag(r.Context(), owner, repo, tagId)
}

func (a *Server) storeAdminUpdateApp(r *http.Request, _ visit, input wire.StoreAppUpdateRequest) (wire.StoreOverview, error) {
	if a.storeAdmin == nil {
		return wire.StoreOverview{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return wire.StoreOverview{}, err
	}
	bundleId := r.PathValue("bundleId")
	if bundleId == "" || !wire.Text(bundleId, wire.MaxBundleIdLength) {
		return wire.StoreOverview{}, fault.InvalidRequest
	}
	return a.storeAdmin.UpdateApp(r.Context(), owner, repo, bundleId, input)
}

func (a *Server) storeAdminPublish(r *http.Request, _ visit) (wire.StorePublishResult, error) {
	if a.storeAdmin == nil {
		return wire.StorePublishResult{}, fault.NotFound
	}
	owner, repo, err := storeRepoPath(r)
	if err != nil {
		return wire.StorePublishResult{}, err
	}
	return a.storeAdmin.Publish(r.Context(), owner, repo)
}

func (a *Server) resolveLibraryIpaPath(r *http.Request, scope db.Scope, id string) (string, error) {
	if !wire.Uuid(id) {
		return "", fault.NotFound
	}
	row, err := a.db.PackageDetailRecord(r.Context(), scope, id)
	if err != nil {
		return "", err
	}
	if row.Status != wire.Done {
		return "", fault.ActionUnavailable
	}
	path := a.db.PackagePath(id)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", fault.MissingPackage
	}
	return path, nil
}

func storeRepoPath(r *http.Request) (string, string, error) {
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	if !wire.ValidRepoPart(owner) || !wire.ValidRepoPart(repo) {
		return "", "", fault.InvalidRequest
	}
	return owner, repo, nil
}

func queryBool(r *http.Request, name string) bool {
	val := r.URL.Query().Get(name)
	return val == "1" || strings.EqualFold(val, "true")
}

func splitQueryCsv(r *http.Request, name string) []string {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (a *Server) receiveStoreUpload(w http.ResponseWriter, r *http.Request) (string, error) {
	end := rawlog.Begin("store-admin receive upload")
	defer end()

	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Disposition"))
	name := filepath.Base(params["filename"])
	if err != nil || !strings.EqualFold(filepath.Ext(name), ".ipa") || !wire.Text(name, wire.MaxFilenameBytes) {
		rawlog.Log("store-admin receive upload error=%s", fault.InvalidIpa)
		return "", fault.InvalidIpa
	}
	if r.ContentLength > storeadmin.MaxAssetBytes {
		rawlog.Log("store-admin receive upload error=%s", fault.ImportTooLarge)
		return "", fault.ImportTooLarge
	}
	if r.ContentLength > 0 {
		unreserve, err := a.library.ReserveUpload(r.ContentLength)
		if err != nil {
			return "", err
		}
		defer unreserve()
	}

	controller := http.NewResponseController(w)
	_ = controller.SetWriteDeadline(time.Time{})
	_ = controller.SetReadDeadline(time.Now().Add(storeUploadTimeout))
	defer controller.SetReadDeadline(time.Time{})

	uploadsDir := filepath.Join(a.db.Directory(), "store-admin", ".uploads")
	if err := os.MkdirAll(uploadsDir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(uploadsDir, "upload-*.ipa")
	if err != nil {
		return "", err
	}
	tmpPath := f.Name()
	keep := false
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := io.Copy(f, http.MaxBytesReader(w, r.Body, storeadmin.MaxAssetBytes))
	rawlog.Log("store-admin receive upload bytes=%d content_length=%d error=%s", written, r.ContentLength, rawlog.Error(err))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return "", fault.ImportTooLarge
		}
		return "", fault.ImportFailed
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	closed = true
	keep = true
	return tmpPath, nil
}
