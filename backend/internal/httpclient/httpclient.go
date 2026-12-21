// Package httpclient builds HTTP clients for non-Apple requests with the shared
// Appleseum User-Agent and iSH transport tuning.
package httpclient

import (
	"crypto/tls"
	"net/http"
	"strings"
	"time"

	"appleseum/backend/internal/product"
)

const (
	ishReadBufferBytes  = 65_536
	ishWriteBufferBytes = 16_384
)

// Options configures an outgoing non-Apple HTTP client.
type Options struct {
	Base          *http.Client
	Transport     http.RoundTripper
	Timeout       time.Duration
	CheckRedirect func(req *http.Request, via []*http.Request) error
	UserAgent     string
	Ish           bool
}

// New builds an *http.Client for non-Apple requests that stamps the Appleseum
// User-Agent on every request (including redirects) and tunes transport settings for iSH.
func New(opts Options) *http.Client {
	ua := strings.TrimSpace(opts.UserAgent)
	if ua == "" {
		ua = product.UserAgent()
	}

	var baseTransport http.RoundTripper
	switch {
	case opts.Transport != nil:
		baseTransport = opts.Transport
	case opts.Base != nil && opts.Base.Transport != nil:
		baseTransport = opts.Base.Transport
	case opts.Ish:
		baseTransport = newIshTransport()
	default:
		baseTransport = http.DefaultTransport
	}

	timeout := opts.Timeout
	if timeout == 0 && opts.Base != nil {
		timeout = opts.Base.Timeout
	}
	checkRedirect := opts.CheckRedirect
	if checkRedirect == nil && opts.Base != nil {
		checkRedirect = opts.Base.CheckRedirect
	}
	var jar http.CookieJar
	if opts.Base != nil {
		jar = opts.Base.Jar
	}
	return &http.Client{
		Transport:     userAgentTransport{base: baseTransport, userAgent: ua},
		CheckRedirect: checkRedirect,
		Jar:           jar,
		Timeout:       timeout,
	}
}

type userAgentTransport struct {
	base      http.RoundTripper
	userAgent string
}

func (t userAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("User-Agent") != t.userAgent {
		req = req.Clone(req.Context())
		if req.Header == nil {
			req.Header = make(http.Header, 1)
		}
		req.Header.Set("User-Agent", t.userAgent)
	}
	return t.base.RoundTrip(req)
}

func (t userAgentTransport) CloseIdleConnections() {
	type closeIdler interface {
		CloseIdleConnections()
	}
	if tr, ok := t.base.(closeIdler); ok {
		tr.CloseIdleConnections()
	}
}

func newIshTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ForceAttemptHTTP2 = false
	tr.HTTP2 = nil
	tr.TLSClientConfig = &tls.Config{NextProtos: []string{"http/1.1"}}
	tr.TLSNextProto = make(map[string]func(string, *tls.Conn) http.RoundTripper)
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	tr.Protocols = protocols
	tr.ReadBufferSize = ishReadBufferBytes
	tr.WriteBufferSize = ishWriteBufferBytes
	return tr
}
