package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/hyperion-cs/appleseum/applekit/hosting"

	"appleseum/backend/internal/app"
	"appleseum/backend/internal/product"
)

type boolFlag struct {
	target *bool
}

func (f boolFlag) String() string {
	if f.target == nil {
		return "off"
	}
	if *f.target {
		return "on"
	}
	return "off"
}

func (f boolFlag) IsBoolFlag() bool { return true }

func (f boolFlag) Set(value string) error {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "on", "true":
		*f.target = true
	case "0", "off", "false":
		*f.target = false
	default:
		return errors.New("must be on or off")
	}
	return nil
}

func registerBoolFlag(flags *flag.FlagSet, target *bool, name string, def bool, usage string) {
	*target = def
	flags.Var(boolFlag{target: target}, name, usage)
}

// options is the validated command line.
type options struct {
	settings, storeAdmin, snapshot, public, sharedLibrary, httpsOff, version, explicitResolver bool
	debug                                                                            debugMode
	data, urlPrefix, launcher                                                        string
	idleTimeout                                                                      time.Duration
	resolver                                                                         hosting.Resolver
	// http and https are host:port; https is empty in public mode or with --https off, where a proxy terminates TLS.
	http, https string
}

func (o options) reverseProxy() bool { return o.public || o.httpsOff }

// parseOptions reads the command line; --help returns flag.ErrHelp.
func parseOptions(args []string) (options, error) {
	var o options
	flags := flag.NewFlagSet(product.Name, flag.ContinueOnError)
	registerBoolFlag(flags, &o.settings, "settings", true, "enable the settings tab and its API")
	registerBoolFlag(flags, &o.storeAdmin, "store-admin", false, "enable local store administration")
	registerBoolFlag(flags, &o.snapshot, "snapshot", false, "run on a temporary snapshot of the data directory")
	flags.Var(&o.debug, "debug", "debug mode: web or raw")
	registerBoolFlag(flags, &o.public, "public", false, "use separate browser sessions behind an HTTPS reverse proxy")
	registerBoolFlag(flags, &o.sharedLibrary, "shared-library", false, "share the local library among all users in public mode")
	flags.StringVar(&o.urlPrefix, "url-prefix", "", "URL path prefix for the entire utility")
	flags.BoolVar(&o.version, "version", false, "show version and exit")
	flags.StringVar(&o.data, "data", "", "store runtime data in `PATH`")
	flags.StringVar(&o.http, "http", product.DefHttpPort, "HTTP listen address")
	flags.StringVar(&o.https, "https", product.DefManifestPort, "HTTPS listen address")
	flags.DurationVar(&o.idleTimeout, "idle-timeout", 0, "stop after this duration without activity (0 disables)")
	flags.TextVar(&o.resolver, "localhost-resolver", hosting.Auto, "hostname resolver for same-device installation in iSH")
	registerLauncherFlag(flags, &o.launcher)
	flags.Usage = func() { usage(flags.Output()) }
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	if flags.NArg() != 0 {
		return o, fmt.Errorf("unexpected argument: %s", flags.Arg(0))
	}
	explicitLauncher := false
	flags.Visit(func(option *flag.Flag) {
		explicitLauncher = explicitLauncher || option.Name == "launcher"
	})
	if explicitLauncher {
		if err := validateLauncher(o.launcher, flags.NFlag()); err != nil {
			return o, err
		}
		return o, nil
	}
	if o.version {
		if flags.NFlag() > 1 {
			return o, errors.New("--version cannot be combined with other options")
		}
		return o, nil
	}
	if o.idleTimeout < 0 {
		return o, errors.New("--idle-timeout must not be negative")
	}
	explicitHttp, explicitHttps, explicitData, explicitUrlPrefix := false, false, false, false
	flags.Visit(func(option *flag.Flag) {
		explicitHttp = explicitHttp || option.Name == "http"
		explicitHttps = explicitHttps || option.Name == "https"
		explicitData = explicitData || option.Name == "data"
		explicitUrlPrefix = explicitUrlPrefix || option.Name == "url-prefix"
		o.explicitResolver = o.explicitResolver || option.Name == "localhost-resolver"
	})
	switch strings.ToLower(strings.TrimSpace(o.https)) {
	case "off", "0", "false":
		o.httpsOff = true
	}
	switch {
	case explicitHttp && o.http == "":
		return o, errors.New("--http must not be empty")
	case explicitHttps && o.https == "":
		return o, errors.New("--https must not be empty")
	case explicitData && o.data == "":
		return o, errors.New("--data must not be empty")
	case explicitUrlPrefix && o.urlPrefix == "":
		return o, errors.New("--url-prefix must not be empty")
	case o.public && o.storeAdmin:
		return o, errors.New("--store-admin cannot be combined with --public")
	case o.public && (o.debug == debugWeb || explicitHttps):
		return o, errors.New("--public cannot be combined with --debug=web or --https")
	case o.public && o.explicitResolver:
		return o, errors.New("--localhost-resolver cannot be combined with --public")
	case o.httpsOff && o.storeAdmin:
		return o, errors.New("--store-admin cannot be combined with --https off")
	case o.httpsOff && o.debug == debugWeb:
		return o, errors.New("--https off cannot be combined with --debug=web")
	case o.httpsOff && o.explicitResolver:
		return o, errors.New("--localhost-resolver cannot be combined with --https off")
	case o.sharedLibrary && !o.public:
		return o, errors.New("--shared-library requires --public")
	}
	if explicitUrlPrefix {
		normalized, err := app.NormalizeUrlPrefix(o.urlPrefix)
		if err != nil {
			return o, fmt.Errorf("--url-prefix: %w", err)
		}
		o.urlPrefix = normalized
	}
	if o.reverseProxy() {
		o.https = ""
	}
	for _, option := range []struct {
		name    string
		address *string
	}{{"http", &o.http}, {"https", &o.https}} {
		if *option.address == "" {
			continue
		}
		address, err := listenAddress(*option.address)
		if err != nil {
			return o, fmt.Errorf("--%s: %w", option.name, err)
		}
		*option.address = address
	}
	return o, nil
}

func validatePlatformOptions(o options, ish bool) error {
	return validatePlatformOptionsFor(o, runtime.GOOS, ish)
}

func validatePlatformOptionsFor(o options, platform string, ish bool) error {
	if o.snapshot && platform == "windows" {
		return errors.New("--snapshot is not supported on Windows")
	}
	if ish && o.public {
		return errors.New("--public is not supported in iSH")
	}
	if ish && o.httpsOff {
		return errors.New("--https off is not supported in iSH")
	}
	if !ish && o.explicitResolver {
		return errors.New("--localhost-resolver is only supported in iSH")
	}
	return nil
}

// addresses are the configured listeners, HTTP first.
func (o options) addresses() []string {
	if o.https == "" {
		return []string{o.http}
	}
	return []string{o.http, o.https}
}

// listenAddress accepts PORT or IP:PORT; a bare port listens on all network interfaces.
func listenAddress(address string) (string, error) {
	if _, err := strconv.ParseUint(address, 10, 16); err == nil {
		address = net.JoinHostPort("0.0.0.0", address)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return address, err
	}
	if host != "" && net.ParseIP(host) == nil {
		return address, errors.New("expected a port or IP:port")
	}
	if _, err = strconv.ParseUint(port, 10, 16); err != nil {
		return address, errors.New("invalid port")
	}
	return address, nil
}

// port is the port of an address listenAddress accepted, or "" for none.
func port(address string) string {
	_, port, _ := net.SplitHostPort(address)
	return port
}

func usage(output io.Writer) {
	fmt.Fprintf(output, `%s v%s
%s. Even apps missing from the App Store and your "purchases" — install them on iPhone/iPad without a cable.

Usage:
  %[4]s [options]

Options:
  --http PORT|IP:PORT
    HTTP listener for frontend, our API and IPA files.
    If only a port is specified, the server listens on all network interfaces.
    Default: %[5]s

  --https PORT|IP:PORT|off
    HTTPS listener for installation manifests, using a self-signed certificate.
    If only a port is specified, the server listens on all network interfaces.
    off: disable the built-in HTTPS listener and serve everything on --http;
      requires an HTTPS reverse proxy; cannot be combined with --debug=web.
    Cannot be specified with --public.
    Default: %[6]s; disabled with --public

  --localhost-resolver auto|bonjour|webrtc|nip
    Hostname resolver for the installation manifest in local "one device" mode via iSH.
    auto: tries resolvers in order — bonjour, webrtc, nip (default);
    bonjour: use only the device's local Bonjour service;
    webrtc: use only a temporary local .local name via Safari WebRTC;
    nip: hostname for the local IP via nip.io (uses third-party DNS; no HTTP requests).

  --public
    Use separate browser sessions.
    Disable the built-in HTTPS listener and serve everything on --http.
    Requires a reverse proxy with a valid HTTPS certificate for the entire utility.
    Cannot be combined with --debug=web or --https.

  --shared-library
    Share the local library among all users; otherwise, show only the current account’s apps.
    Requires --public. Other accounts’ apps remain read-only.

  --url-prefix PREFIX
    URL path prefix for the entire utility.

  --data PATH
    Runtime data directory.
    Linux, Android (Termux) and iOS/iPadOS (iSH) respect an absolute XDG_DATA_HOME.
    The selected absolute path is printed at startup.
    Default: Windows: %%LOCALAPPDATA%%\%[1]s\data
             macOS: ~/Library/Application Support/%[1]s
             Linux, Android (Termux), iOS/iPadOS (iSH): ~/.local/share/%[4]s

  --settings[=on|off]
    Enable the settings tab and its API.
    Default: on

  --idle-timeout DURATION
    Automatically stop the server after the specified period of inactivity
    (golang duration format, e.g., 5m, 30m, 1h). 0 disables the timeout.
    Default: 0 (disabled)

  --debug web|raw
    web: enable the debug tab, HTTP logs and internal errors.
         Web logs are stored in logs/ inside the data directory.
         Cannot be combined with --public or --https off.
    raw: write process, network and database diagnostics to logs/debug.log
         inside the data directory, without the debug tab.

  --version
    Show version and exit.

  -h, --help
    Show this help and exit.

Examples:
  %[4]s
  %[4]s --public --http 127.0.0.1:%[5]s

Boolean flags accept on/off, 1/0, or true/false.
`, product.DisplayName, product.Version, product.Tagline, product.Name, product.DefHttpPort, product.DefManifestPort)
}
