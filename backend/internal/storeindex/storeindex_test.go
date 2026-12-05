package storeindex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"
)

func TestEncodeDecodeYamlRoundTripAndInvariants(t *testing.T) {
	iconA, pngA := makeTestIcon(t, color.NRGBA{R: 0x10, G: 0x80, B: 0xf0, A: 0xff})
	iconB, pngB := makeTestIcon(t, color.NRGBA{R: 0xe0, G: 0x30, B: 0x40, A: 0xff})

	iconsZip, iconsFile, err := BuildIconsZip(
		map[string][]byte{
			iconA: pngA,
			iconB: pngB,
		},
		[]string{iconA, iconB},
	)
	if err != nil {
		t.Fatal(err)
	}
	iconsFile.Path = "2026-12-04-001/" + IconsArchiveFilename

	idx := Index{
		Version: FormatVersion,
		Store: StoreMeta{
			Id:          DefStoreId,
			Name:        DefStoreName,
			Description: DefStoreDescription,
			Homepage:    DefStoreHomepage,
			FilesUrl:    DefStoreFilesUrl,
		},
		ReleaseId: "2026-12-04-001",
		Icons:     &iconsFile,
		Tags: []Tag{
			{
				Id:      NewTagId(),
				Name:    "Alpha Bank",
				Color:   TagColorAmber,
				Weight:  50,
				Aliases: []string{"Alpha", "AB"},
			},
		},
		Apps: []App{
			{
				BundleId:   "ru.alpha.clone",
				AppId:      647_812_345,
				Name:       "Alpha Clone",
				ArtistName: "Clone LLC",
				Icon:       iconB,
				Versions: []Version{
					{
						Version: "15.2.0",
						Build:   "1502",
						MinOs:   "15.0",
						CdHash:  repeatHex("aa", cdHashHexLen),
						File: AssetFile{
							Path:   "2026-12-04-001/ru.alpha.clone-15.2.0-1502-bbbbbbbb.ipa",
							Size:   12_345_678,
							Sha256: repeatHex("bb", sha256HexLen),
						},
					},
					{
						Version: "15.10.0",
						Build:   "1510",
						MinOs:   "15.0",
						CdHash:  repeatHex("cc", cdHashHexLen),
						File: AssetFile{
							Path:   "2026-12-04-001/ru.alpha.clone-15.10.0-1510-dddddddd.ipa",
							Size:   12_345_999,
							Sha256: repeatHex("dd", sha256HexLen),
						},
					},
				},
			},
			{
				BundleId: "com.example.alpha",
				Name:     "Alpha App",
				Icon:     iconA,
				Versions: []Version{
					{
						Version: "1.10",
						Build:   "0123",
						MinOs:   "15.0",
						CdHash:  repeatHex("11", cdHashHexLen),
						File: AssetFile{
							Path:   "2026-12-04-001/com.example.alpha-1.10-0123-22222222.ipa",
							Size:   84_934_656,
							Sha256: repeatHex("22", sha256HexLen),
						},
					},
				},
			},
		},
	}

	idx.Apps[0].Tags = []string{idx.Tags[0].Id}
	idx.Apps[0].Aliases = []string{"Alpha Clone Alt"}
	idx.Apps[1].Tags = []string{idx.Tags[0].Id}

	zip1, yaml1, err := BuildIndexZip(idx)
	if err != nil {
		t.Fatal(err)
	}
	zip2, yaml2, err := BuildIndexZip(idx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(yaml1, yaml2) {
		t.Fatal("EncodeYaml is not byte-deterministic")
	}
	if !bytes.Equal(zip1, zip2) {
		t.Fatal("BuildIndexZip is not byte-deterministic")
	}

	yamlText := string(yaml1)
	for _, quoted := range []string{`version: "1.10"`, `build: "0123"`, `minOs: "15.0"`} {
		if !strings.Contains(yamlText, quoted) {
			t.Fatalf("expected quoted scalar %s in:\n%s", quoted, yamlText)
		}
	}

	decoded, err := ReadIndexZip(zip1)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Apps[0].BundleId != "com.example.alpha" || decoded.Apps[1].BundleId != "ru.alpha.clone" {
		t.Fatalf("apps not sorted by bundleId: %+v", decoded.Apps)
	}
	if decoded.Apps[1].Versions[0].Version != "15.10.0" {
		t.Fatalf("expected natural sort 15.10.0 before 15.2.0, got %+v", decoded.Apps[1].Versions)
	}
	if len(decoded.Tags) != 1 || !ValidTagId(decoded.Tags[0].Id) || decoded.Tags[0].Color != TagColorAmber || decoded.Tags[0].Weight != 50 {
		t.Fatalf("expected valid UUIDv4 tag with amber color and weight 50 after round-trip, got %+v", decoded.Tags)
	}
	if len(decoded.Apps[0].Tags) != 1 || decoded.Apps[0].Tags[0] != decoded.Tags[0].Id {
		t.Fatalf("expected tag attached to com.example.alpha, got %+v", decoded.Apps[0].Tags)
	}
	if len(decoded.Apps[1].Aliases) != 1 || decoded.Apps[1].Aliases[0] != "Alpha Clone Alt" {
		t.Fatalf("expected app aliases preserved on ru.alpha.clone, got %+v", decoded.Apps[1].Aliases)
	}
	if _, foundIdx, ok := FindApp(decoded, "ru.alpha.clone"); !ok || foundIdx != 1 {
		t.Fatalf("FindApp failed: ok=%v idx=%d", ok, foundIdx)
	}

	unpackedIcons, err := ReadIconsZip(iconsZip)
	if err != nil {
		t.Fatal(err)
	}
	if len(unpackedIcons) != 2 || !bytes.Equal(unpackedIcons[iconA], pngA) {
		t.Fatalf("icons.zip round-trip mismatch: len=%d", len(unpackedIcons))
	}
}

func TestDecodeYamlForwardCompatAndErrors(t *testing.T) {
	tagId := NewTagId()
	rawV1 := []byte(`version: 1
futureTopField: "ignored"
store:
  id: "hyperion-cs/appleseum-store"
  name: "Appleseum Store"
  filesUrl: "https://example.invalid/releases"
  futureStoreField: 42
releaseId: "2026-12-04-001"
tags:
  - id: "` + tagId + `"
    name: "Future Color Tag"
    color: "neon-cyan"
    aliases: ["Legacy"]
apps:
  - bundleId: "com.example.one"
    name: "One"
    tags: ["` + tagId + `"]
    aliases: ["Uno"]
    futureAppField: true
    versions:
      - version: "1.0"
        build: "1"
        minimumOs: "14.0"
        cdHash: "` + repeatHex("ab", cdHashHexLen) + `"
        futureVerField: ["a", "b"]
        file:
          path: "2026-12-04-001/com.example.one-1.0-1-cdcdcdcd.ipa"
          size: 1024
          sha256: "` + repeatHex("cd", sha256HexLen) + `"
`)
	legacyIdx, err := DecodeYaml(rawV1)
	if err != nil {
		t.Fatalf("expected unknown fields, future tag color, and legacy minimumOs in v1 to decode cleanly, got: %v", err)
	}
	if len(legacyIdx.Apps[0].Versions) != 1 || legacyIdx.Apps[0].Versions[0].MinOs != "14.0" {
		t.Fatalf("expected legacy minimumOs migrated to MinOs, got %+v", legacyIdx.Apps[0].Versions)
	}
	if len(legacyIdx.Tags) != 1 || legacyIdx.Tags[0].Color != "neon-cyan" {
		t.Fatalf("expected forward-compatible tag color preserved, got %+v", legacyIdx.Tags)
	}
	if NormalizeTagColor(legacyIdx.Tags[0].Color) != TagColorBlue {
		t.Fatalf("expected unknown tag color to normalize to blue, got %q", NormalizeTagColor(legacyIdx.Tags[0].Color))
	}

	rawV2 := bytes.Replace(rawV1, []byte("version: 1"), []byte("version: 2"), 1)
	if _, err := DecodeYaml(rawV2); err == nil {
		t.Fatal("expected unsupported version 2 to fail")
	}

	// Unknown tag reference on app must fail Validate.
	badRef := legacyIdx.Clone()
	badRef.Apps[0].Tags = []string{NewTagId()}
	if err := Validate(badRef); err == nil {
		t.Fatal("expected Validate to fail for unknown app tag reference")
	}
}

func TestIconsZipDropsOrphansAndDeterministic(t *testing.T) {
	iconUsed, pngUsed := makeTestIcon(t, color.NRGBA{R: 0x20, G: 0x40, B: 0x60, A: 0xff})
	iconOrphan, pngOrphan := makeTestIcon(t, color.NRGBA{R: 0x99, G: 0x11, B: 0x22, A: 0xff})

	zip1, af1, err := BuildIconsZip(
		map[string][]byte{
			iconUsed:   pngUsed,
			iconOrphan: pngOrphan,
		},
		[]string{iconUsed, iconUsed},
	)
	if err != nil {
		t.Fatal(err)
	}
	zip2, af2, err := BuildIconsZip(
		map[string][]byte{iconUsed: pngUsed},
		[]string{iconUsed},
	)
	if err != nil {
		t.Fatal(err)
	}
	if af1.Sha256 != af2.Sha256 || !bytes.Equal(zip1, zip2) {
		t.Fatal("expected orphan removal and deterministic icons.zip output")
	}
	unpacked, err := ReadIconsZip(zip1)
	if err != nil {
		t.Fatal(err)
	}
	if len(unpacked) != 1 || unpacked[iconUsed] == nil {
		t.Fatalf("expected only used icon, got %v", unpacked)
	}

	emptyZip, emptyFile, err := BuildIconsZip(map[string][]byte{iconUsed: pngUsed}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(emptyZip) != 0 || emptyFile.Size != 0 || emptyFile.Sha256 != "" {
		t.Fatalf("expected empty icons output, got zip=%d file=%+v", len(emptyZip), emptyFile)
	}
}

func TestReleaseOpsDedupUpsertRemoveAndGroups(t *testing.T) {
	now := time.Date(2_026, time.December, 4, 15, 0, 0, 0, time.UTC)
	if got := NextReleaseId(now, nil); got != "2026-12-04-001" {
		t.Fatalf("NextReleaseId empty = %q", got)
	}
	if got := NextReleaseId(now, []string{"2026-12-03-004", "2026-12-04-001", "2026-12-04-003"}); got != "2026-12-04-004" {
		t.Fatalf("NextReleaseId seq = %q", got)
	}
	if got := CanonicalAssetName("com.example app", "1.2 (beta)", "10/2", "abcdef0123456789"); got != "com.example.app-1.2.beta-10.2-abcdef01.ipa" {
		t.Fatalf("CanonicalAssetName = %q", got)
	}
	if got := CanonicalAssetName("ru.rshb.dbo", "22.10.2", "22.10.2", "ef91c40a54319223"); got != "ru.rshb.dbo-22.10.2-ef91c40a.ipa" {
		t.Fatalf("CanonicalAssetName same version/build = %q", got)
	}
	if got := CanonicalAssetName("ru.rshb.dbo", "22.10.2", "", "ef91c40a54319223"); got != "ru.rshb.dbo-22.10.2-ef91c40a.ipa" {
		t.Fatalf("CanonicalAssetName empty build = %q", got)
	}

	idx := Index{
		Version: FormatVersion,
		Store: StoreMeta{
			Id:       DefStoreId,
			Name:     DefStoreName,
			FilesUrl: DefStoreFilesUrl,
		},
		ReleaseId: "2026-12-03-001",
		Icons: &AssetFile{
			Path:   "2026-12-03-001/icons.zip",
			Size:   100,
			Sha256: repeatHex("11", sha256HexLen),
		},
		Apps: []App{},
	}

	v2 := Version{
		Version: "2.0",
		Build:   "20",
		CdHash:  repeatHex("a2", cdHashHexLen),
		File: AssetFile{
			Path:   "2026-12-03-001/com.example.app-2.0-20-22222222.ipa",
			Size:   2_000,
			Sha256: repeatHex("22", sha256HexLen),
		},
	}
	v1 := Version{
		Version: "1.0",
		Build:   "10",
		CdHash:  repeatHex("a1", cdHashHexLen),
		File: AssetFile{
			Path:   "2026-12-01-001/com.example.app-1.0-10-11111111.ipa",
			Size:   1_000,
			Sha256: repeatHex("11", sha256HexLen),
		},
	}

	UpsertVersion(&idx, App{BundleId: "com.example.app", Name: "New Name", AppId: 200, ArtistName: "New Dev"}, v2)
	// Adding older version later must NOT overwrite newer app-level Name/AppId.
	UpsertVersion(&idx, App{BundleId: "com.example.app", Name: "Old Name", AppId: 100}, v1)
	if idx.Apps[0].Name != "New Name" || idx.Apps[0].AppId != 200 || idx.Apps[0].Versions[0].Version != "2.0" {
		t.Fatalf("unexpected UpsertVersion state: %+v", idx.Apps[0])
	}

	// RetagDraft updates draft releaseId & draft-local paths, keeping older published paths intact.
	RetagDraft(&idx, "2026-12-03-001", "2026-12-04-001")
	if idx.ReleaseId != "2026-12-04-001" || idx.Icons.Path != "2026-12-04-001/icons.zip" {
		t.Fatalf("RetagDraft failed on root/icons: %+v", idx)
	}
	if idx.Apps[0].Versions[0].File.Path != "2026-12-04-001/com.example.app-2.0-20-22222222.ipa" {
		t.Fatalf("RetagDraft did not retag draft version path: %s", idx.Apps[0].Versions[0].File.Path)
	}
	if idx.Apps[0].Versions[1].File.Path != "2026-12-01-001/com.example.app-1.0-10-11111111.ipa" {
		t.Fatalf("RetagDraft touched published version path: %s", idx.Apps[0].Versions[1].File.Path)
	}

	// Deduplication checks.
	var dupErr *DuplicateError
	if err := CheckDuplicate(idx, "com.example.app", "2.0", "20", v2.CdHash, false); !errors.As(err, &dupErr) || dupErr.Kind != DuplicateCdHash {
		t.Fatalf("expected DuplicateCdHash, got %v", err)
	}
	if err := CheckDuplicate(idx, "com.example.app", "2.0", "20", v2.CdHash, true); err == nil {
		t.Fatal("expected cdHash duplicate to stay rejected even with allowSameVersion=true")
	}
	if err := CheckDuplicate(idx, "com.example.app", "2.0", "20", repeatHex("ff", cdHashHexLen), false); !errors.As(err, &dupErr) || dupErr.Kind != DuplicateVersion {
		t.Fatalf("expected DuplicateVersion, got %v", err)
	}
	if err := CheckDuplicate(idx, "com.example.app", "2.0", "20", repeatHex("ff", cdHashHexLen), true); err != nil {
		t.Fatalf("expected allowSameVersion=true to permit different cdHash, got %v", err)
	}

	// Tags, weights, colors, app private aliases, manual app name edits, and preserving metadata on UpsertVersion/RemoveVersion.
	tag1, err := SaveTag(&idx, "", "Example", TagColorPurple, 5, []string{"Ex"}, []string{"com.example.app"})
	if err != nil {
		t.Fatal(err)
	}
	if !ValidTagId(tag1.Id) || tag1.Color != TagColorPurple || tag1.Weight != 5 {
		t.Fatalf("unexpected created tag: %+v", tag1)
	}
	tag2, err := SaveTag(&idx, "", "Banking", "", 20, nil, []string{"com.example.app"})
	if err != nil {
		t.Fatal(err)
	}
	if tag2.Color != TagColorBlue || tag2.Weight != 20 {
		t.Fatalf("expected empty color to default to blue and weight 20, got %+v", tag2)
	}

	UpsertVersion(&idx, App{BundleId: "com.example.other", Name: "Other"}, Version{
		Version: "1.0",
		Build:   "1",
		CdHash:  repeatHex("b1", cdHashHexLen),
		File: AssetFile{
			Path:   "2026-12-04-001/com.example.other-1.0-1-33333333.ipa",
			Size:   1_500,
			Sha256: repeatHex("33", sha256HexLen),
		},
	})

	// UpdateAppMeta updates manual app name, multiple public tags (sorted higher weight first), and private aliases.
	if err := UpdateAppMeta(&idx, "com.example.app", "Renamed Example", []string{tag1.Id, tag2.Id}, []string{"PrivAlias"}); err != nil {
		t.Fatal(err)
	}
	// Adding a newer version preserves existing tags & private aliases.
	UpsertVersion(&idx, App{BundleId: "com.example.app", Name: "From IPA"}, Version{
		Version: "3.0",
		Build:   "30",
		CdHash:  repeatHex("a3", cdHashHexLen),
		File: AssetFile{
			Path:   "2026-12-04-001/com.example.app-3.0-30-44444444.ipa",
			Size:   3_000,
			Sha256: repeatHex("44", sha256HexLen),
		},
	})
	app, _, _ := FindApp(idx, "com.example.app")
	if len(app.Tags) != 2 || app.Tags[0] != tag2.Id || len(app.Aliases) != 1 || app.Aliases[0] != "PrivAlias" {
		t.Fatalf("expected UpsertVersion to preserve weight-sorted tags & aliases, got %+v", app)
	}

	// Sync membership via SaveTag (rename tag1 and move membership to com.example.other) and DeleteTag.
	if _, err := SaveTag(&idx, tag1.Id, "Example Renamed", TagColorGreen, 100, []string{"Ex", "Ex2"}, []string{"com.example.other"}); err != nil {
		t.Fatal(err)
	}
	app, _, _ = FindApp(idx, "com.example.app")
	otherApp, _, _ := FindApp(idx, "com.example.other")
	if len(app.Tags) != 1 || app.Tags[0] != tag2.Id {
		t.Fatalf("expected SaveTag membership removal on com.example.app, got %+v", app.Tags)
	}
	if len(otherApp.Tags) != 1 || otherApp.Tags[0] != tag1.Id {
		t.Fatalf("expected SaveTag membership attachment on com.example.other, got %+v", otherApp.Tags)
	}
	if _, err := DeleteTag(&idx, tag2.Id); err != nil {
		t.Fatal(err)
	}
	app, _, _ = FindApp(idx, "com.example.app")
	if len(app.Tags) != 0 {
		t.Fatalf("expected DeleteTag to strip tag2 from com.example.app, got %+v", app.Tags)
	}

	// Remove all versions of com.example.app -> cleanly removes app without affecting other tags.
	RemoveVersion(&idx, "com.example.app", repeatHex("a3", cdHashHexLen), nil)
	if _, ok := RemoveVersion(&idx, "com.example.app", v2.CdHash, func(v Version) *App {
		return &App{Name: "Old Name", AppId: 100}
	}); !ok {
		t.Fatal("expected RemoveVersion v2 to succeed")
	}
	app, _, _ = FindApp(idx, "com.example.app")
	if app.Name != "Old Name" || app.AppId != 100 {
		t.Fatalf("expected metadata refreshed from v1, got %+v", app)
	}
	RemoveVersion(&idx, "com.example.app", v1.CdHash, nil)
	if _, _, found := FindApp(idx, "com.example.app"); found {
		t.Fatal("expected com.example.app removed after last version")
	}

	sums := string(FormatChecksums(map[string]string{
		"index.zip": repeatHex("aa", sha256HexLen),
		"app.ipa":   repeatHex("bb", sha256HexLen),
	}))
	if !strings.HasPrefix(sums, repeatHex("bb", sha256HexLen)+"  app.ipa\n") {
		t.Fatalf("unexpected SHA256SUMS:\n%s", sums)
	}
	notes := FormatReleaseNotes(idx, ReleaseDiff{
		Added: []VersionRef{
			{BundleId: "ru.autoins.rsa", Version: "2.6", Build: "2088"},
			{BundleId: "com.example.other", Version: "1.0", Build: "1"},
			{BundleId: "com.example.plain", Version: "3.0", Build: "3.0"},
			{BundleId: "ru.autoins.rsa", Version: "2.4.4", Build: "1535"},
		},
		Removed:     []VersionRef{{BundleId: "com.example.app", Version: "2.0", Build: "20"}},
		TagsUpdated: []string{"Example Renamed"},
		AppsUpdated: []string{"com.example.other"},
	})
	for _, want := range []string{
		"Release `2026-12-04-001` — 1 app (1 version total).",
		"### Added",
		"- [Example Renamed]: `com.example.other` v1.0 (`1`)",
		"- `com.example.plain` v3.0\n",
		"- `ru.autoins.rsa` v2.4.4 (`1535`); v2.6 (`2088`)\n",
		"### Removed",
		"- `com.example.app` v2.0 (`20`)",
		"### Tags updated",
		"- Example Renamed",
		"### Apps updated",
		"- `com.example.other`",
	} {
		if !strings.Contains(notes, want) {
			t.Fatalf("missing %q in release notes:\n%s", want, notes)
		}
	}
	if strings.Count(notes, "`ru.autoins.rsa`") != 1 {
		t.Fatalf("expected single line for ru.autoins.rsa:\n%s", notes)
	}
}

func TestReleasedAtRoundTripNormalizationAndValidation(t *testing.T) {
	idx := Index{
		Version: FormatVersion,
		Store: StoreMeta{
			Id:       DefStoreId,
			Name:     DefStoreName,
			FilesUrl: DefStoreFilesUrl,
		},
		ReleaseId: "2026-12-05-001",
		Apps: []App{
			{
				BundleId: "com.example.dates",
				Name:     "Dates App",
				Versions: []Version{
					{
						Version:    "2.0",
						Build:      "200",
						ReleasedAt: "2024-11-18T17:25:00+03:00",
						CdHash:     repeatHex("d2", cdHashHexLen),
						File: AssetFile{
							Path:   "2026-12-05-001/dates-2.0.ipa",
							Size:   2_048,
							Sha256: repeatHex("b2", sha256HexLen),
						},
					},
					{
						Version: "1.0",
						Build:   "100",
						CdHash:  repeatHex("d1", cdHashHexLen),
						File: AssetFile{
							Path:   "2026-12-05-001/dates-1.0.ipa",
							Size:   1_024,
							Sha256: repeatHex("b1", sha256HexLen),
						},
					},
				},
			},
		},
	}

	raw, err := EncodeYaml(idx)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `releasedAt: "2024-11-18T14:25:00Z"`) {
		t.Fatalf("expected normalized UTC releasedAt in YAML:\n%s", text)
	}
	if strings.Count(text, "releasedAt:") != 1 {
		t.Fatalf("expected empty releasedAt to be omitted:\n%s", text)
	}

	decoded, err := DecodeYaml(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := decoded.Apps[0].Versions[0].ReleasedAt; got != "2024-11-18T14:25:00Z" {
		t.Fatalf("decoded ReleasedAt = %q, want 2024-11-18T14:25:00Z", got)
	}
	if got := decoded.Apps[0].Versions[1].ReleasedAt; got != "" {
		t.Fatalf("expected empty ReleasedAt on v1.0, got %q", got)
	}

	invalid := idx
	invalid.Apps = append([]App(nil), idx.Apps...)
	invalid.Apps[0].Versions = []Version{idx.Apps[0].Versions[0]}
	invalid.Apps[0].Versions[0].ReleasedAt = "not-a-date"
	if err := Validate(invalid); err == nil {
		t.Fatal("expected Validate to fail for invalid releasedAt")
	}
}

func TestFormatReleaseNotesSorting(t *testing.T) {
	tagRshb := NewTagId()
	tagAlpha := NewTagId()
	tagBank := NewTagId()
	idx := Index{
		Version:   FormatVersion,
		ReleaseId: "2026-12-05-001",
		Tags: []Tag{
			{Id: tagRshb, Name: "РСХБ", Weight: 100},
			{Id: tagAlpha, Name: "alpha"},
			{Id: tagBank, Name: "Банк", Weight: 10},
		},
		Apps: []App{
			{BundleId: "ru.rutube.main", Name: "Rutube", Versions: []Version{{Version: "46.6", Build: "46.6.8", CdHash: repeatHex("01", cdHashHexLen), File: AssetFile{Path: "p1", Size: 1, Sha256: repeatHex("11", sha256HexLen)}}}},
			{BundleId: "ru.ideast.GazpromAZS-iOS", Name: "Gazprom", Versions: []Version{{Version: "7.11.0", Build: "6", CdHash: repeatHex("02", cdHashHexLen), File: AssetFile{Path: "p2", Size: 1, Sha256: repeatHex("12", sha256HexLen)}}}},
			{BundleId: "ru.rshb.dbo", Name: "RSHB", Tags: []string{tagRshb, tagBank}, Versions: []Version{{Version: "22.10.2", Build: "22.10.2", CdHash: repeatHex("03", cdHashHexLen), File: AssetFile{Path: "p3", Size: 1, Sha256: repeatHex("13", sha256HexLen)}}}},
			{BundleId: "ru.autoins.rsa", Name: "Autoins", Tags: []string{tagRshb}, Versions: []Version{
				{Version: "2.4.4", Build: "1535", CdHash: repeatHex("04", cdHashHexLen), File: AssetFile{Path: "p4", Size: 1, Sha256: repeatHex("14", sha256HexLen)}},
				{Version: "2.6", Build: "2088", CdHash: repeatHex("05", cdHashHexLen), File: AssetFile{Path: "p5", Size: 1, Sha256: repeatHex("15", sha256HexLen)}},
			}},
			{BundleId: "com.zeta.app", Name: "Zeta", Tags: []string{tagAlpha}, Versions: []Version{{Version: "1.0", Build: "1", CdHash: repeatHex("06", cdHashHexLen), File: AssetFile{Path: "p6", Size: 1, Sha256: repeatHex("16", sha256HexLen)}}}},
		},
	}

	notes := FormatReleaseNotes(idx, ReleaseDiff{
		Added: []VersionRef{
			{BundleId: "ru.rutube.main", Version: "46.6", Build: "46.6.8"},
			{BundleId: "ru.rshb.dbo", Version: "22.10.2", Build: "22.10.2"},
			{BundleId: "ru.ideast.GazpromAZS-iOS", Version: "7.11.0", Build: "6"},
			{BundleId: "ru.autoins.rsa", Version: "2.6", Build: "2088"},
			{BundleId: "ru.autoins.rsa", Version: "2.4.4", Build: "1535"},
			{BundleId: "com.zeta.app", Version: "1.0", Build: "1"},
		},
		TagsUpdated: []string{"РСХБ", "alpha"},
	})

	want := "Release `2026-12-05-001` — 5 apps (6 versions total).\n" +
		"\n### Added\n" +
		"- [alpha]: `com.zeta.app` v1.0 (`1`)\n" +
		"- [РСХБ]: `ru.autoins.rsa` v2.4.4 (`1535`); v2.6 (`2088`)\n" +
		"- [РСХБ, Банк]: `ru.rshb.dbo` v22.10.2\n" +
		"- `ru.ideast.GazpromAZS-iOS` v7.11.0 (`6`)\n" +
		"- `ru.rutube.main` v46.6 (`46.6.8`)\n" +
		"\n### Tags updated\n" +
		"- alpha\n" +
		"- РСХБ\n"
	if notes != want {
		t.Fatalf("unexpected release notes order:\ngot:\n%s\nwant:\n%s", notes, want)
	}
}

func makeTestIcon(t *testing.T, fill color.NRGBA) (string, []byte) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			img.SetNRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	name, out, err := NormalizeIcon(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(out)
	if name != hex.EncodeToString(sum[:])[:iconHashHexLen]+".png" {
		t.Fatalf("unexpected normalized icon name %q", name)
	}
	return name, out
}

func repeatHex(chunk string, totalLen int) string {
	return strings.Repeat(chunk, totalLen/len(chunk))
}
