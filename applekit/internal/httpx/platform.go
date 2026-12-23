package httpx

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

type Platform struct {
	Model     string
	Version   string
	Build     string
	Darwin    string `json:",omitempty"`
	CfNetwork string `json:",omitempty"`
	WebKit    string `json:",omitempty"`
}

var platformTokens = []*regexp.Regexp{
	regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*[0-9]+,[0-9]+$`),
	regexp.MustCompile(`^[0-9]{1,2}\.[0-9]{1,2}(\.[0-9]{1,2})?$`),
	regexp.MustCompile(`^[0-9]{2}[A-Z][0-9]{1,5}[a-z]?$`),
	regexp.MustCompile(`^[0-9]{1,2}\.[0-9]{1,2}\.[0-9]{1,2}$`),
	regexp.MustCompile(`^[0-9]+(\.[0-9]+){1,4}$`),
	regexp.MustCompile(`^[0-9]+(\.[0-9]+){1,4}$`),
}

func (p Platform) Validate() error {
	p = p.Defaults()
	for i, value := range []string{p.Model, p.Version, p.Build, p.Darwin, p.CfNetwork, p.WebKit} {
		if len(value) > 64 || !platformTokens[i].MatchString(value) {
			return errors.New("invalid client platform")
		}
	}
	return nil
}

func (p Platform) Defaults() Platform {
	if p.Model == "" {
		p.Model = DefDeviceModel
	}
	if p.Version == "" {
		p.Version = DefMacOsVersion
	}
	if p.Build == "" {
		p.Build = DefMacOsBuild
	}
	if p.Darwin == "" {
		p.Darwin = defDarwinVersion
	}
	if p.CfNetwork == "" {
		p.CfNetwork = defCfNetworkVersion
	}
	if p.WebKit == "" {
		p.WebKit = defWebKitVersion
	}
	return p
}

func (p Platform) DarwinVersion() string {
	return p.Defaults().Darwin
}

func (p Platform) UserAgent(profile Profile) string {
	p = p.Defaults()
	if profile == AuthKit || profile == AuthKitPostData {
		return "akd/1.0 CFNetwork/" + p.CfNetwork + " Darwin/" + p.Darwin
	}
	suffix := " (Macintosh; OS X " + p.Version + "; " + p.Build + ") AppleWebKit/" + p.WebKit + " AMS/1 (dt:1)"
	return strings.Replace(profile.UserAgent(), DefMacUserAgentSuffix, suffix, 1)
}

func (p Platform) ClientInfo(application string) string {
	p = p.Defaults()
	return "<" + p.Model + "> <macOS;" + p.Version + ";" + p.Build + "> <" + application + ">"
}

type platformKey struct{}

func WithPlatform(ctx context.Context, platform Platform) context.Context {
	return context.WithValue(ctx, platformKey{}, platform)
}

func PlatformFromContext(ctx context.Context) Platform {
	p, _ := ctx.Value(platformKey{}).(Platform)
	return p.Defaults()
}
