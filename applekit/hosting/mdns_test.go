package hosting

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func TestNormalizeMdnsHost(t *testing.T) {
	for _, test := range []struct {
		input    string
		wantHost string
		wantWire string
		wantErr  bool
	}{
		{input: "appleseum.local", wantHost: "appleseum.local", wantWire: "appleseum.local."},
		{input: "Appleseum.LOCAL.", wantHost: "appleseum.local", wantWire: "appleseum.local."},
		{input: "sub.appleseum.local", wantErr: true},
		{input: "appleseum.example", wantErr: true},
		{input: "192.168.1.10", wantErr: true},
		{input: "", wantErr: true},
		{input: ".local", wantErr: true},
	} {
		host, wire, err := normalizeMdnsHost(test.input)
		if (err != nil) != test.wantErr {
			t.Fatalf("normalizeMdnsHost(%q) err=%v, wantErr=%t", test.input, err, test.wantErr)
		}
		if host != test.wantHost || wire != test.wantWire {
			t.Fatalf("normalizeMdnsHost(%q) = (%q, %q), want (%q, %q)", test.input, host, wire, test.wantHost, test.wantWire)
		}
	}
}

func TestParseMdnsQuery(t *testing.T) {
	const wire = "appleseum.local."
	name := dnsmessage.MustNewName(wire)
	other := dnsmessage.MustNewName("other.local.")

	packQuery := func(id uint16, response bool, qName dnsmessage.Name, qType dnsmessage.Type, class dnsmessage.Class) []byte {
		t.Helper()
		msg := dnsmessage.Message{
			Header:    dnsmessage.Header{ID: id, Response: response},
			Questions: []dnsmessage.Question{{Name: qName, Type: qType, Class: class}},
		}
		data, err := msg.Pack()
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	q, ok := parseMdnsQuery(packQuery(0x1234, false, dnsmessage.MustNewName("Appleseum.LOCAL."), dnsmessage.TypeA, dnsmessage.ClassINET|dnsmessage.Class(mdnsCacheFlushMask)), wire)
	if !ok || !q.wantA || q.wantAaaa || q.id != 0x1234 || len(q.questions) != 1 || q.questions[0].Class != dnsmessage.ClassINET {
		t.Fatalf("TypeA: got (%+v, %t)", q, ok)
	}
	if q, ok := parseMdnsQuery(packQuery(1, false, name, dnsmessage.TypeAAAA, dnsmessage.ClassINET), wire); !ok || q.wantA || !q.wantAaaa {
		t.Fatalf("TypeAAAA: got (%+v, %t), want (wantAaaa=true)", q, ok)
	}
	if q, ok := parseMdnsQuery(packQuery(2, false, name, dnsmessage.TypeALL, dnsmessage.ClassINET), wire); !ok || !q.wantA || !q.wantAaaa {
		t.Fatalf("TypeALL: got (%+v, %t), want both true", q, ok)
	}
	if _, ok := parseMdnsQuery(packQuery(3, true, name, dnsmessage.TypeA, dnsmessage.ClassINET), wire); ok {
		t.Fatal("Response packet should be ignored")
	}
	if _, ok := parseMdnsQuery(packQuery(4, false, other, dnsmessage.TypeA, dnsmessage.ClassINET), wire); ok {
		t.Fatal("Unrelated host should be ignored")
	}
	if _, ok := parseMdnsQuery([]byte{1, 2, 3}, wire); ok {
		t.Fatal("Malformed packet should be ignored")
	}
}

func TestBuildMdnsLegacyUnicastResponse(t *testing.T) {
	const wire = "appleseum.local."
	name := dnsmessage.MustNewName(wire)
	query := mdnsQuery{
		id:        0x4242,
		questions: []dnsmessage.Question{{Name: name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
		wantA:     true,
	}
	encoded, err := buildMdnsLegacyUnicastResponse(query, wire, []netip.Addr{netip.MustParseAddr("192.168.1.42")})
	if err != nil {
		t.Fatal(err)
	}
	var resp dnsmessage.Message
	if err := resp.Unpack(encoded); err != nil {
		t.Fatal(err)
	}
	if resp.ID != query.id || !resp.Response || !resp.Authoritative || resp.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("unexpected header: %+v", resp.Header)
	}
	if len(resp.Questions) != 1 || resp.Questions[0].Type != dnsmessage.TypeA {
		t.Fatalf("unexpected echoed questions: %+v", resp.Questions)
	}
	if len(resp.Answers) != 1 || resp.Answers[0].Header.Class != dnsmessage.ClassINET || resp.Answers[0].Header.TTL != mdnsLegacyUnicastTtl {
		t.Fatalf("unexpected legacy unicast answers: %+v", resp.Answers)
	}

	nodataQuery := mdnsQuery{
		id:        0x5151,
		questions: []dnsmessage.Question{{Name: name, Type: dnsmessage.TypeAAAA, Class: dnsmessage.ClassINET}},
		wantAaaa:  true,
	}
	nodataEncoded, err := buildMdnsLegacyUnicastResponse(nodataQuery, wire, nil)
	if err != nil {
		t.Fatal(err)
	}
	var nodata dnsmessage.Message
	if err := nodata.Unpack(nodataEncoded); err != nil {
		t.Fatal(err)
	}
	if nodata.ID != nodataQuery.id || !nodata.Response || nodata.RCode != dnsmessage.RCodeSuccess || len(nodata.Answers) != 0 || len(nodata.Questions) != 1 {
		t.Fatalf("unexpected NODATA reply: %+v", nodata)
	}
}

func TestBuildMdnsProbeAndResponse(t *testing.T) {
	const wire = "appleseum.local."
	probe, err := buildMdnsProbe(wire)
	if err != nil {
		t.Fatal(err)
	}
	var probeMsg dnsmessage.Message
	if err := probeMsg.Unpack(probe); err != nil {
		t.Fatal(err)
	}
	if probeMsg.Response || len(probeMsg.Questions) != 1 || probeMsg.Questions[0].Type != dnsmessage.TypeALL {
		t.Fatalf("unexpected probe message: %+v", probeMsg)
	}

	ips := []netip.Addr{
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("fe80::1"),
		netip.MustParseAddr("192.168.1.42"),
		netip.MustParseAddr("fd00::42"),
	}
	encoded, err := buildMdnsResponse(wire, ips, mdnsRecordTtl, true)
	if err != nil {
		t.Fatal(err)
	}
	var resp dnsmessage.Message
	if err := resp.Unpack(encoded); err != nil {
		t.Fatal(err)
	}
	if !resp.Response || !resp.Authoritative || len(resp.Questions) != 0 {
		t.Fatalf("unexpected response header/questions: %+v", resp)
	}
	if len(resp.Answers) != 2 {
		t.Fatalf("got %d answers, want 2 (loopback and link-local filtered)", len(resp.Answers))
	}
	wantClass := dnsmessage.ClassINET | dnsmessage.Class(mdnsCacheFlushMask)
	for _, ans := range resp.Answers {
		if ans.Header.Class != wantClass || ans.Header.TTL != mdnsRecordTtl {
			t.Fatalf("unexpected answer header: %+v", ans.Header)
		}
	}

	goodbye, err := buildMdnsResponse(wire, []netip.Addr{netip.MustParseAddr("192.168.1.42")}, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	var goodbyeMsg dnsmessage.Message
	if err := goodbyeMsg.Unpack(goodbye); err != nil {
		t.Fatal(err)
	}
	if len(goodbyeMsg.Answers) != 1 || goodbyeMsg.Answers[0].Header.TTL != 0 {
		t.Fatalf("unexpected goodbye answers: %+v", goodbyeMsg.Answers)
	}

	if _, err := buildMdnsResponse(wire, []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("fe80::1")}, mdnsRecordTtl, true); err == nil {
		t.Fatal("expected error when no routable IPs are supplied")
	}
}

func TestMdnsResponseConflict(t *testing.T) {
	const wire = "appleseum.local."
	own := []netip.Addr{netip.MustParseAddr("192.168.1.42"), netip.MustParseAddr("fd00::42")}

	ownV4, err := buildMdnsResponse(wire, []netip.Addr{own[0]}, mdnsRecordTtl, true)
	if err != nil {
		t.Fatal(err)
	}
	foreignV4, err := buildMdnsResponse(wire, []netip.Addr{netip.MustParseAddr("192.168.1.99")}, mdnsRecordTtl, true)
	if err != nil {
		t.Fatal(err)
	}
	foreignV6, err := buildMdnsResponse(wire, []netip.Addr{netip.MustParseAddr("fd00::99")}, mdnsRecordTtl, true)
	if err != nil {
		t.Fatal(err)
	}
	goodbye, err := buildMdnsResponse(wire, []netip.Addr{netip.MustParseAddr("192.168.1.99")}, 0, true)
	if err != nil {
		t.Fatal(err)
	}

	if !mdnsResponseConflict(ownV4, wire, nil, true) {
		t.Fatal("probe mode should treat any positive-TTL answer as a conflict")
	}
	if mdnsResponseConflict(goodbye, wire, nil, true) {
		t.Fatal("goodbye (TTL=0) should not trigger conflict")
	}
	if mdnsResponseConflict(ownV4, wire, nil, false) {
		t.Fatal("empty ownIps during serving should not trigger self-conflict")
	}
	if mdnsResponseConflict(ownV4, wire, own, false) {
		t.Fatal("own IP echo should not trigger runtime conflict")
	}
	if !mdnsResponseConflict(foreignV4, wire, own, false) {
		t.Fatal("foreign IPv4 answer should trigger runtime conflict")
	}
	if !mdnsResponseConflict(foreignV6, wire, own, false) {
		t.Fatal("foreign IPv6 answer should trigger runtime conflict")
	}
}

func TestMatchInterfaceForSource(t *testing.T) {
	ifaces := []mdnsInterface{
		{
			index: 2,
			name:  "en0",
			ips:   []netip.Addr{netip.MustParseAddr("192.168.1.10")},
			cidrs: []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")},
		},
		{
			index: 5,
			name:  "utun0",
			ips:   []netip.Addr{netip.MustParseAddr("10.8.0.2")},
			cidrs: []netip.Prefix{netip.MustParsePrefix("10.8.0.2/24")},
		},
	}

	if got, ok := matchInterfaceForSource(ifaces, 5, netip.MustParseAddr("192.168.1.50")); !ok || got.name != "utun0" {
		t.Fatalf("explicit ifIndex match = (%v, %t), want utun0", got.name, ok)
	}
	if got, ok := matchInterfaceForSource(ifaces, 0, netip.MustParseAddr("192.168.1.50")); !ok || got.name != "en0" {
		t.Fatalf("subnet fallback match = (%v, %t), want en0", got.name, ok)
	}
	if got, ok := matchInterfaceForSource(ifaces, 0, netip.MustParseAddr("fe80::1234%en0")); !ok || got.name != "en0" {
		t.Fatalf("zone fallback match = (%v, %t), want en0", got.name, ok)
	}
	if _, ok := matchInterfaceForSource(ifaces, 0, netip.MustParseAddr("203.0.113.5")); ok {
		t.Fatal("unknown source should not match any interface")
	}
}

func TestStartMdnsRejectsInvalidAndLoopback(t *testing.T) {
	if _, err := StartMdns(context.Background(), MdnsConfig{Host: "invalid.example"}); err == nil {
		t.Fatal("expected error for non-.local host")
	}
	_, err := StartMdns(context.Background(), MdnsConfig{
		Host:   "appleseum.local",
		BindIp: netip.MustParseAddr("127.0.0.1"),
	})
	if !errors.Is(err, ErrMdnsUnavailable) {
		t.Fatalf("loopback bind err = %v, want ErrMdnsUnavailable", err)
	}
}
