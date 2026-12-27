package httpx

import (
	"net/http"
	"strings"
)

// SetHeader writes a request header preserving name casing on HTTP/1.1 wire
// and removing any case-insensitive duplicate keys.
func SetHeader(h http.Header, name, value string) {
	if h == nil {
		return
	}
	DelHeader(h, name)
	h[name] = []string{value}
}

// GetHeader looks up a header value case-insensitively, handling keys written
// by SetHeader without Go canonicalization.
func GetHeader(h http.Header, name string) string {
	if values := h[name]; len(values) > 0 {
		return values[0]
	}
	for k, values := range h {
		if len(values) > 0 && strings.EqualFold(k, name) {
			return values[0]
		}
	}
	return ""
}

// DelHeader removes all entries matching name case-insensitively.
func DelHeader(h http.Header, name string) {
	for k := range h {
		if strings.EqualFold(k, name) {
			delete(h, k)
		}
	}
}
