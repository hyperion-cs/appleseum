package hosting

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	mdnsPort             = 5_353
	mdnsIpv4Group        = "224.0.0.251"
	mdnsIpv6Group        = "ff02::fb"
	mdnsPacketBytes      = 9_000
	mdnsMulticastTtl     = 255
	mdnsRecordTtl        = 120
	mdnsLegacyUnicastTtl = 10
	mdnsCacheFlushMask   = 0x8000
	mdnsProbeCount       = 2
	mdnsProbeInterval    = 200 * time.Millisecond
)

var (
	// ErrMdnsNameInUse reports that another responder already owns the requested .local hostname.
	ErrMdnsNameInUse = errors.New("mDNS hostname is already in use")
	// ErrMdnsUnavailable reports that local multicast mDNS cannot be started on this host.
	ErrMdnsUnavailable = errors.New("mDNS responder unavailable")
)

// normalizeMdnsHost validates and normalizes a single-label .local hostname.
func normalizeMdnsHost(host string) (normalized, wireName string, err error) {
	if ip, err := netip.ParseAddr(strings.TrimSpace(host)); err == nil && ip.Zone() == "" {
		return "", "", fmt.Errorf("invalid mDNS host %q: expected a .local hostname", host)
	}
	normalized, err = NormalizeHost(host)
	if err != nil {
		return "", "", err
	}
	label, ok := strings.CutSuffix(normalized, ".local")
	if !ok || label == "" || strings.Contains(label, ".") {
		return "", "", fmt.Errorf("invalid mDNS host %q: expected a single-label .local hostname", host)
	}
	return normalized, normalized + ".", nil
}

type mdnsQuery struct {
	id        uint16
	questions []dnsmessage.Question
	wantA     bool
	wantAaaa  bool
}

// parseMdnsQuery extracts any A/AAAA questions targeting wireName from packet.
func parseMdnsQuery(packet []byte, wireName string) (mdnsQuery, bool) {
	var msg dnsmessage.Message
	if err := msg.Unpack(packet); err != nil || msg.Response {
		return mdnsQuery{}, false
	}
	query := mdnsQuery{id: msg.ID}
	for _, question := range msg.Questions {
		if !strings.EqualFold(question.Name.String(), wireName) {
			continue
		}
		switch question.Type {
		case dnsmessage.TypeA:
			query.wantA = true
		case dnsmessage.TypeAAAA:
			query.wantAaaa = true
		case dnsmessage.TypeALL:
			query.wantA, query.wantAaaa = true, true
		default:
			continue
		}
		echoed := question
		echoed.Class &^= dnsmessage.Class(mdnsCacheFlushMask)
		query.questions = append(query.questions, echoed)
	}
	if !query.wantA && !query.wantAaaa {
		return mdnsQuery{}, false
	}
	return query, true
}

// mdnsResponseConflict reports whether packet carries a non-goodbye A/AAAA answer for wireName
// from another host (during serving, when ownIps is empty it returns false).
func mdnsResponseConflict(packet []byte, wireName string, ownIps []netip.Addr, probe bool) bool {
	if !probe && len(ownIps) == 0 {
		return false
	}
	var msg dnsmessage.Message
	if err := msg.Unpack(packet); err != nil || !msg.Response {
		return false
	}
	for _, section := range [][]dnsmessage.Resource{msg.Answers, msg.Additionals} {
		for _, resource := range section {
			if !strings.EqualFold(resource.Header.Name.String(), wireName) || resource.Header.TTL == 0 {
				continue
			}
			var addr netip.Addr
			switch body := resource.Body.(type) {
			case *dnsmessage.AResource:
				addr = netip.AddrFrom4(body.A)
			case *dnsmessage.AAAAResource:
				addr = netip.AddrFrom16(body.AAAA)
			default:
				continue
			}
			if probe || !slices.Contains(ownIps, addr) {
				return true
			}
		}
	}
	return false
}

// buildMdnsProbe encodes an mDNS probe query for wireName.
func buildMdnsProbe(wireName string) ([]byte, error) {
	name, err := dnsmessage.NewName(wireName)
	if err != nil {
		return nil, err
	}
	msg := dnsmessage.Message{
		Questions: []dnsmessage.Question{{
			Name:  name,
			Type:  dnsmessage.TypeALL,
			Class: dnsmessage.ClassINET,
		}},
	}
	return msg.Pack()
}

// buildMdnsResponse encodes an authoritative mDNS response with A/AAAA records for wireName.
func buildMdnsResponse(wireName string, ips []netip.Addr, ttl uint32, cacheFlush bool) ([]byte, error) {
	name, err := dnsmessage.NewName(wireName)
	if err != nil {
		return nil, err
	}
	class := dnsmessage.ClassINET
	if cacheFlush {
		class |= dnsmessage.Class(mdnsCacheFlushMask)
	}
	answers := buildMdnsAnswers(name, ips, class, ttl)
	if len(answers) == 0 {
		return nil, errors.New("no usable IP addresses for mDNS response")
	}
	msg := dnsmessage.Message{
		Header:  dnsmessage.Header{Response: true, Authoritative: true},
		Answers: answers,
	}
	return msg.Pack()
}

// buildMdnsLegacyUnicastResponse encodes an RFC 6762 §6.7 unicast reply for a one-shot
// query sent from a non-5353 port, including an immediate empty NODATA reply when ips is empty.
func buildMdnsLegacyUnicastResponse(query mdnsQuery, wireName string, ips []netip.Addr) ([]byte, error) {
	name, err := dnsmessage.NewName(wireName)
	if err != nil {
		return nil, err
	}
	msg := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: query.id, Response: true, Authoritative: true},
		Questions: query.questions,
		Answers:   buildMdnsAnswers(name, ips, dnsmessage.ClassINET, mdnsLegacyUnicastTtl),
	}
	return msg.Pack()
}

func usableMdnsIp(ip netip.Addr) bool {
	return ip.IsValid() && !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsLinkLocalUnicast() && !ip.IsMulticast()
}

func buildMdnsAnswers(name dnsmessage.Name, ips []netip.Addr, class dnsmessage.Class, ttl uint32) []dnsmessage.Resource {
	var answers []dnsmessage.Resource
	for _, ip := range ips {
		ip = ip.Unmap()
		if !usableMdnsIp(ip) {
			continue
		}
		if ip.Is4() {
			answers = append(answers, dnsmessage.Resource{
				Header: dnsmessage.ResourceHeader{Name: name, Type: dnsmessage.TypeA, Class: class, TTL: ttl},
				Body:   &dnsmessage.AResource{A: ip.As4()},
			})
			continue
		}
		if ip.Is6() {
			answers = append(answers, dnsmessage.Resource{
				Header: dnsmessage.ResourceHeader{Name: name, Type: dnsmessage.TypeAAAA, Class: class, TTL: ttl},
				Body:   &dnsmessage.AAAAResource{AAAA: ip.As16()},
			})
		}
	}
	return answers
}
