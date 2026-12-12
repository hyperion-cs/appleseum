package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/hyperion-cs/appleseum/applekit"
	"github.com/hyperion-cs/appleseum/applekit/hosting"

	"appleseum/backend/internal/app"
	"appleseum/backend/internal/netcompat"
	"appleseum/backend/internal/product"
	"appleseum/backend/internal/rawlog"
	"appleseum/frontend"
)

func main() {
	err := run()
	if err != nil {
		rawlog.Log("server exited error=%s", rawlog.Error(err))
	}
	if closeErr := rawlog.Close(); closeErr != nil {
		fmt.Fprintf(os.Stdout, "Could not close raw debug log: %v\n", closeErr)
	}
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run() error {
	// The shutdown watchdog is armed last and released last: it bounds every cleanup below.
	var finishShutdown func()
	defer func() {
		if finishShutdown != nil {
			finishShutdown()
		}
	}()
	log.SetFlags(log.Ltime)
	o, err := parseOptions(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if o.version {
		fmt.Printf("%s %s\n", product.DisplayName, product.ReleaseVersion())
		return nil
	}
	ish := applekit.RunningInIsh()
	if ish && o.public {
		return errors.New("--public is not supported in iSH")
	}
	if err := prepareIshRuntime(ish); err != nil {
		return err
	}
	if o.launcher != "" {
		return runLauncher(o.launcher, ish)
	}
	failureMessage := startupFailureMessage(ish)
	startupCtx, finishStartup := startupDeadline(startupTimeout, func() {
		fmt.Fprintln(os.Stdout, failureMessage)
		os.Exit(1)
	})
	defer finishStartup()
	dir, err := dataDirectory(o.data)
	if err != nil {
		return err
	}
	announced := false
	defer func() {
		if !announced {
			fmt.Printf("Data directory: %s\n", dir)
		}
	}()
	if o.debug == debugRaw {
		path, err := rawDebugLogPath(dir)
		if err != nil {
			return fmt.Errorf("open raw debug log: %w", err)
		}
		if _, err := rawlog.Start(path); err != nil {
			return fmt.Errorf("open raw debug log: %w", err)
		}
		rawlog.Log("data directory=%q", logDataDirectory(dir))
		fmt.Printf("Raw debug log: %s\n", path)
	}
	if ish {
		log.Print("iSH detected")
	}
	addresses := inventory(startupCtx, o, ish)
	mdnsResponder := startMdns(startupCtx, o, ish, &addresses)
	if mdnsResponder != nil {
		defer mdnsResponder.Close()
	}
	remoteHost := ""
	if !o.public && !ish {
		httpIp, httpSpec, _, ok := parseBindAddr(o.http)
		if !(ok && httpSpec && httpIp.IsLoopback()) {
			remoteIps := addresses.console
			if ok && httpSpec && !httpIp.IsUnspecified() {
				remoteIps = []net.IP{httpIp.AsSlice()}
			}
			remoteHost = selectRemoteHost(o, addresses, remoteIps)
		}
	}
	initialize := rawlog.Begin("startup server.New")
	service, err := app.New(app.Config{
		Admin:         o.settings,
		StoreAdmin:    o.storeAdmin,
		Debug:         o.debug == debugWeb,
		Ish:           ish,
		Public:        o.public,
		SharedLibrary: o.sharedLibrary,
		DataDir:       dir,
		Web:           frontend.Assets(),
		Hosts:         addresses.hosts,
		Resolver:      o.resolver,
		BonjourName:   addresses.bonjour,
		RemoteHost:    remoteHost,
		HttpPort:      port(o.http),
		ManifestPort:  port(o.https),
	})
	if err != nil {
		return fmt.Errorf("open data directory %q: %w", dir, err)
	}
	initialize()
	defer func() { end := rawlog.Begin("shutdown app.Close"); defer end(); service.Close() }()

	listeners, err := listen(o, service, addresses.hosts)
	defer func() {
		for _, l := range listeners {
			l.raw.Close()
		}
	}()
	if err != nil {
		return err
	}
	if ish {
		location := rawlog.Begin("background open location device")
		releaseLocation := startIshBackground("/dev/location")
		location()
		defer releaseLocation()
	}
	result := make(chan error, len(listeners))
	for _, l := range listeners {
		go func() { result <- l.server.Serve(l.serving) }()
	}
	probeReady := rawlog.Begin("startup readiness probe")
	if err := waitForStartup(startupCtx, o.http, listeners[0].raw.Addr(), result); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New(failureMessage)
		}
		return err
	}
	probeReady()
	if !o.public && !slices.ContainsFunc(addresses.console, net.IPv6loopback.Equal) &&
		canReachIpv6Loopback(startupCtx, listeners[0].raw.Addr(), false) &&
		canReachIpv6Loopback(startupCtx, listeners[1].raw.Addr(), true) {
		addresses.console = append(slices.Clone(addresses.console), net.IPv6loopback)
	}
	// Cancel the startup timer before printing the ready message. It must
	// never apply to a running server, including while iSH is backgrounded.
	finishStartup()
	rawlog.Ready(o.http, listeners[0].raw.Addr())
	announce(o, ish, dir, service, addresses, listeners)
	announced = true

	ctx, beginShutdown, finish := shutdownSignals(shutdownTimeout, os.Exit)
	finishShutdown = finish
	idleExpired := watchIdle(ctx, o.idleTimeout, idlePollInterval(o.idleTimeout), service.IdleSince, time.Now)
	select {
	case <-ctx.Done():
	case <-idleExpired:
		log.Printf("No activity for %s; stopping server.", o.idleTimeout)
	case err = <-result:
		beginShutdown()
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	beginShutdown()
	stop(service, listeners, mdnsResponder)
	return nil
}

// listener is one bound socket and the server that will answer on it.
type listener struct {
	server *http.Server
	// raw is the bound socket; serving adds TLS and diagnostics on top of it.
	raw, serving net.Listener
}

// listen binds the HTTP listener and, outside public mode, the manifest HTTPS
// listener. It returns what it bound even on failure, so the caller closes it.
func listen(o options, service *app.App, hosts []string) ([]listener, error) {
	type endpoint struct {
		address string
		handler http.Handler
		secure  bool
	}
	endpoints := []endpoint{{o.http, service.Handler(), false}}
	var certificates *tls.Config
	if o.https != "" {
		end := rawlog.Begin("startup TLS certificates")
		var err error
		certificates, err = hosting.Tls(hosts)
		end()
		if err != nil {
			return nil, err
		}
		endpoints = append(endpoints, endpoint{o.https, service.Distribution(), true})
	}
	var listeners []listener
	for _, endpoint := range endpoints {
		bind := rawlog.Begin("startup listen " + endpoint.address)
		raw, err := netcompat.Listen("tcp", endpoint.address)
		bind()
		if err != nil {
			return listeners, fmt.Errorf("listen %s: %w", endpoint.address, err)
		}
		server := &http.Server{
			Handler:           rawlog.Handler(endpoint.handler),
			ConnState:         rawlog.ConnState,
			ErrorLog:          service.HttpErrorLog(),
			ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    65_536,
		}
		serving := raw
		if endpoint.secure {
			serving = tls.NewListener(raw, certificates)
		} else {
			server.WriteTimeout = 150 * time.Second
		}
		listeners = append(listeners, listener{server, raw, service.DebugListener(server, serving)})
	}
	return listeners, nil
}

func announce(o options, ish bool, dataDir string, service *app.App, addresses hostInventory, listeners []listener) {
	writeAnnouncement(os.Stdout, o, ish, dataDir, service, addresses, listeners, supportsHyperlinks(os.Stdout), supportsAnsiQr(os.Stdout), terminalWidth(os.Stdout))
}

func writeAnnouncement(w io.Writer, o options, ish bool, dataDir string, service *app.App, addresses hostInventory, listeners []listener, hyperlinks, showQr bool, maxQrWidth int) {
	httpListener := listeners[0].raw
	httpAddresses := netcompat.BoundAddresses(httpListener)
	if o.public {
		fmt.Fprintf(w, "%s %s started (public mode)\nData directory: %s\nHTTP: %s\n"+
			"Requires a reverse proxy with a valid HTTPS certificate.\n",
			product.DisplayName, product.ReleaseVersion(), dataDir, httpAddresses)
	} else {
		fmt.Fprintf(w, "%s %s started\nData directory: %s\nHTTP: %s\n"+
			"Manifest HTTPS: %s (self-signed)\n",
			product.DisplayName, product.ReleaseVersion(), dataDir, httpAddresses, netcompat.BoundAddresses(listeners[1].raw))
	}
	if o.settings {
		fmt.Fprintln(w, "Settings enabled: /settings")
	}
	if o.debug == debugWeb {
		fmt.Fprintln(w, "Debug mode enabled: /debug")
	}
	if o.public {
		fmt.Fprintf(w, "\nTemporary root account:\n  Login: root@appleseum\n  Password: %s\n", service.ServicePassword())
		return
	}
	if addresses.bonjourErr != nil {
		fmt.Fprintln(w, "Same-device installation unavailable.")
		fmt.Fprintln(w, "Restart with --localhost-resolver=nip to enable it.")
	}
	if addresses.mdnsWarning != "" {
		fmt.Fprintln(w, addresses.mdnsWarning)
	}
	console := addresses.console
	host, httpPort, _ := net.SplitHostPort(httpListener.Addr().String())
	if ip := net.ParseIP(host); ip != nil && !ip.IsUnspecified() {
		console = []net.IP{ip}
	}
	type consoleLink struct {
		url, interfaceName string
	}
	var links []consoleLink
	if addresses.mdnsHost != "" {
		links = append(links, consoleLink{url: "http://" + net.JoinHostPort(addresses.mdnsHost, httpPort)})
	}
	if addresses.bonjour != "" {
		links = append(links, consoleLink{url: "http://" + net.JoinHostPort(addresses.bonjour, httpPort)})
	}
	for _, ip := range console {
		host := ip.String()
		links = append(links, consoleLink{
			url:           "http://" + net.JoinHostPort(host, httpPort),
			interfaceName: addresses.interfaceNames[host],
		})
	}
	width := 0
	for _, link := range links {
		width = max(width, len(link.url))
	}
	fmt.Fprintln(w, "\nAvailable at:")
	for _, link := range links {
		display := formatConsoleLink(link.url, hyperlinks)
		if link.interfaceName == "" {
			fmt.Fprintf(w, "  - %s\n", display)
			continue
		}
		fmt.Fprintf(w, "  - %s%s (%s)\n", display, strings.Repeat(" ", width-len(link.url)), link.interfaceName)
	}
	fmt.Fprintln(w, "The list is a hint and may omit reachable addresses or include unavailable ones.")
	if showQr {
		if qrUrl := selectQrUrl(o, addresses, httpPort, console); qrUrl != "" {
			if qr, qrWidth, err := renderConsoleQr(qrUrl); err == nil && (maxQrWidth <= 0 || qrWidth <= maxQrWidth) {
				qrLink := formatConsoleLink(qrUrl, hyperlinks)
				if ish {
					fmt.Fprintf(w, "\nOn another device, scan the QR for %s\nOn this device, tap a link above.\n%s\n", qrLink, qr)
				} else {
					fmt.Fprintf(w, "\nScan with your phone to open %s\nIf it fails, try another address above.\n%s\n", qrLink, qr)
				}
			}
		}
	}
}

// stop cancels running work, then gives open requests a moment to finish.
func stop(service *app.App, listeners []listener, mdnsResponder *hosting.MdnsResponder) {
	fmt.Println("Stopping server; press Ctrl+C again to force exit. Shutdown limit: 15s.")
	rawlog.Log("shutdown requested; forced exit after %s", shutdownTimeout)
	if mdnsResponder != nil {
		_ = mdnsResponder.Close()
	}
	cancelWork := rawlog.Begin("shutdown cancel active work")
	service.BeginShutdown()
	cancelWork()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, l := range listeners {
		if err := rawlog.Call("shutdown HTTP", func() error { return l.server.Shutdown(ctx) }); err != nil {
			l.server.Close()
		}
	}
}
