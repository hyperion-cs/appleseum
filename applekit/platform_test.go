package applekit

import (
	"slices"
	"strings"
	"testing"
)

func TestPlatformCatalogAndCompatibility(t *testing.T) {
	models, versions := DeviceModels(), MacOsVersions()
	seen := map[string]bool{}
	seenName := map[string]bool{}
	for i, model := range models {
		if seen[model.Id] || seenName[model.Name] || i > 0 && models[i-1].Year < model.Year || model.MinOs < 15 {
			t.Fatal("invalid or duplicate model catalog", model)
		}
		seen[model.Id] = true
		seenName[model.Name] = true
	}
	if len(models) != 27 {
		t.Fatalf("len(models) = %d, want 27", len(models))
	}
	if len(versions) != 1 {
		t.Fatalf("len(versions) = %d, want 1", len(versions))
	}
	for _, id := range []string{
		"Mac17,9", "Mac17,8", "Mac17,4", "Mac17,3", "Mac17,5", "Mac17,2",
		"Mac16,13", "Mac16,12", "Mac16,1", "Mac16,8", "Mac16,7",
		"Mac15,13", "Mac15,12", "Mac15,3", "Mac15,6", "Mac15,7",
		"Mac14,9", "Mac14,10", "Mac14,15", "Mac14,7", "Mac14,2",
		"MacBookPro18,3", "MacBookPro18,1", "MacBookPro17,1", "MacBookPro16,2", "MacBookAir10,1", "MacBookPro16,1",
	} {
		if !seen[id] {
			t.Fatal("supported notebook missing", id)
		}
	}
	for _, id := range []string{
		"Mac18,1", "Mac17,10", "Mac17,11", "Mac17,12", "Mac17,13",
		"Mac17,6", "Mac17,7", "Mac16,5", "Mac16,6",
		"Mac15,8", "Mac15,9", "Mac15,10", "Mac15,11",
		"Mac14,5", "Mac14,6", "MacBookPro18,2", "MacBookPro18,4",
		"MacBookAir8,2", "MacBookPro14,3", "MacBook10,1",
		"MacBookPro16,3", "MacBookAir9,1", "MacBookPro15,4", "MacBookPro15,1", "MacBookPro15,3", "MacBookPro15,2",
		"MacBookPro16,4",
	} {
		if seen[id] {
			t.Fatal("unsupported or excluded notebook offered", id)
		}
	}
	for i := 1; i < len(versions); i++ {
		if slices.Compare(versionParts(versions[i-1].Version), versionParts(versions[i].Version)) <= 0 {
			t.Fatal("versions not newest first")
		}
	}
	for _, tc := range []struct {
		model, version string
		valid          bool
	}{
		{"MacBookAir9,1", "15.7", false}, {"MacBookAir9,1", "26.5", false},
		{"Mac16,13", "26.5", true}, {"Mac17,8", "26.5", true}, {"Mac17,9", "26.5", true}, {"Mac17,5", "26.5", true},
		{"Mac17,7", "26.5", false}, {"Mac17,6", "26.5", false}, {"Mac16,5", "26.5", false}, {"Mac16,6", "26.5", false},
		{"Mac15,8", "26.5", false}, {"Mac15,9", "26.5", false}, {"Mac15,10", "26.5", false}, {"Mac15,11", "26.5", false},
		{"Mac14,5", "26.5", false}, {"Mac14,6", "26.5", false}, {"MacBookPro18,2", "26.5", false}, {"MacBookPro18,4", "26.5", false},
		{"MacBookPro16,4", "26.5", false},
		{"Mac18,1", "26.5", false}, {"Mac18,1", "27.3.1", false},
		{"Mac17,10", "26.5", false}, {"Mac17,11", "26.5", false}, {"Mac17,12", "26.5", false}, {"Mac17,13", "26.5", false},
		{"Mac15,13", "15.7", false}, {"Mac15,13", "26.6.2", false}, {"Mac15,13", "26.5", true},
		{"Mac14,10", "26.5", true}, {"MacBookPro16,1", "26.5", true}, {"MacBookPro18,1", "27.2", false},
		{"MacBookPro18,1\r\nInjected: true", "26.5", false},
		{"MacBookPro18,1", "99.9", false},
	} {
		d := DefDeviceSettings()
		d.Model, d.OsVersion = tc.model, tc.version
		if (d.validate() == nil) != tc.valid {
			t.Fatal("wrong compatibility decision", tc)
		}
	}
	wantMeta := map[string]struct{ darwin, cfNetwork, webKit string }{
		"26.5": {"25.5.0", "3860.600.21", "1624.2.5.11.4"},
	}
	for _, v := range versions {
		if v.Darwin == "" || v.CfNetwork == "" || v.WebKit == "" {
			t.Fatalf("version %s has empty platform metadata: %+v", v.Version, v)
		}
		if want, ok := wantMeta[v.Version]; ok {
			if v.Darwin != want.darwin || v.CfNetwork != want.cfNetwork || v.WebKit != want.webKit {
				t.Fatalf("version %s metadata = %+v, want %+v", v.Version, v, want)
			}
			delete(wantMeta, v.Version)
		}
		d := DefDeviceSettings()
		d.Model, d.OsVersion = "MacBookPro18,1", v.Version
		p, err := d.platform()
		if err != nil {
			t.Fatalf("platform(%s): %v", v.Version, err)
		}
		if err := p.Validate(); err != nil {
			t.Fatalf("platform(%s).Validate(): %v", v.Version, err)
		}
		if p.Darwin != v.Darwin || p.DarwinVersion() != v.Darwin || p.CfNetwork != v.CfNetwork || p.WebKit != v.WebKit {
			t.Fatalf("platform(%s) = %+v, want %+v", v.Version, p, v)
		}
	}
	if len(wantMeta) != 0 {
		t.Fatalf("missing regression macOS versions: %v", wantMeta)
	}
	if DeviceModelName("Mac17,8") != "MacBook Pro (16″, M5 Pro, 2026)" || DeviceModelName("Mac17,5") != "MacBook Neo (13″, A18 Pro, 2026)" || DeviceModelName("Mac16,13") != "MacBook Air (15″, M4, 2025)" || DeviceModelName("Mac17,7") != "Mac17,7" {
		t.Fatalf("unexpected model display names: %q / %q / %q / %q", DeviceModelName("Mac17,8"), DeviceModelName("Mac17,5"), DeviceModelName("Mac16,13"), DeviceModelName("Mac17,7"))
	}
	models[0].Name = "changed"
	versions[0].Build = "changed"
	versions[0].Darwin = "changed"
	versions[0].CfNetwork = "changed"
	versions[0].WebKit = "changed"
	if strings.Contains(DeviceModels()[0].Name, "changed") || MacOsVersions()[0].Build == "changed" || MacOsVersions()[0].Darwin == "changed" || MacOsVersions()[0].CfNetwork == "changed" || MacOsVersions()[0].WebKit == "changed" {
		t.Fatal("caller mutated shared catalog")
	}
}

func TestInitialDeviceSettingsMatchesManualCatalog(t *testing.T) {
	base := DefDeviceSettings()
	base.Model, base.OsVersion = "", ""
	type pair struct{ model, version string }
	autoSet := map[pair]bool{}
	for _, c := range compatibleDeviceSettings(base) {
		if !ValidDeviceSettings(c) {
			t.Fatalf("compatibleDeviceSettings produced invalid settings: %+v", c)
		}
		autoSet[pair{c.Model, c.OsVersion}] = true
	}
	manualSet := map[pair]bool{}
	for _, m := range DeviceModels() {
		for _, v := range MacOsVersions() {
			d := base
			d.Model, d.OsVersion = m.Id, v.Version
			if ValidDeviceSettings(d) {
				manualSet[pair{m.Id, v.Version}] = true
			}
		}
	}
	if len(autoSet) != len(manualSet) {
		t.Fatalf("auto candidate count = %d, manual valid count = %d", len(autoSet), len(manualSet))
	}
	for p := range manualSet {
		if !autoSet[p] {
			t.Fatalf("manual pair missing from auto-generation: %+v", p)
		}
	}
	for range 20 {
		picked, err := initialDeviceSettings(base)
		if err != nil || !autoSet[pair{picked.Model, picked.OsVersion}] {
			t.Fatalf("initialDeviceSettings picked %+v, err=%v", picked, err)
		}
	}
}
