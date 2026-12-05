package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"

	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/library"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/sharing"
	"appleseum/backend/internal/wire"
)

// describe completes a share for the interface: its installation link and icon address.
func (a *Server) describe(r *http.Request, share *wire.Share) {
	share.Url = a.cfg.Install.InstallUrl(hostingRequest(r), sharing.ManifestPath(share.Id))
	share.Icon = library.IconUrl(share.Icon)
}

func (a *Server) preflightShare(r *http.Request, v visit, input wire.Selection) (wire.SharePreflight, error) {
	if err := input.For(wire.LibraryTable); err != nil {
		return wire.SharePreflight{}, err
	}
	var keys []wire.DrmKeySummary
	if !v.actor.Service {
		list, err := v.space.ListDrmKeys(r.Context())
		if err != nil {
			return wire.SharePreflight{}, err
		}
		keys = list.Items
	}
	userHex := v.space.CurrentAccountUserHex(r.Context())
	auth, err := v.space.DrmDetailsAuth(r.Context())
	if err != nil {
		return wire.SharePreflight{}, err
	}
	res, err := a.library.Preflight(r.Context(), v.actor.Scope(), input, auth, keys, userHex)
	if err != nil {
		rawlog.Log("share preflight error=%s", rawlog.Error(err))
		return wire.SharePreflight{}, err
	}
	var openCount, portableCount, boundCount, missingCount, sigWarnCount int
	for _, item := range res.Items {
		switch item.FairPlay {
		case wire.PreflightOpen:
			openCount++
		case wire.PreflightPortable:
			portableCount++
		case wire.PreflightBound:
			boundCount++
		case wire.PreflightMissingLicense:
			missingCount++
		}
		if item.Signature != wire.PreflightSignatureOk {
			sigWarnCount++
		}
	}
	rawlog.Log("share preflight items=%d open=%d portable=%d bound=%d missing_license=%d sig_warn=%d keys=%d",
		len(res.Items), openCount, portableCount, boundCount, missingCount, sigWarnCount, len(res.Keys))
	return res, nil
}

func (a *Server) startShare(r *http.Request, v visit, input wire.ShareRequest) (wire.Share, error) {
	if err := a.verifyManifestHost(r, v); err != nil {
		return wire.Share{}, err
	}
	defer a.library.LockFilesRead()()
	share, err := sharing.Start(r.Context(), a.db, v.actor.Scope(), v.actor.ShareOwner(), v.space.Id, input.Selection(), a.resolveDrmTarget(r, v, input.TargetDsid))
	rawlog.Log("share start count=%d target_selected=%t has_target_account=%t error=%s",
		share.Count, input.TargetDsid != "", share.TargetAccount != "", rawlog.Error(err))
	if err == nil {
		a.describe(r, &share)
	}
	return share, err
}

// verifyManifestHost checks, when the share is created on the device that
// will install it, that the device can resolve the manifest's host name.
func (a *Server) verifyManifestHost(r *http.Request, v visit) error {
	request := hostingRequest(r)
	if !a.cfg.Install.RequiresManifestHostCheck(request) {
		return nil
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(v.space.Context(), cancel)()
	started := time.Now()
	err := a.cfg.Install.VerifyManifestHost(ctx, request, a.cfg.Lookup)
	event := wire.DebugEvent{Source: "Hosting", Method: "DNS", Target: "manifest_dns", Status: http.StatusOK, DurationMs: time.Since(started).Milliseconds(), Detail: "verified"}
	if err != nil {
		event.Status, event.Detail = http.StatusBadGateway, err.Error()
	}
	rawlog.Log("manifest DNS check duration_ms=%d status=%d detail=%s", event.DurationMs, event.Status, event.Detail)
	a.debug.Event(event)
	if err != nil {
		return fault.DeliveryVerificationFailed
	}
	return nil
}

func (a *Server) sharesPage(r *http.Request, v visit) (wire.SharePage, error) {
	query, err := listQuery(r.URL.Query(), wire.SharesTable)
	if err != nil {
		return wire.SharePage{}, err
	}
	page, err := a.db.Shares(r.Context(), v.actor.ShareScope(), query)
	for i := range page.Items {
		a.describe(r, &page.Items[i])
	}
	return page, err
}

func (a *Server) share(r *http.Request, v visit) (wire.Share, error) {
	id := r.PathValue("id")
	if !wire.Uuid(id) {
		return wire.Share{}, fault.NotFound
	}
	share, err := a.db.Share(r.Context(), v.actor.ShareScope(), id)
	if err == nil {
		a.describe(r, &share)
	}
	return share, err
}

func (a *Server) shareQr(w http.ResponseWriter, r *http.Request, v visit) error {
	id := r.PathValue("id")
	if !wire.Uuid(id) {
		return fault.NotFound
	}
	trace := r.URL.Query().Get("trace_id")
	if trace != "" && !sharing.ValidTrace(trace) {
		return fault.InvalidRequest
	}
	if _, err := a.db.Share(r.Context(), v.actor.ShareScope(), id); err != nil {
		return err
	}
	installUrl, ok := a.cfg.Install.RemoteInstallUrl(hostingRequest(r), tracedPath(sharing.ManifestPath(id), trace))
	if !ok {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	svg, err := renderQrSvg(installUrl)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(svg)
	return nil
}

func renderQrSvg(content string) ([]byte, error) {
	const quiet = 2
	qr, err := qrcode.New(content, qrcode.Low)
	if err != nil {
		return nil, err
	}
	qr.DisableBorder = true
	bitmap := qr.Bitmap()
	size := len(bitmap)
	total := size + quiet*2
	var path strings.Builder
	for row := range size {
		col := 0
		for col < size {
			if !bitmap[row][col] {
				col++
				continue
			}
			start := col
			for col < size && bitmap[row][col] {
				col++
			}
			fmt.Fprintf(&path, "M%d %dh%dv1h-%dz", start+quiet, row+quiet, col-start, col-start)
		}
	}
	return []byte(fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="%s"/></svg>`,
		total, total, total, total, path.String(),
	)), nil
}

// selectShares resolves "select all" of the share list.
func (a *Server) selectShares(r *http.Request, v visit, input wire.Selection) (wire.SelectionResult, error) {
	if err := input.For(wire.SharesTable); err != nil || input.Filter == nil {
		return wire.SelectionResult{}, cmp.Or(err, error(fault.InvalidRequest))
	}
	ids, err := a.db.SelectShares(r.Context(), v.actor.ShareScope(), input.Filter.Query)
	return wire.SelectionResult{Ids: ids}, err
}

func (a *Server) stopShares(r *http.Request, v visit, input wire.Selection) (none, error) {
	if err := input.For(wire.SharesTable); err != nil {
		return none{}, err
	}
	return none{}, a.db.StopShares(r.Context(), v.actor.ShareScope(), input)
}

func (a *Server) installationProgress(r *http.Request, v visit) (wire.InstallationProgress, error) {
	id, trace := r.PathValue("id"), r.PathValue("trace")
	if !wire.Uuid(id) || !sharing.ValidTrace(trace) {
		return wire.InstallationProgress{}, fault.NotFound
	}
	if _, err := a.db.Share(r.Context(), v.actor.ShareScope(), id); err != nil {
		return wire.InstallationProgress{}, err
	}
	return a.progress.Snapshot(id, trace), nil
}
