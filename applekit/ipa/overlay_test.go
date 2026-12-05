package ipa

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperion-cs/appleseum/applekit/internal/fairplay"
	"howett.net/plist"
)

func TestRepackIpaAndZeroCopyOverlayContiguous(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "app.ipa")

	var modelKey [16]byte
	copy(modelKey[:], "test-model-key16")
	var appKey [16]byte
	copy(appKey[:], "app-content-k16!")
	var innerIviv [16]byte
	copy(innerIviv[:], "inner-iviv-16by!")
	righ := make([]byte, 80)
	copy(righ[0:4], "tran")
	binary.BigEndian.PutUint32(righ[4:8], 0x12345678)
	copy(righ[8:12], "hi32")
	binary.BigEndian.PutUint32(righ[12:16], 0x00000002)

	sinfPath := "Payload/Demo.app/SC_Info/Demo.sinf"
	metaBytes, err := plist.Marshal(map[string]any{
		"itemId":     int64(123_456),
		"vendorId":   int64(789),
		"appleId":    "owner@example.com",
		"dsPersonId": "8589934593",
	}, plist.XMLFormat)
	if err != nil {
		t.Fatal(err)
	}

	writeTestArchive := func(metaFirst bool) {
		f, err := os.Create(srcPath)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		entries := []struct {
			name   string
			body   []byte
			method uint16
		}{
			{"Payload/Demo.app/Info.plist", []byte("<plist></plist>"), zip.Deflate},
			{"Payload/Demo.app/Demo", []byte("macho-binary-bytes"), zip.Store},
		}
		if metaFirst {
			entries = append([]struct {
				name   string
				body   []byte
				method uint16
			}{{"iTunesMetadata.plist", metaBytes, zip.Deflate}}, entries...)
		} else {
			entries = append(entries, struct {
				name   string
				body   []byte
				method uint16
			}{"iTunesMetadata.plist", metaBytes, zip.Deflate})
		}
		origSinf, err := fairplay.SynthesizeSinf(fairplay.SinfRecipe{
			InnerKey:  appKey,
			InnerIviv: innerIviv,
			Righ:      righ,
		}, 8_589_934_593, 1, 1, modelKey, "Owner")
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, struct {
			name   string
			body   []byte
			method uint16
		}{sinfPath, origSinf, zip.Store})

		for _, e := range entries {
			w, err := zw.CreateHeader(&zip.FileHeader{Name: e.name, Method: e.method})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	cleanRigh, err := fairplay.CleanRigh(righ, 0)
	if err != nil {
		t.Fatal(err)
	}
	manifestBytes, err := EncodePortableManifest([]PortableSinfRecipe{{
		SinfPath:  sinfPath,
		InnerKey:  appKey[:],
		InnerIviv: innerIviv[:],
		Righ:      cleanRigh,
	}})
	if err != nil {
		t.Fatal(err)
	}

	for _, metaFirst := range []bool{false, true} {
		const (
			targetDsid  uint64 = 0x00000003_aabbccdd
			targetUser  uint32 = 0xaabbccdd
			targetKeyId uint32 = 42
		)
		writeTestArchive(metaFirst)
		changed, err := RepackIpa(ctx, srcPath, srcPath, RepackOptions{
			RemoveSinfs:      true,
			CleanMetadata:    true,
			PortableManifest: manifestBytes,
			AllowInPlace:     true,
		})
		if err != nil || !changed {
			t.Fatalf("metaFirst=%v RepackIpa = (%v, %v)", metaFirst, changed, err)
		}

		// Verify portable manifest and absence of SINF & account keys.
		zr, err := zip.OpenReader(srcPath)
		if err != nil {
			t.Fatal(err)
		}
		if len(zr.File) == 0 || zr.File[len(zr.File)-1].Name != PortableManifestFilename {
			t.Fatalf("metaFirst=%v expected %s to be last entry", metaFirst, PortableManifestFilename)
		}
		for _, f := range zr.File {
			if f.Name == sinfPath {
				t.Fatalf("metaFirst=%v expected sinf removed", metaFirst)
			}
			if f.Name == "iTunesMetadata.plist" {
				rawMeta, err := readZipBytes(f, maxItunesMetadataBytes)
				if err != nil {
					t.Fatal(err)
				}
				meta := inspectItunesMetadata(rawMeta)
				if meta.privacy != MetadataCatalog || meta.accountHint != "" {
					t.Fatalf("metaFirst=%v expected clean metadata, got priv=%s hint=%q", metaFirst, meta.privacy, meta.accountHint)
				}
			}
		}
		zr.Close()

		// Synthesize target SINF & test OpenZipOverlay + random-chunk Seek/Read + StreamingZip contiguity.
		var targetModelKey [16]byte
		if _, err := rand.Read(targetModelKey[:]); err != nil {
			t.Fatal(err)
		}
		sinfs, err := SynthesizePortableSinfs(srcPath, targetDsid, targetUser, targetKeyId, targetModelKey)
		if err != nil {
			t.Fatal(err)
		}
		overlay, err := OpenZipOverlay(srcPath, []string{PortableManifestFilename}, []OverlayEntry{{
			Name: sinfPath,
			Body: sinfs[sinfPath],
		}})
		if err != nil {
			t.Fatalf("metaFirst=%v OpenZipOverlay failed: %v", metaFirst, err)
		}

		// Read in awkward unaligned chunks across prefixEnd and verify Seek.
		var virtualBuf bytes.Buffer
		chunk := make([]byte, 17)
		for {
			n, readErr := overlay.Read(chunk)
			if n > 0 {
				virtualBuf.Write(chunk[:n])
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				t.Fatal(readErr)
			}
		}
		if int64(virtualBuf.Len()) != overlay.Size() {
			t.Fatalf("overlay size mismatch: read %d want %d", virtualBuf.Len(), overlay.Size())
		}
		mid := overlay.prefixEnd - 5
		if mid > 0 {
			pos, err := overlay.Seek(mid, io.SeekStart)
			if err != nil || pos != mid {
				t.Fatalf("Seek(%d) = (%d, %v)", mid, pos, err)
			}
			span := make([]byte, 12)
			n, err := io.ReadFull(overlay, span)
			if err != nil || n != 12 || !bytes.Equal(span, virtualBuf.Bytes()[mid:mid+12]) {
				t.Fatalf("cross-boundary read mismatch")
			}
		}
		overlay.Close()

		rawOverlay := virtualBuf.Bytes()
		checkStreamingZipContiguous(t, rawOverlay)

		vzr, err := zip.NewReader(bytes.NewReader(rawOverlay), int64(len(rawOverlay)))
		if err != nil {
			t.Fatalf("zip.NewReader(overlay) failed: %v", err)
		}
		foundSinf := false
		for _, f := range vzr.File {
			if f.Name == PortableManifestFilename {
				t.Fatalf("overlay still contains %s", PortableManifestFilename)
			}
			if f.Name == sinfPath {
				foundSinf = true
				gotSinf, err := readZipBytes(f, maxSinfFileBytes)
				if err != nil {
					t.Fatal(err)
				}
				parsed, err := fairplay.ParseSinf(gotSinf)
				if err != nil {
					t.Fatal(err)
				}
				tm := fairplay.NewIdentityModel(targetUser, targetKeyId, targetModelKey)
				gotKey, err := parsed.ContentKey(tm)
				tm.Clear()
				if err != nil || gotKey != appKey {
					t.Fatalf("overlay SINF key mismatch: %v", err)
				}
			}
		}
		if !foundSinf {
			t.Fatal("overlay missing synthesized SINF")
		}
	}
}

func checkStreamingZipContiguous(t *testing.T, data []byte) {
	t.Helper()
	r := bytes.NewReader(data)
	zr, err := zip.NewReader(r, int64(len(data)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	var expectedOffset int64
	for _, f := range zr.File {
		dataOff, err := f.DataOffset()
		if err != nil {
			t.Fatalf("%s DataOffset: %v", f.Name, err)
		}
		headerLen := int64(30 + len(f.Name) + len(f.Extra))
		localOff := dataOff - headerLen
		if localOff != expectedOffset {
			t.Fatalf("%s local header at %d, expected contiguous %d (gap=%d)", f.Name, localOff, expectedOffset, localOff-expectedOffset)
		}
		end := dataOff + int64(f.CompressedSize64)
		if f.Flags&0x8 != 0 {
			if end+16 <= int64(len(data)) && binary.LittleEndian.Uint32(data[end:end+4]) == 0x08074b50 {
				end += 16
			} else {
				end += 12
			}
		}
		expectedOffset = end
	}
}

func TestRepackCleanMetadataKeepsPortableManifestLastAndOverlayClosedErrors(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	srcPath := filepath.Join(tmpDir, "portable-with-dirty-meta.ipa")

	var appKey, innerIviv [16]byte
	copy(appKey[:], "0123456789abcdef")
	copy(innerIviv[:], "fedcba9876543210")
	righ := make([]byte, 80)
	copy(righ[0:4], "tran")
	manifestBytes, err := EncodePortableManifest([]PortableSinfRecipe{{
		SinfPath:  "Payload/Example.app/SC_Info/Example.sinf",
		InnerKey:  appKey[:],
		InnerIviv: innerIviv[:],
		Righ:      righ,
	}})
	if err != nil {
		t.Fatal(err)
	}
	dirtyMeta, err := plist.Marshal(map[string]any{
		"itemId":   123,
		"appleId":  "owner@example.test",
		"itemName": "Example",
	}, plist.XMLFormat)
	if err != nil {
		t.Fatal(err)
	}

	out, err := os.Create(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(out)
	for _, entry := range []struct {
		name string
		body []byte
	}{
		{"Payload/Example.app/Info.plist", []byte("plist")},
		{"iTunesMetadata.plist", dirtyMeta},
		{PortableManifestFilename, manifestBytes},
	} {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: entry.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	out.Close()

	// CleanMetadata with empty PortableManifest must re-append AppleseumManifest.json last.
	changed, err := RepackIpa(ctx, srcPath, srcPath, RepackOptions{
		CleanMetadata: true,
		AllowInPlace:  true,
	})
	if err != nil || !changed {
		t.Fatalf("RepackIpa clean metadata only = (%v, %v)", changed, err)
	}
	overlay, err := OpenSinfOverlay(srcPath, map[string][]byte{
		"Payload/Example.app/SC_Info/Example.sinf": bytes.Repeat([]byte{1}, 64),
	})
	if err != nil {
		t.Fatalf("OpenSinfOverlay after CleanMetadata failed: %v", err)
	}
	if err := overlay.Close(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	if _, err := overlay.Read(buf); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Read after Close error = %v, want os.ErrClosed", err)
	}
}
