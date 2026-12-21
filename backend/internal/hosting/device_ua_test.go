package hosting

import (
	"strings"
	"testing"

	"appleseum/backend/internal/wire"
)

func TestParseInstallDevice(t *testing.T) {
	cases := []struct {
		name string
		ua   string
		want *wire.InstallDevice
	}{
		{
			name: "ios27 appstored full",
			ua:   "com.apple.appstored/1.0 iOS/27.2.1 model/iPhone12,3 hwp/t8030 build/24B156 (6; dt:205) AMS/1",
			want: &wire.InstallDevice{Name: "iPhone 11 Pro", OsName: "iOS", OsVersion: "27.2.1"},
		},
		{
			name: "ios12 itunesstored full",
			ua:   "itunesstored/1.0 iOS/12.5.7 model/iPhone7,2 hwp/t7000 build/16H81 (2; dt:106)",
			want: &wire.InstallDevice{Name: "iPhone 6", OsName: "iOS", OsVersion: "12.5.7"},
		},
		{
			name: "ipad keeps reported ios name",
			ua:   "com.apple.appstored/1.0 iOS/18.5 model/iPad17,3 hwp/t8142 build/22F76",
			want: &wire.InstallDevice{Name: "iPad Pro 13-inch (M5)", OsName: "iOS", OsVersion: "18.5"},
		},
		{
			name: "unknown model falls back to raw identifier",
			ua:   "com.apple.appstored/1.0 iOS/30.0 model/iPhone25,1 build/28A1",
			want: &wire.InstallDevice{Name: "iPhone25,1", OsName: "iOS", OsVersion: "30.0"},
		},
		{
			name: "short cfnetwork darwin returns nil",
			ua:   "appstored/1 CFNetwork/3826.500.131 Darwin/26.2.0",
			want: nil,
		},
		{
			name: "safari returns nil",
			ua:   "Mozilla/5.0 (iPhone; CPU iPhone OS 18_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Mobile/15E148 Safari/604.1",
			want: nil,
		},
		{
			name: "curl returns nil",
			ua:   "curl/8.7.1",
			want: nil,
		},
		{
			name: "empty returns nil",
			ua:   "",
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseInstallDevice(tc.ua)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("ParseInstallDevice(%q) = %+v, want nil", tc.ua, got)
				}
				return
			}
			if got == nil || *got != *tc.want {
				t.Fatalf("ParseInstallDevice(%q) = %+v, want %+v", tc.ua, got, tc.want)
			}
		})
	}
}

func TestAppleDeviceModelNamesClean(t *testing.T) {
	if len(appleDeviceModelNames) < 150 {
		t.Fatalf("unexpectedly small model table: %d", len(appleDeviceModelNames))
	}
	for id, name := range appleDeviceModelNames {
		if strings.TrimSpace(name) == "" {
			t.Fatalf("empty model name for %s", id)
		}
		for _, noise := range []string{"[Wi-Fi", "(Global)", "(US)"} {
			if strings.Contains(name, noise) {
				t.Fatalf("model %s has uncleaned suffix %q in %q", id, noise, name)
			}
		}
	}
}

func TestProgressRecordsAndMergesDevice(t *testing.T) {
	p := new(Progress)
	p.Manifest("h1", "trace01", []Package{{Id: "a", Size: 100}}, "com.apple.appstored/1.0 iOS/27.2.1")(true)
	if got := p.Snapshot("h1", "trace01").Device; got == nil || got.Name != "" || got.OsName != "iOS" || got.OsVersion != "27.2.1" {
		t.Fatalf("manifest device: %+v", got)
	}
	tr := p.File("h1", "trace01", "a", 100, "com.apple.appstored/1.0 model/iPhone12,3")
	tr.Finish(true)
	want := wire.InstallDevice{Name: "iPhone 11 Pro", OsName: "iOS", OsVersion: "27.2.1"}
	if got := p.Snapshot("h1", "trace01").Device; got == nil || *got != want {
		t.Fatalf("merged device: %+v, want %+v", got, want)
	}
}
