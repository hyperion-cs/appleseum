package httpx

import (
	"context"
	"strings"
	"testing"
)

func TestPlatformMetadataIsLocalToItsRequestContext(t *testing.T) {
	p := Platform{Model: "MacBookAir9,1", Version: "15.7", Build: "24G222", Darwin: "24.6.0", CfNetwork: "3826.600.41", WebKit: "0621.3.11.11.3"}
	ctx := WithProfile(WithPlatform(context.Background(), p), Accounts)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if agent := UserAgentFor(ctx); !strings.Contains(agent, "OS X 15.7; 24G222") || !strings.Contains(agent, "AppleWebKit/0621.3.11.11.3") || !strings.HasPrefix(agent, "com.apple.accountsd/113") {
		t.Fatal(agent)
	}
	if UserAgentFor(context.Background()) != DefConfiguratorUserAgent || Accounts.UserAgent() != DefAccountsUserAgent {
		t.Fatal("global client identity changed")
	}
	if got := p.UserAgent(AuthKit); got != "akd/1.0 CFNetwork/3826.600.41 Darwin/24.6.0" {
		t.Fatalf("AuthKit protocol agent = %q", got)
	}
	for darwin, wantDarwin := range map[string]string{
		"":       "25.5.0",
		"24.6.0": "24.6.0",
		"25.5.0": "25.5.0",
		"25.6.0": "25.6.0",
		"27.0.0": "27.0.0",
		"27.2.0": "27.2.0",
	} {
		pl := Platform{Model: "MacBookPro18,1", Version: "26.5", Build: "25F71", Darwin: darwin}
		if got := pl.DarwinVersion(); got != wantDarwin {
			t.Fatalf("DarwinVersion(%q) = %q, want %q", darwin, got, wantDarwin)
		}
	}
	if got := (Platform{}).UserAgent(AuthKit); got != DefAuthKitUserAgent {
		t.Fatalf("default AuthKit UA = %q, want %q", got, DefAuthKitUserAgent)
	}
	if got := (Platform{}).UserAgent(Configurator); got != DefConfiguratorUserAgent {
		t.Fatalf("default Configurator UA = %q, want %q", got, DefConfiguratorUserAgent)
	}
	for _, invalid := range []Platform{
		{Model: "MacBookAir9,1\r\nX: 1"},
		{Version: "15.7; injected"},
		{Build: "24G222>"},
		{Darwin: "27.2.0\r\nX: 1"},
		{Darwin: "27.2"},
		{CfNetwork: "3896\r\nX: 1"},
		{CfNetwork: "3896"},
		{WebKit: "2626; bad"},
		{WebKit: "2626"},
	} {
		if invalid.Validate() == nil {
			t.Fatal("invalid header metadata accepted")
		}
	}
}
