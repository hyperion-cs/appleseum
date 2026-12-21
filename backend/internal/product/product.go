package product

import "strings"

const (
	Name            = "appleseum"
	DisplayName     = "Appleseum"
	Tagline         = "The apps you need are here"
	TaglineRu       = "Нужные приложения здесь"
	RepositoryUrl   = "https://github.com/hyperion-cs/appleseum"
	DefHttpPort     = "8080"
	DefManifestPort = "8443"
)

// Release builds override Version and Commit with -ldflags -X.
var (
	Version = "0.0.0"
	Commit  = ""
)

// ReleaseVersion returns "v<Version>" or "v<Version> (<Commit>)" when Commit is set.
func ReleaseVersion() string {
	if Commit == "" {
		return "v" + Version
	}
	return "v" + Version + " (" + Commit + ")"
}

// UserAgent returns the HTTP User-Agent string for non-Apple requests ("Appleseum v<Version>").
func UserAgent() string {
	return UserAgentFor(Version)
}

// UserAgentFor formats an Appleseum HTTP User-Agent string for a specific version.
func UserAgentFor(version string) string {
	v := strings.TrimSpace(version)
	if v == "" {
		v = Version
	}
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	return DisplayName + " " + v
}
