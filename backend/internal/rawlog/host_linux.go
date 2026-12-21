//go:build linux && !android

package rawlog

import (
	"io"
	"os"
)

func hostOsLine() string {
	osName := "Linux"
	for _, path := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(f, maxOsReleaseBytes))
		f.Close()
		if readErr == nil {
			if parsed := parseOsRelease(data); parsed != "" {
				osName = parsed
				break
			}
		}
	}

	var container string
	if _, err := os.Stat("/.dockerenv"); err == nil {
		container = "docker"
	} else if _, err := os.Stat("/run/.containerenv"); err == nil {
		container = "podman"
	}

	return formatHostLine(osName, "container", container)
}
