package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseOptions(t *testing.T) {
	o, err := parseOptions([]string{"--http", "8080", "--https", "127.0.0.1:8443", "--settings"})
	if err != nil || o.http != "0.0.0.0:8080" || o.https != "127.0.0.1:8443" || !o.settings || o.resolver != "auto" {
		t.Fatalf("local options = %+v, %v", o, err)
	}
	if !slices.Equal(o.addresses(), []string{"0.0.0.0:8080", "127.0.0.1:8443"}) {
		t.Fatalf("local listeners = %v", o.addresses())
	}
	o, err = parseOptions([]string{"--public", "--shared-library", "--http", "127.0.0.1:9000", "--url-prefix", "/app/"})
	if err != nil || o.https != "" || o.httpsOff || !o.reverseProxy() || o.urlPrefix != "/app" || !slices.Equal(o.addresses(), []string{"127.0.0.1:9000"}) || port(o.https) != "" {
		t.Fatalf("public options = %+v, %v", o, err)
	}
	for _, offVal := range []string{"off", "OFF", "0", "false", "False"} {
		o, err = parseOptions([]string{"--https", offVal, "--http", "127.0.0.1:9000", "--url-prefix", "/secret"})
		if err != nil || !o.httpsOff || o.https != "" || o.public || !o.reverseProxy() || o.urlPrefix != "/secret" || !slices.Equal(o.addresses(), []string{"127.0.0.1:9000"}) {
			t.Fatalf("parseOptions(--https %q) = %+v, %v", offVal, o, err)
		}
		if err := validatePlatformOptionsFor(o, "linux", true); err == nil {
			t.Fatalf("--https %q must be rejected in iSH", offVal)
		}
		if err := validatePlatformOptionsFor(o, "linux", false); err != nil {
			t.Fatalf("--https %q failed outside iSH: %v", offVal, err)
		}
	}
	o, err = parseOptions([]string{"--https", "127.0.0.1:0"})
	if err != nil || o.httpsOff || o.https != "127.0.0.1:0" {
		t.Fatalf("--https 127.0.0.1:0 = %+v, %v", o, err)
	}
	o, err = parseOptions([]string{"--https=off", "--debug=raw"})
	if err != nil || !o.httpsOff || o.debug != debugRaw {
		t.Fatalf("--https=off --debug=raw = %+v, %v", o, err)
	}
	o, err = parseOptions([]string{"--url-prefix", "/app"})
	if err != nil || o.urlPrefix != "/app" || o.public || o.httpsOff || o.reverseProxy() {
		t.Fatalf("local --url-prefix = %+v, %v", o, err)
	}
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"/", ""},
		{"/app", "/app"},
		{"/app/", "/app"},
		{"/a/b-c_1.2~3", "/a/b-c_1.2~3"},
	} {
		o, err = parseOptions([]string{"--public", "--url-prefix", tc.raw})
		if err != nil || o.urlPrefix != tc.want {
			t.Fatalf("parseOptions(--url-prefix %q) = %q, %v (want %q)", tc.raw, o.urlPrefix, err, tc.want)
		}
	}
	for _, args := range [][]string{
		{"--public", "--debug=web"},
		{"--public", "--debug", "web"},
		{"--debug"},
		{"--debug=true"},
		{"--debug=1"},
		{"--settings=yes"},
		{"--public=2"},
		{"--public", "--store-admin"},
		{"--public", "--https", "8443"},
		{"--public", "--https", "off"},
		{"--public", "--localhost-resolver", "auto"},
		{"--https", "off", "--debug=web"},
		{"--https", "off", "--store-admin"},
		{"--https", "off", "--localhost-resolver", "auto"},
		{"--shared-library"},
		{"--public", "--url-prefix", ""},
		{"--public", "--url-prefix", "relative"},
		{"--public", "--url-prefix", "/a/../b"},
		{"--public", "--url-prefix", "/a/./b"},
		{"--public", "--url-prefix", "/a//b"},
		{"--public", "--url-prefix", "/a//"},
		{"--public", "--url-prefix", "/a?x=1"},
		{"--public", "--url-prefix", "/a#frag"},
		{"--public", "--url-prefix", "/a b"},
		{"--http", ""},
		{"--https", ""},
		{"--http", "localhost:80"},
		{"--https", "70000"},
		{"extra"},
		{"--localhost-resolver", "other"},
		{"--localhost-resolver", ""},
		{"--data", ""},
	} {
		if _, err := parseOptions(args); err == nil {
			t.Fatalf("parseOptions(%q) accepted invalid options", args)
		}
	}
	if _, err := parseOptions([]string{"-h"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("help = %v", err)
	}
	o, err = parseOptions([]string{"--version"})
	if err != nil || !o.version {
		t.Fatalf("version options = %+v, %v", o, err)
	}
	if _, err := parseOptions([]string{"--version", "extra"}); err == nil {
		t.Fatal("parseOptions accepted --version with positional argument")
	}
	for _, args := range [][]string{{"--version", "--public"}, {"--version", "--http", "8080"}, {"--version", "--snapshot"}} {
		if _, err := parseOptions(args); err == nil {
			t.Fatalf("parseOptions(%q) accepted --version with other flags", args)
		}
	}
	for _, resolver := range []string{"auto", "bonjour", "webrtc", "nip"} {
		o, err = parseOptions([]string{"--localhost-resolver=" + resolver})
		if err != nil || string(o.resolver) != resolver || !o.explicitResolver {
			t.Fatalf("--localhost-resolver=%s options = %+v, %v", resolver, o, err)
		}
		if err := validatePlatformOptions(o, false); err == nil {
			t.Fatalf("--localhost-resolver=%s must be rejected outside iSH", resolver)
		}
		if err := validatePlatformOptions(o, true); err != nil {
			t.Fatalf("--localhost-resolver=%s failed in iSH: %v", resolver, err)
		}
	}
	defOpts, err := parseOptions(nil)
	if err != nil || defOpts.explicitResolver || !defOpts.settings {
		t.Fatalf("default options = %+v, %v", defOpts, err)
	}
	if err := validatePlatformOptions(defOpts, false); err != nil {
		t.Fatalf("default options outside iSH: %v", err)
	}
	for _, tc := range []struct {
		args     []string
		settings bool
		pub      bool
		shared   bool
		storeAdm bool
	}{
		{[]string{"--settings=off"}, false, false, false, false},
		{[]string{"--settings=0"}, false, false, false, false},
		{[]string{"--settings=false"}, false, false, false, false},
		{[]string{"--settings=OFF"}, false, false, false, false},
		{[]string{"--settings=on"}, true, false, false, false},
		{[]string{"--settings=1"}, true, false, false, false},
		{[]string{"--settings=true"}, true, false, false, false},
		{[]string{"--settings"}, true, false, false, false},
		{[]string{"--public=on", "--shared-library=1", "--settings=0"}, false, true, true, false},
		{[]string{"--public=1", "--shared-library=ON"}, true, true, true, false},
		{[]string{"--store-admin=on"}, true, false, false, true},
		{[]string{"--store-admin=1", "--settings=off"}, false, false, false, true},
	} {
		o, err = parseOptions(tc.args)
		if err != nil || o.settings != tc.settings || o.public != tc.pub || o.sharedLibrary != tc.shared || o.storeAdmin != tc.storeAdm {
			t.Fatalf("parseOptions(%q) = %+v, %v (want settings=%t public=%t shared=%t storeAdmin=%t)", tc.args, o, err, tc.settings, tc.pub, tc.shared, tc.storeAdm)
		}
	}
	o, err = parseOptions([]string{"--store-admin"})
	if err != nil || !o.storeAdmin {
		t.Fatalf("store-admin options = %+v, %v", o, err)
	}
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"--snapshot"}, true},
		{[]string{"--snapshot=on"}, true},
		{[]string{"--snapshot=1"}, true},
		{[]string{"--snapshot=off"}, false},
		{[]string{"--snapshot=0"}, false},
		{[]string{"--snapshot", "--public", "--store-admin=off", "--data", "/tmp/data", "--debug=raw"}, true},
	} {
		o, err = parseOptions(tc.args)
		if err != nil || o.snapshot != tc.want {
			t.Fatalf("parseOptions(%q) = %+v, %v (want snapshot=%t)", tc.args, o, err, tc.want)
		}
	}
	for _, tc := range []struct {
		platform string
		ish      bool
		wantErr  bool
	}{
		{"windows", false, true},
		{"linux", false, false},
		{"linux", true, false},
		{"darwin", false, false},
		{"android", false, false},
	} {
		err = validatePlatformOptionsFor(options{snapshot: true}, tc.platform, tc.ish)
		if (err != nil) != tc.wantErr {
			t.Fatalf("validatePlatformOptionsFor(snapshot, %q, ish=%t) = %v, wantErr=%t", tc.platform, tc.ish, err, tc.wantErr)
		}
	}
	o, err = parseOptions([]string{"--idle-timeout", "5m"})
	if err != nil || o.idleTimeout != 5*time.Minute {
		t.Fatalf("idle-timeout options = %+v, %v", o, err)
	}
	for _, args := range [][]string{{"--idle-timeout", "-1s"}, {"--idle-timeout", "notaduration"}} {
		if _, err := parseOptions(args); err == nil {
			t.Fatalf("parseOptions(%q) accepted invalid idle-timeout", args)
		}
	}
	var helpText bytes.Buffer
	usage(&helpText)
	if !strings.Contains(helpText.String(), "--idle-timeout") {
		t.Fatal("usage must document --idle-timeout")
	}
	if !strings.Contains(helpText.String(), "--https PORT|IP:PORT|off") {
		t.Fatal("usage must document --https PORT|IP:PORT|off")
	}
	if !strings.Contains(helpText.String(), "URL path prefix for the entire utility.") {
		t.Fatal("usage must document concise --url-prefix")
	}
	if !strings.Contains(helpText.String(), "Cannot be combined with --public or --https off.") {
		t.Fatal("usage must document --debug=web incompatibility with --https off")
	}
	if !strings.Contains(helpText.String(), "--localhost-resolver auto|bonjour|webrtc|nip") {
		t.Fatal("usage must document --localhost-resolver auto|bonjour|webrtc|nip")
	}
	if strings.Contains(helpText.String(), "--launcher") {
		t.Fatal("usage must not mention internal --launcher flag")
	}
	if strings.Contains(helpText.String(), "--snapshot") {
		t.Fatal("usage must not mention internal --snapshot flag")
	}
	usage(io.Discard)
}

func TestPublicDebugOptions(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		want  debugMode
		valid bool
	}{
		{nil, "", true},
		{[]string{"--debug=raw"}, debugRaw, true},
		{[]string{"--debug", "raw"}, debugRaw, true},
		{[]string{"--debug=raw", "--shared-library"}, debugRaw, true},
		{[]string{"--debug"}, "", false},
		{[]string{"--debug=web"}, "", false},
		{[]string{"--debug", "web"}, "", false},
		{[]string{"--debug=true"}, "", false},
		{[]string{"--debug=false"}, "", false},
		{[]string{"--debug=1"}, "", false},
		{[]string{"--debug=0"}, "", false},
		{[]string{"--debug=raw", "--https", "8443"}, "", false},
	} {
		args := append([]string{"--public"}, tc.args...)
		o, err := parseOptions(args)
		if (err == nil) != tc.valid {
			t.Fatalf("parseOptions(%q): %v", args, err)
		}
		if tc.valid && (o.debug != tc.want || !o.public || o.https != "") {
			t.Fatalf("parseOptions(%q) = %+v", args, o)
		}
	}
}
