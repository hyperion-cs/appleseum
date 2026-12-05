package integration_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"strings"
	"testing"

	"appleseum/backend/internal/wire"
	"howett.net/plist"
)

func TestPackageDetailsEndpoint(t *testing.T) {
	dir := t.TempDir()
	h := launch(t, dir, nil)
	defer func() { h.close() }()

	// Build an encrypted self-signed/ad-hoc IPA with a synthetic zero-sign SINF.
	raw := detailsFixtureIpa(t, "com.example.details", "Details App")
	id := doImport(t, h.client, importRequest(t, h.http.URL, h.csrf, "details.ipa", raw), 201)

	var details wire.PackageDetails
	h.request(t, "GET", "/api/library/details/"+id, nil, 200, &details)
	if details.Id != id || details.Bundle != "com.example.details" || details.Name != "Details App" || details.Source != wire.PackageSourceImport {
		t.Fatalf("unexpected package identity in details: %+v", details)
	}
	if details.CodeSign.Status != wire.CodeSignSelfSigned || details.CodeSign.Integrity != wire.CodeSignIntegrityValid || !details.FairPlay.Encrypted {
		t.Fatalf("unexpected codeSign/encryption in details: %+v %+v", details.CodeSign, details.FairPlay)
	}
	if details.FairPlay.Sinf != wire.SinfSynthetic || details.FairPlay.Metadata != wire.MetadataAccount || details.FairPlay.Privacy != wire.FilePrivacyAccountData {
		t.Fatalf("unexpected FairPlay state: %+v", details.FairPlay)
	}
	if !strings.Contains(details.FairPlay.AccountHint, "user@example.test") || !strings.Contains(details.FairPlay.AccountHint, "0x55667788") {
		t.Fatalf("unexpected AccountHint: %q", details.FairPlay.AccountHint)
	}
	if len(details.Sinfs) != 1 || !details.Sinfs[0].SignZero || details.Sinfs[0].Format != "game" {
		t.Fatalf("unexpected parsed SINF tree: %+v", details.Sinfs)
	}

	// Tamper executable byte and verify Integrity reports executable_mismatch while preserving status.
	tamperedRaw := detailsFixtureIpaTampered(t, "com.example.details", "Details App")
	tamperedId := doImport(t, h.client, importRequest(t, h.http.URL, h.csrf, "tampered.ipa", tamperedRaw), 201)
	var tamperedDetails wire.PackageDetails
	h.request(t, "GET", "/api/library/details/"+tamperedId, nil, 200, &tamperedDetails)
	if tamperedDetails.CodeSign.Status != wire.CodeSignSelfSigned || tamperedDetails.CodeSign.Integrity != wire.CodeSignIntegrityExecutableMismatch {
		t.Fatalf("expected executable_mismatch on tampered binary: %+v", tamperedDetails.CodeSign)
	}

	h.request(t, "GET", "/api/library/details/not-a-uuid", nil, 404, nil)
	h.request(t, "GET", "/api/library/details/01900000-0000-7000-8000-000000000099", nil, 404, nil)
}

func detailsFixtureIpa(t *testing.T, bundle, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeEntry := func(path string, body []byte) {
		w, err := zw.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}

	infoBytes, err := plist.Marshal(map[string]string{
		"CFBundleIdentifier":         bundle,
		"CFBundleVersion":            "10",
		"CFBundleShortVersionString": "1.2",
		"MinimumOSVersion":           "16.0",
		"CFBundleExecutable":         "MainExec",
		"CFBundleDisplayName":        name,
	}, plist.BinaryFormat)
	if err != nil {
		t.Fatal(err)
	}
	writeEntry("Payload/Test.app/Info.plist", infoBytes)
	writeEntry("Payload/Test.app/MainExec", adHocEncryptedMacho(bundle))
	writeEntry("Payload/Test.app/SC_Info/MainExec.sinf", syntheticZeroSignSinf())
	writeEntry("iTunesMetadata.plist", []byte(`<plist><dict><key>appleId</key><string>user@example.test</string></dict></plist>`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func adHocEncryptedMacho(ident string) []byte {
	const pageSize = 4_096
	const sigOffset = 4_096
	identBytes := append([]byte(ident), 0)
	hashOff := 48 + len(identBytes)
	cd := make([]byte, hashOff+32)
	binary.BigEndian.PutUint32(cd[0:4], 0xfade0c02)
	binary.BigEndian.PutUint32(cd[4:8], uint32(len(cd)))
	binary.BigEndian.PutUint32(cd[8:12], 0x20100)
	binary.BigEndian.PutUint32(cd[16:20], uint32(hashOff))
	binary.BigEndian.PutUint32(cd[20:24], 48)
	binary.BigEndian.PutUint32(cd[28:32], 1)
	binary.BigEndian.PutUint32(cd[32:36], sigOffset)
	cd[36] = 32
	cd[37] = 2
	cd[39] = 12
	copy(cd[48:], identBytes)

	cmsWrap := []byte{0xfa, 0xde, 0x0b, 0x01, 0, 0, 0, 8}
	off0 := uint32(12 + 16)
	off1 := off0 + uint32(len(cd))
	superBlob := make([]byte, int(off1)+len(cmsWrap))
	binary.BigEndian.PutUint32(superBlob[0:4], 0xfade0cc0)
	binary.BigEndian.PutUint32(superBlob[4:8], uint32(len(superBlob)))
	binary.BigEndian.PutUint32(superBlob[8:12], 2)
	binary.BigEndian.PutUint32(superBlob[12:16], 0)
	binary.BigEndian.PutUint32(superBlob[16:20], off0)
	binary.BigEndian.PutUint32(superBlob[20:24], 0x10000)
	binary.BigEndian.PutUint32(superBlob[24:28], off1)

	encCmd := make([]byte, 24)
	binary.LittleEndian.PutUint32(encCmd[0:4], 0x2c)
	binary.LittleEndian.PutUint32(encCmd[4:8], 24)
	binary.LittleEndian.PutUint32(encCmd[16:20], 1)
	sigCmd := make([]byte, 16)
	binary.LittleEndian.PutUint32(sigCmd[0:4], 0x1d)
	binary.LittleEndian.PutUint32(sigCmd[4:8], 16)
	binary.LittleEndian.PutUint32(sigCmd[8:12], sigOffset)
	binary.LittleEndian.PutUint32(sigCmd[12:16], uint32(len(superBlob)))

	hdr := make([]byte, 32)
	binary.LittleEndian.PutUint32(hdr[0:4], 0xfeedfacf)
	binary.LittleEndian.PutUint32(hdr[16:20], 2)
	binary.LittleEndian.PutUint32(hdr[20:24], 40)

	page0 := make([]byte, pageSize)
	copy(page0[0:], hdr)
	copy(page0[32:], encCmd)
	copy(page0[32+24:], sigCmd)
	sum := sha256.Sum256(page0)
	copy(cd[hashOff:], sum[:])
	copy(superBlob[off0:], cd)
	copy(superBlob[off1:], cmsWrap)
	return append(page0, superBlob...)
}

func detailsFixtureIpaTampered(t *testing.T, bundle, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeEntry := func(path string, body []byte) {
		w, err := zw.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	infoBytes, err := plist.Marshal(map[string]string{
		"CFBundleIdentifier":         bundle,
		"CFBundleVersion":            "10",
		"CFBundleShortVersionString": "1.2",
		"MinimumOSVersion":           "16.0",
		"CFBundleExecutable":         "MainExec",
		"CFBundleDisplayName":        name,
	}, plist.BinaryFormat)
	if err != nil {
		t.Fatal(err)
	}
	macho := adHocEncryptedMacho(bundle)
	macho[100] ^= 0xff
	writeEntry("Payload/Test.app/Info.plist", infoBytes)
	writeEntry("Payload/Test.app/MainExec", macho)
	writeEntry("Payload/Test.app/SC_Info/MainExec.sinf", syntheticZeroSignSinf())
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func syntheticZeroSignSinf() []byte {
	box := func(tag string, data []byte) []byte {
		out := binary.BigEndian.AppendUint32(nil, uint32(8+len(data)))
		out = append(out, tag...)
		return append(out, data...)
	}
	var righ [80]byte
	for i, tag := range []string{"veID", "plat", "aver", "tran", "sing", "song", "tool", "medi", "mode", "hi32"} {
		copy(righ[i*8:], tag)
	}
	var name [256]byte
	copy(name[:], "Appleseum")
	var schi []byte
	schi = append(schi, box("user", []byte{0x55, 0x66, 0x77, 0x88})...)
	schi = append(schi, box("key ", []byte{0, 0, 0, 5})...)
	schi = append(schi, box("iviv", make([]byte, 16))...)
	schi = append(schi, box("righ", righ[:])...)
	schi = append(schi, box("name", name[:])...)
	schi = append(schi, box("priv", make([]byte, 440))...)
	var outer []byte
	outer = append(outer, box("frma", []byte("game"))...)
	outer = append(outer, box("schm", []byte{0, 0, 0, 0, 'i', 't', 'u', 'n', 0, 0, 0, 0})...)
	outer = append(outer, box("schi", schi)...)
	outer = append(outer, box("sign", make([]byte, 128))...)
	return box("sinf", outer)
}
