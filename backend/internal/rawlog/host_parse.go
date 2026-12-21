package rawlog

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
)

const (
	maxOsReleaseBytes = 4_096
	maxHostFieldBytes = 128
)

var (
	hostOsOnce   sync.Once
	cachedHostOs string
)

func cachedHostOsLine() string {
	hostOsOnce.Do(func() { cachedHostOs = hostOsLine() })
	return cachedHostOs
}

func sanitizeHostValue(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return boundedHeaderValue(strings.Join(strings.Fields(s), " "), maxHostFieldBytes)
}

func formatHostLine(osName string, kv ...string) string {
	cleanOs := sanitizeHostValue(osName)
	if cleanOs == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("host os=")
	b.WriteString(strconv.Quote(cleanOs))
	for i := 0; i+1 < len(kv); i += 2 {
		if val := sanitizeHostValue(kv[i+1]); val != "" {
			b.WriteByte(' ')
			b.WriteString(kv[i])
			b.WriteByte('=')
			b.WriteString(strconv.Quote(val))
		}
	}
	return b.String()
}

func formatWindowsVersion(major, minor, build uint32, ubr uint64, hasUbr bool) string {
	if major == 0 && minor == 0 && build == 0 {
		return ""
	}
	if hasUbr {
		return fmt.Sprintf("%d.%d.%d.%d", major, minor, build, ubr)
	}
	return fmt.Sprintf("%d.%d.%d", major, minor, build)
}

func parseOsRelease(data []byte) string {
	var pretty, name, id, versionId string
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val = strings.Trim(strings.TrimSpace(val), "\"'")
		switch strings.TrimSpace(key) {
		case "PRETTY_NAME":
			pretty = val
		case "NAME":
			name = val
		case "ID":
			id = val
		case "VERSION_ID":
			versionId = val
		}
	}
	if v := sanitizeHostValue(pretty); v != "" {
		return v
	}
	base := name
	if base == "" {
		base = id
	}
	if base == "" {
		return ""
	}
	if versionId != "" {
		return sanitizeHostValue(base + " " + versionId)
	}
	return sanitizeHostValue(base)
}
