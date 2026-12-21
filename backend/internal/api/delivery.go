package api

import (
	"cmp"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	applehosting "github.com/hyperion-cs/appleseum/applekit/hosting"
	"github.com/hyperion-cs/appleseum/applekit/ipa"

	"appleseum/backend/internal/artwork"
	"appleseum/backend/internal/db"
	"appleseum/backend/internal/fault"
	"appleseum/backend/internal/hosting"
	"appleseum/backend/internal/rawlog"
	"appleseum/backend/internal/wire"
)

// hostingRequest describes a request by the addresses an installation link depends on.
func hostingRequest(r *http.Request) applehosting.Request {
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	request := applehosting.Request{Host: r.Host, ClientIp: net.ParseIP(peer)}
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok && local != nil {
		request.LocalIp = local.IP
	}
	return request
}

func splitHostOptionalPort(host string) (name, port string, ok bool) {
	if n, p, err := net.SplitHostPort(host); err == nil {
		if _, err := strconv.ParseUint(p, 10, 16); err != nil {
			return "", "", false
		}
		return n, p, true
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		n := host[1 : len(host)-1]
		if net.ParseIP(n) == nil {
			return "", "", false
		}
		return n, "", true
	}
	return host, "", true
}

// allowed reports whether a Host header names this server. Outside public mode
// that is localhost, a configured host or a private address.
func (a *Server) allowed(host string, manifestAlias bool) bool {
	return a.allowedHost(host, manifestAlias, nil)
}

func (a *Server) allowedHost(host string, manifestAlias bool, sameDevice func() bool) bool {
	name, _, ok := splitHostOptionalPort(host)
	if !ok {
		return false
	}
	host, err := applehosting.NormalizeHost(name)
	if err != nil {
		return false
	}
	if a.cfg.Public {
		return true
	}
	// iSH DNS aliases exist only for HTTPS manifests, never for the interface, the API or IPAs.
	if !manifestAlias && a.cfg.Install.ManifestOnlyHost(host) {
		return false
	}
	if _, ok := applehosting.ValidateWebrtcHost(host); manifestAlias && a.cfg.Install.WebrtcEnabled() && ok {
		return sameDevice != nil && sameDevice()
	}
	if host == "localhost" {
		return true
	}
	for _, known := range a.cfg.Install.LocalHosts {
		if host == known {
			return true
		}
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// delivery serves what a device needs to install a hosting session: the manifest and
// the IPAs it lists. Nothing here needs a session; a hosting id is the secret.
func (a *Server) delivery() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifests/{manifest}", a.manifest)
	mux.HandleFunc("GET /packages/{hosting}/{file}", a.hostedFile)
	return a.debug.Trace("Hosting", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manifestAlias := r.TLS != nil && strings.HasPrefix(r.URL.Path, "/manifests/") && strings.HasSuffix(r.URL.Path, ".plist")
		switch {
		case !a.allowedHost(r.Host, manifestAlias, func() bool { return a.cfg.Install.SameDevice(hostingRequest(r)) }):
			http.NotFound(w, r)
		case r.Method != http.MethodGet && r.Method != http.MethodHead:
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
		case !a.limiter.Allow(Files, addressIdentity(r)):
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "no-store")
			mux.ServeHTTP(w, r)
		}
	}))
}

// deliveryFailure answers without a body: the client is iOS, not the interface.
func deliveryFailure(w http.ResponseWriter, r *http.Request, err error) {
	if fault.Is(err, fault.NotFound) {
		http.NotFound(w, r)
	} else {
		w.WriteHeader(http.StatusInternalServerError)
	}
}

func (a *Server) manifestTitle(ctx context.Context, file db.HostedFile, lang string) string {
	var productName string
	if meta, ok := a.resolveStoreBundle(ctx, file.Source, file.SourceStore, file.Bundle); ok && meta.ProductId != "" && meta.ProductName != "" {
		productName = meta.ProductName
	} else if file.Source == wire.PackageSourceStore {
		productName = file.DisplayName
	}
	productName = strings.TrimSpace(productName)
	bundleName := strings.TrimSpace(file.Name)
	if productName != "" && bundleName != "" && !strings.EqualFold(productName, bundleName) {
		if lang == "ru" {
			return productName + " (отображается как: " + bundleName + ")"
		}
		return productName + " (displayed as: " + bundleName + ")"
	}
	if file.Source != wire.PackageSourceStore {
		return cmp.Or(productName, strings.TrimSpace(file.DisplayName), bundleName)
	}
	return cmp.Or(productName, bundleName)
}

func (a *Server) resolveHostedIconPath(ctx context.Context, file db.HostedFile) string {
	if meta, ok := a.resolveStoreBundle(ctx, file.Source, file.SourceStore, file.Bundle); ok {
		if meta.ProductId != "" && meta.ProductIconName != "" {
			if path, err := a.store.IconFile(ctx, meta.StoreId, meta.ProductIconName); err == nil {
				return path
			}
		}
		if meta.BundleIconName != "" {
			if path, err := a.store.IconFile(ctx, meta.StoreId, meta.BundleIconName); err == nil {
				return path
			}
		}
	}
	if artwork.ValidName(file.Icon) {
		path := a.db.IconPath(file.Icon)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path
		}
	}
	return ""
}

func (a *Server) manifest(w http.ResponseWriter, r *http.Request) {
	id, isManifest := strings.CutSuffix(r.PathValue("manifest"), ".plist")
	if !isManifest || !wire.Uuid(id) {
		http.NotFound(w, r)
		return
	}
	trace, valid := requestTrace(w, r)
	if !valid {
		return
	}
	a.ensureStoreProjections(r.Context())
	unlock := a.library.LockFilesRead()
	apps, files, packages, err := hosting.ManifestApps(r.Context(), a.db, id)
	unlock()
	if err == nil {
		defer a.trackHostingDelivery(id)()
	}
	// Only a traced GET belongs to an installation attempt; HEAD probes do not.
	finish, delivered := func(bool) bool { return false }, false
	if err == nil && trace != "" && r.Method == http.MethodGet {
		finish = a.progress.Manifest(id, trace, packages, r.Header.Get("User-Agent"))
	}
	defer func() {
		if finish(delivered) {
			a.markHostingAutoStopPending(id, trace)
		}
	}()
	if err == nil {
		lang := manifestRequestLang(r)
		for i, file := range files {
			apps[i].Metadata.Name = a.manifestTitle(r.Context(), file, lang)
			apps[i].Path = a.prefixed(tracedPath(apps[i].Path, trace))
			if a.resolveHostedIconPath(r.Context(), file) != "" {
				apps[i].IconPath = a.prefixed(hosting.IconPath(id, file.Id))
			}
		}
	}
	var body []byte
	if err == nil {
		body, err = a.cfg.Install.Manifest(hostingRequest(r), apps)
	}
	if err != nil {
		rawlog.Log("delivery manifest apps=%d error=%s", len(apps), rawlog.Error(err))
		deliveryFailure(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodGet {
		n, err := w.Write(body)
		delivered = err == nil && n == len(body) && r.Context().Err() == nil
		rawlog.Log("delivery manifest apps=%d traced=%t delivered=%t", len(apps), trace != "", delivered)
	}
}

func (a *Server) hostedFile(w http.ResponseWriter, r *http.Request) {
	hostingId := r.PathValue("hosting")
	rawFile := r.PathValue("file")
	if file, isPng := strings.CutSuffix(rawFile, ".png"); isPng {
		a.hostedIcon(w, r, hostingId, file)
		return
	}
	file, isIpa := strings.CutSuffix(rawFile, ".ipa")
	if !isIpa || !wire.Uuid(hostingId) || !wire.Uuid(file) {
		http.NotFound(w, r)
		return
	}
	trace, valid := requestTrace(w, r)
	if !valid {
		return
	}
	finishDelivery := func() {}
	defer func() { finishDelivery() }()
	defer a.library.LockFilesRead()()
	path, sinfs, err := hosting.File(r.Context(), a.db, hostingId, file)
	if err != nil {
		rawlog.Log("delivery file lookup error=%s", rawlog.Error(err))
		deliveryFailure(w, r, err)
		return
	}
	finishDelivery = a.trackHostingDelivery(hostingId)
	content, modTime, size, err := openServedIpa(path, sinfs)
	if err != nil {
		rawlog.Log("delivery file open overlay=%t error=%s", len(sinfs) > 0, rawlog.Error(err))
		if os.IsNotExist(err) {
			http.NotFound(w, r)
		} else {
			deliveryFailure(w, r, err)
		}
		return
	}
	defer content.Close()
	if r.Method == http.MethodGet {
		rawlog.Log("delivery file serve overlay=%t sinfs=%d size=%d", len(sinfs) > 0, len(sinfs), size)
	}
	// A traced GET counts even when the file fails halfway: the device asked for it.
	if trace != "" && r.Method == http.MethodGet {
		observed := &deliveryProgress{ResponseWriter: w, transfer: a.progress.File(hostingId, trace, file, size, r.Header.Get("User-Agent"))}
		defer func() {
			if observed.finish(r) {
				a.markHostingAutoStopPending(hostingId, trace)
			}
		}()
		w = observed
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, file+".ipa", modTime, content)
}

func (a *Server) hostedIcon(w http.ResponseWriter, r *http.Request, hostingId, file string) {
	if !wire.Uuid(hostingId) || !wire.Uuid(file) {
		http.NotFound(w, r)
		return
	}
	a.ensureStoreProjections(r.Context())
	finishDelivery := func() {}
	defer func() { finishDelivery() }()
	defer a.library.LockFilesRead()()
	hosted, err := a.db.HostedPackage(r.Context(), hostingId, file)
	if err != nil {
		rawlog.Log("delivery icon lookup error=%s", rawlog.Error(err))
		deliveryFailure(w, r, err)
		return
	}
	finishDelivery = a.trackHostingDelivery(hostingId)
	iconPath := a.resolveHostedIconPath(r.Context(), hosted)
	if iconPath == "" {
		http.NotFound(w, r)
		return
	}
	content, err := os.Open(iconPath)
	if err != nil {
		if os.IsNotExist(err) {
			http.NotFound(w, r)
		} else {
			deliveryFailure(w, r, err)
		}
		return
	}
	defer content.Close()
	info, err := content.Stat()
	if err != nil {
		deliveryFailure(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	http.ServeContent(w, r, file+".png", info.ModTime(), content)
}

func openServedIpa(path string, sinfs map[string][]byte) (io.ReadSeekCloser, time.Time, int64, error) {
	if len(sinfs) > 0 {
		overlay, err := ipa.OpenSinfOverlay(path, sinfs)
		if err != nil {
			return nil, time.Time{}, 0, err
		}
		return overlay, overlay.ModTime(), overlay.Size(), nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, 0, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, time.Time{}, 0, err
	}
	return file, info.ModTime(), info.Size(), nil
}
