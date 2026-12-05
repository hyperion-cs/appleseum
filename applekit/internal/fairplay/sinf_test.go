package fairplay

import (
	"bytes"
	"crypto/aes"
	"crypto/md5"
	"encoding/binary"
	"testing"
)

func syntheticSinf(t *testing.T, m *Model, key [16]byte, rights []byte) []byte {
	t.Helper()
	var inner []byte
	var err error
	var name [256]byte
	copy(name[:], "synthetic-app")
	for _, field := range []struct {
		tag  string
		data []byte
	}{
		{"key ", key[:]}, {"iviv", bytes.Repeat([]byte{1}, 16)},
		{"tmpr", bytes.Repeat([]byte{2}, 16)}, {"righ", rights}, {"name", name[:]},
	} {
		inner, err = appendAtom(inner, field.tag, field.data)
		if err != nil {
			t.Fatal(err)
		}
	}
	outerIv := bytes.Repeat([]byte{3}, 16)
	seed := md5.Sum(append(append([]byte(nil), []byte("synthetic-app")...), outerIv...))
	header := [16]byte{'i', 't', 'u', 'n', 0, 0, 0, 12, 'v', 'e', 'r', 's', 0, 0, 0, 1}
	for i := range header {
		header[i] ^= seed[i]
	}
	block, err := aes.NewCipher(m.cipherKey[:])
	if err != nil {
		t.Fatal(err)
	}
	var iv [16]byte
	block.Encrypt(iv[:], header[:])
	private, err := m.EncodePrivate(inner, iv)
	if err != nil {
		t.Fatal(err)
	}
	var user, selector [4]byte
	binary.BigEndian.PutUint32(user[:], m.User)
	binary.BigEndian.PutUint32(selector[:], m.Key)
	var scheme []byte
	for _, field := range []struct {
		tag  string
		data []byte
	}{
		{"user", user[:]}, {"key ", selector[:]},
		{"iviv", outerIv}, {"righ", rights},
		{"name", name[:]}, {"priv", private},
	} {
		scheme, err = appendAtom(scheme, field.tag, field.data)
		if err != nil {
			t.Fatal(err)
		}
	}
	body, err := appendAtom(nil, "schi", scheme)
	if err != nil {
		t.Fatal(err)
	}
	root, err := appendAtom(nil, "sinf", body)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSinfTamperedRightsAndIviv(t *testing.T) {
	m := testModel(t)
	defer m.Clear()
	var targetKey [16]byte
	copy(targetKey[:], "target-key-16byt")
	result := syntheticSinf(t, m, targetKey, bytes.Repeat([]byte{4}, 80))

	// The encrypted private body cannot validate against altered rights or outer iviv.
	for _, targetTag := range []string{"righ", "iviv"} {
		bad := bytes.Clone(result)
		parsed, _ := ParseSinf(bad)
		for _, item := range parsed.scheme {
			if item.tag == targetTag {
				bad[item.start+8] ^= 1
				break
			}
		}
		parsed, err := ParseSinf(bad)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parsed.ContentKey(m); err == nil {
			t.Fatalf("altered %s accepted", targetTag)
		}
	}
}

func TestExtractRecipeAndSynthesizeSinfRoundTrip(t *testing.T) {
	const (
		targetDsid  uint64 = 0x11223344_aabbccdd
		targetUser  uint32 = 0xaabbccdd
		targetKeyId uint32 = 9_876_543
	)
	sourceModel := testModel(t)
	defer sourceModel.Clear()

	var appKey [16]byte
	copy(appKey[:], "fairplay-app-key")
	rights := make([]byte, 80)
	copy(rights[0:4], "tran")
	binary.BigEndian.PutUint32(rights[4:8], 0x11223344)
	copy(rights[8:12], "hi32")
	binary.BigEndian.PutUint32(rights[12:16], 0x55667788)
	copy(rights[16:20], "song")
	binary.BigEndian.PutUint32(rights[20:24], 1_234_567)

	srcRaw := syntheticSinf(t, sourceModel, appKey, rights)
	srcSinf, err := ParseSinf(srcRaw)
	if err != nil {
		t.Fatal(err)
	}
	recipe, err := srcSinf.ExtractRecipe(sourceModel)
	if err != nil {
		t.Fatal(err)
	}
	defer recipe.Clear()

	if recipe.InnerKey != appKey {
		t.Fatalf("unexpected extracted inner key: got %x want %x", recipe.InnerKey, appKey)
	}
	if binary.BigEndian.Uint32(recipe.Righ[4:8]) != 0 || binary.BigEndian.Uint32(recipe.Righ[12:16]) != 0 {
		t.Fatal("expected ExtractRecipe to clear tran and hi32 in recipe.Righ")
	}

	var targetModelKey [16]byte
	copy(targetModelKey[:], "target-model-key")

	synthesized, err := SynthesizeSinf(recipe, targetDsid, targetUser, targetKeyId, targetModelKey, "")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseSinf(synthesized)
	if err != nil {
		t.Fatal(err)
	}
	if binary.BigEndian.Uint32(parsed.Field("user")) != targetUser {
		t.Fatalf("unexpected target user field")
	}
	if binary.BigEndian.Uint32(parsed.Field("key ")) != targetKeyId {
		t.Fatalf("unexpected target key field")
	}
	outRigh := parsed.Field("righ")
	if binary.BigEndian.Uint32(outRigh[4:8]) != 0 {
		t.Fatalf("expected tran=0 in synthesized SINF, got %x", outRigh[4:8])
	}
	if binary.BigEndian.Uint32(outRigh[12:16]) != uint32(targetDsid>>32) {
		t.Fatalf("expected hi32=%x, got %x", uint32(targetDsid>>32), outRigh[12:16])
	}
	for _, outer := range parsed.outer {
		if outer.tag == "sign" {
			sign := parsed.raw[outer.start+8 : outer.end]
			if len(sign) != 128 || !allZero(sign) {
				t.Fatalf("expected 128-byte zero sign, got len=%d", len(sign))
			}
		}
	}
	targetModel := NewIdentityModel(targetUser, targetKeyId, targetModelKey)
	defer targetModel.Clear()
	gotKey, err := parsed.ContentKey(targetModel)
	if err != nil || gotKey != appKey {
		t.Fatalf("target ContentKey failed: key=%x err=%v", gotKey, err)
	}

	wrongModel := NewIdentityModel(targetUser, targetKeyId, [16]byte{0xff})
	defer wrongModel.Clear()
	if _, err := parsed.ContentKey(wrongModel); err == nil {
		t.Fatal("expected wrong model key to be rejected")
	}
}
