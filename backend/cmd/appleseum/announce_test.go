package main

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"

	"appleseum/backend/internal/product"
)

func TestAnnounceBonjour(t *testing.T) {
	httpListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpListener.Close()
	httpsListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpsListener.Close()
	listeners := []listener{{raw: httpListener}, {raw: httpsListener}}
	httpAddress := httpListener.Addr().String()

	for _, unavailable := range []bool{false, true} {
		t.Run(map[bool]string{false: "Bonjour first", true: "unavailable remains usable"}[unavailable], func(t *testing.T) {
			addresses := hostInventory{console: []net.IP{net.IPv4(127, 0, 0, 1)}, bonjour: "phone-example.local"}
			if unavailable {
				addresses.bonjour, addresses.bonjourErr = "", errors.New("no Bonjour name resolving to loopback")
			}
			dataDir := t.TempDir()
			output := captureAnnouncement(options{}, true, dataDir, addresses, listeners, false, false, 0)
			want := product.DisplayName + " " + product.ReleaseVersion() + " started\n" +
				"Data directory: " + dataDir + "\n" +
				"HTTP: " + httpAddress + "\n" +
				"Manifest HTTPS: " + httpsListener.Addr().String() + " (self-signed)\n"
			if !strings.HasPrefix(output, want) {
				t.Fatal(output)
			}
			if unavailable {
				if !strings.Contains(output, "Same-device installation unavailable.") || !strings.Contains(output, "--localhost-resolver=nip") || !strings.Contains(output, "http://"+httpAddress) {
					t.Fatal(output)
				}
			} else if !strings.Contains(output, "Available at:\n  - http://phone-example.local:"+port(httpAddress)+"\n  - http://"+httpAddress) {
				t.Fatal(output)
			}
		})
	}
}

func TestAnnounceInterfaceNames(t *testing.T) {
	addresses := hostInventory{
		console: []net.IP{
			net.ParseIP("127.0.0.1"), net.ParseIP("192.0.2.114"), net.ParseIP("203.0.113.109"), net.IPv6loopback,
		},
		interfaceNames: map[string]string{"127.0.0.1": "lo0", "192.0.2.114": "en0", "::1": "lo0"},
	}
	for _, bind := range []string{"0.0.0.0", "127.0.0.1"} {
		t.Run(bind, func(t *testing.T) {
			httpListener, err := net.Listen("tcp4", net.JoinHostPort(bind, "0"))
			if err != nil {
				t.Fatal(err)
			}
			defer httpListener.Close()
			httpPort := port(httpListener.Addr().String())
			listeners := []listener{{raw: httpListener}, {raw: httpListener}}
			output := captureAnnouncement(options{}, false, t.TempDir(), addresses, listeners, false, false, 0)
			want := "  - http://127.0.0.1:" + httpPort + " (lo0)\n"
			if bind == "0.0.0.0" {
				want = "  - http://127.0.0.1:" + httpPort + "     (lo0)\n" +
					"  - http://192.0.2.114:" + httpPort + "   (en0)\n" +
					"  - http://203.0.113.109:" + httpPort + "\n" +
					"  - http://[::1]:" + httpPort + "         (lo0)\n"
			}
			want += "The list is a hint and may omit reachable addresses or include unavailable ones.\n"
			if _, links, found := strings.Cut(output, "\nAvailable at:\n"); !found || links != want {
				t.Fatalf("available links:\n%swant:\n%s", links, want)
			}
		})
	}
}

func TestAnnounceCommit(t *testing.T) {
	httpListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpListener.Close()
	httpsListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpsListener.Close()
	listeners := []listener{{raw: httpListener}, {raw: httpsListener}}
	addresses := hostInventory{console: []net.IP{net.IPv4(127, 0, 0, 1)}}

	orig := product.Commit
	defer func() { product.Commit = orig }()

	cases := []struct {
		commit   string
		wantLine string
	}{
		{commit: "", wantLine: product.DisplayName + " v" + product.Version + " started\n"},
		{commit: "5857e08", wantLine: product.DisplayName + " v" + product.Version + " (5857e08) started\n"},
		{commit: "5857e08-x", wantLine: product.DisplayName + " v" + product.Version + " (5857e08-x) started\n"},
	}
	for _, tc := range cases {
		t.Run("commit="+tc.commit, func(t *testing.T) {
			product.Commit = tc.commit
			output := captureAnnouncement(options{}, true, t.TempDir(), addresses, listeners, false, false, 0)
			if !strings.HasPrefix(output, tc.wantLine) {
				t.Fatalf("output:\n%s\nwant prefix %q", output, tc.wantLine)
			}
		})
	}
}

func TestAnnounceHyperlinks(t *testing.T) {
	httpListener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpListener.Close()
	httpPort := port(httpListener.Addr().String())
	listeners := []listener{{raw: httpListener}, {raw: httpListener}}
	addresses := hostInventory{
		mdnsHost:       "appleseum.local",
		console:        []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.0.2.114")},
		interfaceNames: map[string]string{"127.0.0.1": "lo0", "192.0.2.114": "en0"},
	}

	var plainBuf bytes.Buffer
	if supportsHyperlinks(&plainBuf) {
		t.Fatal("non-TTY writer should not advertise hyperlink support")
	}

	output := captureAnnouncement(options{}, false, t.TempDir(), addresses, listeners, true, true, 0)
	mdnsUrl := "http://appleseum.local:" + httpPort
	lanUrl := "http://192.0.2.114:" + httpPort
	wantMdns := "  - " + formatConsoleLink(mdnsUrl, true) + "\n"
	wantLan := "  - " + formatConsoleLink(lanUrl, true) + "     (en0)\n"
	wantQrCaption := "Scan with your phone to open " + formatConsoleLink(mdnsUrl, true) + "\nIf it fails, try another address above.\n"
	if !strings.Contains(output, wantMdns) {
		t.Fatalf("missing OSC 8 link for mDNS:\n%s", output)
	}
	if !strings.Contains(output, wantLan) {
		t.Fatalf("missing aligned OSC 8 link for LAN:\n%s", output)
	}
	if !strings.Contains(output, wantQrCaption) {
		t.Fatalf("missing OSC 8 link in QR caption:\n%s", output)
	}

	plainOutput := captureAnnouncement(options{}, false, t.TempDir(), addresses, listeners, false, true, 0)
	if !strings.Contains(plainOutput, "Scan with your phone to open "+mdnsUrl+"\nIf it fails, try another address above.\n") {
		t.Fatalf("plain output should not contain OSC 8 in QR caption:\n%s", plainOutput)
	}
}

func TestAnnounceMdnsAndWarning(t *testing.T) {
	httpListener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpListener.Close()
	httpPort := port(httpListener.Addr().String())
	listeners := []listener{{raw: httpListener}, {raw: httpListener}}

	t.Run("mDNS active with QR", func(t *testing.T) {
		addresses := hostInventory{
			mdnsHost: "appleseum.local",
			console:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.0.2.10")},
		}
		output := captureAnnouncement(options{}, false, t.TempDir(), addresses, listeners, false, true, 0)
		if !strings.Contains(output, "Available at:\n  - http://appleseum.local:"+httpPort+"\n") {
			t.Fatalf("mDNS link not first:\n%s", output)
		}
		if !strings.Contains(output, "Scan with your phone to open http://appleseum.local:"+httpPort+"\nIf it fails, try another address above.\n") {
			t.Fatalf("missing QR header for mDNS:\n%s", output)
		}
		if !strings.Contains(output, ansiBlackOnWhite) || !strings.Contains(output, ansiReset) {
			t.Fatalf("missing ANSI QR block:\n%s", output)
		}
	})

	t.Run("mDNS name conflict warning", func(t *testing.T) {
		addresses := hostInventory{
			mdnsWarning: "mDNS name appleseum.local is already in use on this network; using IP addresses instead.",
			console:     []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.0.2.10"), net.ParseIP("198.51.100.20")},
		}
		output := captureAnnouncement(options{}, false, t.TempDir(), addresses, listeners, false, true, 0)
		if !strings.Contains(output, addresses.mdnsWarning) {
			t.Fatalf("missing conflict warning:\n%s", output)
		}
		if strings.Contains(output, "http://appleseum.local:") {
			t.Fatalf("conflicted mDNS host should not appear in links:\n%s", output)
		}
		if strings.Contains(output, "Scan with your phone to open ") {
			t.Fatalf("ambiguous LAN IPs should not print a QR code:\n%s", output)
		}
	})
}

func TestSelectQrUrl(t *testing.T) {
	for _, test := range []struct {
		name      string
		opts      options
		addresses hostInventory
		console   []net.IP
		want      string
	}{
		{
			name:      "prefers mDNS",
			addresses: hostInventory{mdnsHost: "appleseum.local"},
			console:   []net.IP{net.ParseIP("192.0.2.10"), net.ParseIP("198.51.100.20")},
			want:      "http://appleseum.local:8080",
		},
		{
			name:      "iSH Bonjour",
			addresses: hostInventory{bonjour: "phone.local"},
			console:   []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.0.2.10")},
			want:      "http://phone.local:8080",
		},
		{
			name:    "single LAN IP fallback",
			console: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.0.2.10"), net.IPv6loopback},
			want:    "http://192.0.2.10:8080",
		},
		{
			name: "single Wi-Fi interface over cellular",
			addresses: hostInventory{
				interfaceNames: map[string]string{"192.0.2.10": "wlan0", "10.0.0.2": "rmnet_data0"},
			},
			console: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.0.2.10"), net.ParseIP("10.0.0.2")},
			want:    "http://192.0.2.10:8080",
		},
		{
			name: "ambiguous multiple LAN interfaces skipped",
			addresses: hostInventory{
				interfaceNames: map[string]string{"192.0.2.10": "en0", "198.51.100.20": "eth0"},
			},
			console: []net.IP{net.ParseIP("192.0.2.10"), net.ParseIP("198.51.100.20")},
			want:    "",
		},
		{
			name:    "loopback only skipped",
			console: []net.IP{net.ParseIP("127.0.0.1"), net.IPv6loopback},
			want:    "",
		},
		{
			name:      "public mode skipped",
			opts:      options{public: true},
			addresses: hostInventory{mdnsHost: "appleseum.local"},
			console:   []net.IP{net.ParseIP("192.0.2.10")},
			want:      "",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := selectQrUrl(test.opts, test.addresses, "8080", test.console); got != test.want {
				t.Fatalf("selectQrUrl() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRenderConsoleQr(t *testing.T) {
	qr, width, err := renderConsoleQr("http://appleseum.local:8080")
	if err != nil {
		t.Fatal(err)
	}
	if width != 29 {
		t.Fatalf("width = %d, want 29", width)
	}
	if !strings.ContainsRune(qr, '█') {
		t.Fatalf("expected full-block rune in rendered QR:\n%s", qr)
	}
	lines := strings.Split(qr, "\n")
	if len(lines) != 15 {
		t.Fatalf("unexpected QR height %d, want 15:\n%s", len(lines), qr)
	}
	for i, line := range lines {
		if !strings.HasPrefix(line, ansiBlackOnWhite) || !strings.HasSuffix(line, ansiReset) {
			t.Fatalf("line %d missing ANSI black-on-white framing: %q", i, line)
		}
	}
}

func TestAnnounceQrWidthGuard(t *testing.T) {
	httpListener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer httpListener.Close()
	listeners := []listener{{raw: httpListener}, {raw: httpListener}}
	addresses := hostInventory{
		bonjour: "phone.local",
		console: []net.IP{net.ParseIP("127.0.0.1")},
	}
	httpPort := port(httpListener.Addr().String())
	phoneUrl := "http://phone.local:" + httpPort
	_, qrWidth, err := renderConsoleQr(phoneUrl)
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name     string
		maxWidth int
		wantQr   bool
	}{
		{name: "unknown width prints QR", maxWidth: 0, wantQr: true},
		{name: "exact width prints QR", maxWidth: qrWidth, wantQr: true},
		{name: "narrow terminal skips QR", maxWidth: qrWidth - 1, wantQr: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := captureAnnouncement(options{}, true, t.TempDir(), addresses, listeners, true, true, test.maxWidth)
			wantCaption := "On another device, scan the QR for " + formatConsoleLink(phoneUrl, true) + "\nOn this device, tap a link above.\n"
			if strings.Contains(output, wantCaption) != test.wantQr {
				t.Fatalf("wantQr=%t:\n%s", test.wantQr, output)
			}
		})
	}
}

func TestMdnsConfigForOptions(t *testing.T) {
	for _, test := range []struct {
		name     string
		opts     options
		ish      bool
		wantOk   bool
		wantBind string
		wantV4   bool
		wantV6   bool
	}{
		{
			name:   "default IPv4 wildcard",
			opts:   options{http: "0.0.0.0:8080", https: "0.0.0.0:8443"},
			wantOk: true, wantV4: true,
		},
		{
			name:   "dual-stack IPv6 wildcard",
			opts:   options{http: "[::]:8080", https: "[::]:8443"},
			wantOk: true, wantV4: true, wantV6: true,
		},
		{
			name:   "explicit LAN IP on HTTP",
			opts:   options{http: "192.168.1.42:8080", https: "0.0.0.0:8443"},
			wantOk: true, wantBind: "192.168.1.42", wantV4: true,
		},
		{
			name:   "mismatched explicit HTTP and HTTPS IPs",
			opts:   options{http: "192.168.1.42:8080", https: "10.0.0.5:8443"},
			wantOk: false,
		},
		{
			name:   "loopback disabled",
			opts:   options{http: "127.0.0.1:8080", https: "0.0.0.0:8443"},
			wantOk: false,
		},
		{
			name:   "public disabled",
			opts:   options{public: true, http: "0.0.0.0:8080"},
			wantOk: false,
		},
		{
			name:   "iSH disabled",
			opts:   options{http: "0.0.0.0:8080", https: "0.0.0.0:8443"},
			ish:    true,
			wantOk: false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg, ok := mdnsConfigForOptions(test.opts, test.ish)
			if ok != test.wantOk {
				t.Fatalf("ok = %t, want %t", ok, test.wantOk)
			}
			if !ok {
				return
			}
			if cfg.Host != product.Name+".local" || cfg.Ipv4 != test.wantV4 || cfg.Ipv6 != test.wantV6 {
				t.Fatalf("cfg = %+v", cfg)
			}
			wantAddr := netip.Addr{}
			if test.wantBind != "" {
				wantAddr = netip.MustParseAddr(test.wantBind)
			}
			if cfg.BindIp != wantAddr {
				t.Fatalf("BindIp = %v, want %v", cfg.BindIp, wantAddr)
			}
		})
	}
}

func captureAnnouncement(o options, ish bool, dataDir string, addresses hostInventory, listeners []listener, hyperlinks, showQr bool, maxQrWidth int) string {
	var out bytes.Buffer
	writeAnnouncement(&out, o, ish, dataDir, nil, addresses, listeners, hyperlinks, showQr, maxQrWidth)
	return out.String()
}
