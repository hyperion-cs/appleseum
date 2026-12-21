package hosting

import (
	"strings"

	"appleseum/backend/internal/wire"
)

const (
	maxInstallModelBytes     = 40
	maxInstallOsVersionBytes = 24
)

var knownInstallOsNames = map[string]bool{
	"iOS":      true,
	"iPadOS":   true,
	"visionOS": true,
	"tvOS":     true,
	"watchOS":  true,
}

// ParseInstallDevice extracts explicit model and OS version tokens from an installer
// User-Agent. Short or browser User-Agents without those tokens return nil.
func ParseInstallDevice(userAgent string) *wire.InstallDevice {
	var out wire.InstallDevice
	for _, token := range strings.Fields(userAgent) {
		key, value, found := strings.Cut(token, "/")
		if !found || value == "" {
			continue
		}
		switch {
		case key == "model" && out.Name == "" && validInstallModel(value):
			if name, ok := appleDeviceModelNames[value]; ok {
				out.Name = name
			} else {
				out.Name = value
			}
		case knownInstallOsNames[key] && out.OsVersion == "" && validInstallOsVersion(value):
			out.OsName = key
			out.OsVersion = value
		}
	}
	if out.Name == "" && out.OsVersion == "" {
		return nil
	}
	return &out
}

func validInstallModel(value string) bool {
	if len(value) == 0 || len(value) > maxInstallModelBytes {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == ',' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func validInstallOsVersion(value string) bool {
	if len(value) == 0 || len(value) > maxInstallOsVersionBytes {
		return false
	}
	if value[0] < '0' || value[0] > '9' || value[len(value)-1] == '.' {
		return false
	}
	prevDot := false
	for i := range len(value) {
		c := value[i]
		if c == '.' {
			if prevDot {
				return false
			}
			prevDot = true
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
		prevDot = false
	}
	return true
}
