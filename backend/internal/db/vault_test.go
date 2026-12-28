package db

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func makeTestHash(b byte) []byte {
	h := make([]byte, 32)
	h[0] = b
	return h
}

func TestReplaceAccountLogins(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Seed two accounts with vaults and login envelopes.
	for _, anch := range []string{"anch-a", "anch-b"} {
		if _, err := d.conn.ExecContext(ctx, "INSERT INTO accounts(anch,vault) VALUES(?,?)", anch, []byte("vault-"+anch)); err != nil {
			t.Fatal(err)
		}
	}
	hDsid := makeTestHash(1)
	hEmail := makeTestHash(2)
	hOld := makeTestHash(3)
	hPhone := makeTestHash(4)
	hOther := makeTestHash(5)

	seed := []struct {
		hash []byte
		anch string
		key  string
	}{
		{hDsid, "anch-a", "k-dsid"},
		{hEmail, "anch-a", "k-email"},
		{hOld, "anch-a", "k-old"},
		{hOther, "anch-b", "k-other"},
	}
	for _, s := range seed {
		if _, err := d.conn.ExecContext(ctx, "INSERT INTO account_logins(hash,anch,sealed_av_inner_key) VALUES(?,?,?)", s.hash, s.anch, []byte(s.key)); err != nil {
			t.Fatal(err)
		}
	}

	if err := d.ReplaceAccountLogins(ctx, "anch-a", nil); err == nil {
		t.Fatal("expected error for empty envelopes")
	}
	if err := d.ReplaceAccountLogins(ctx, "anch-a", []LoginEnvelope{{Hash: nil, Anch: "anch-a", SealedAvInnerKey: []byte("k")}}); err == nil {
		t.Fatal("expected error for empty hash")
	}
	if err := d.ReplaceAccountLogins(ctx, "anch-a", []LoginEnvelope{{Hash: hDsid, Anch: "anch-a", SealedAvInnerKey: nil}}); err == nil {
		t.Fatal("expected error for empty sealed key")
	}
	if err := d.ReplaceAccountLogins(ctx, "anch-a", []LoginEnvelope{{Hash: hDsid, Anch: "anch-b", SealedAvInnerKey: []byte("k")}}); err == nil {
		t.Fatal("expected error for anchor mismatch")
	}

	// Replace anch-a: keep dsid & email, drop hOld, add hPhone (with a duplicate entry), reassign hOther from anch-b.
	err = d.ReplaceAccountLogins(ctx, "anch-a", []LoginEnvelope{
		{Hash: hDsid, Anch: "anch-a", SealedAvInnerKey: []byte("k-dsid-2")},
		{Hash: hEmail, Anch: "anch-a", SealedAvInnerKey: []byte("k-email-2")},
		{Hash: hPhone, Anch: "anch-a", SealedAvInnerKey: []byte("k-phone")},
		{Hash: hPhone, Anch: "anch-a", SealedAvInnerKey: []byte("k-phone")},
		{Hash: hOther, Anch: "anch-a", SealedAvInnerKey: []byte("k-other-reassigned")},
	})
	if err != nil {
		t.Fatalf("ReplaceAccountLogins failed: %v", err)
	}

	// hOld must be gone.
	if _, _, err := d.LookupLoginKey(ctx, hOld); err == nil {
		t.Fatal("expected hOld to be removed")
	}
	// hDsid, hEmail, hPhone, and reassigned hOther must point to anch-a.
	for _, tc := range []struct {
		hash []byte
		key  string
	}{
		{hDsid, "k-dsid-2"},
		{hEmail, "k-email-2"},
		{hPhone, "k-phone"},
		{hOther, "k-other-reassigned"},
	} {
		gotAnch, gotKey, err := d.LookupLoginKey(ctx, tc.hash)
		if err != nil || gotAnch != "anch-a" || !bytes.Equal(gotKey, []byte(tc.key)) {
			t.Fatalf("LookupLoginKey = (%q, %q, %v), want (anch-a, %q, nil)", gotAnch, gotKey, err, tc.key)
		}
	}
}
