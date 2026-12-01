package shun

import (
	"bytes"
	"crypto/ed25519"
	"path/filepath"
	"testing"

	"github.com/danmestas/go-libfossil/db"
	_ "github.com/danmestas/go-libfossil/internal/testdriver"
)

const testProjectCode = "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00"

func testErasureKeyPair(seedByte byte) (ed25519.PublicKey, ed25519.PrivateKey) {
	seed := bytes.Repeat([]byte{seedByte}, ed25519.SeedSize)
	priv := ed25519.NewKeyFromSeed(seed)
	return priv.Public().(ed25519.PublicKey), priv
}

func TestErasureSignVerifyClassify(t *testing.T) {
	pub, priv := testErasureKeyPair(0x5a)
	otherPub, _ := testErasureKeyPair(0x5b)
	uuid := "0123456789abcdef0123456789abcdef01234567"
	scom, err := Sign(priv, testProjectCode, uuid, 1900000000, 1900086400, KindErase, "leak")
	if err != nil {
		t.Fatal(err)
	}
	form, st := Classify(scom)
	if form != FormSigned || st.Kind != KindErase || st.NotBefore != 1900086400 || st.Reason != "leak" {
		t.Fatalf("Classify = (%v, %+v)", form, st)
	}
	row := Row{UUID: uuid, MTime: 1900000000, Comment: scom}
	if v, _ := Judge(pub, testProjectCode, row); v != VerdictVerified {
		t.Fatalf("Judge(valid) = %v, want VerdictVerified", v)
	}
	if v, _ := Judge(otherPub, testProjectCode, row); v != VerdictUnverified {
		t.Fatalf("Judge(wrong key) = %v, want VerdictUnverified", v)
	}
	if v, _ := Judge(pub, "deadbeef", row); v != VerdictUnverified {
		t.Fatalf("Judge(wrong project-code) = %v, want VerdictUnverified", v)
	}
	if v, _ := Judge(nil, testProjectCode, row); v != VerdictUnverified {
		t.Fatalf("Judge(no key) = %v, want VerdictUnverified", v)
	}
	if f, _ := Classify("plain comment"); f != FormPlain {
		t.Fatalf("Classify(plain) = %v", f)
	}
	for _, bad := range []string{
		"e1:short:100:erase",
		"e1:" + scom[3:89] + ":0100:erase", // leading zero
		"e1:" + scom[3:89] + ":-1:erase",   // sign
		"e1:" + scom[3:89] + ":100:bogus",  // unknown kind
	} {
		if f, _ := Classify(bad); f != FormMalformed {
			t.Errorf("Classify(%q) = %v, want FormMalformed", bad, f)
		}
	}
}

func TestErasureFoldAndApplyDue(t *testing.T) {
	pub, priv := testErasureKeyPair(0x5a)
	_, otherPriv := testErasureKeyPair(0x99)
	const t0 int64 = 1900000000
	const nb int64 = t0 + 86400
	uPending := "1111111111111111111111111111111111111111"
	uCanceled := "2222222222222222222222222222222222222222"
	uLateCancel := "3333333333333333333333333333333333333333"
	uUnverified := "4444444444444444444444444444444444444444"

	mustSign := func(k ed25519.PrivateKey, u string, mtime, notBefore int64, kind ErasureKind) Row {
		t.Helper()
		s, err := Sign(k, testProjectCode, u, mtime, notBefore, kind, "owner")
		if err != nil {
			t.Fatal(err)
		}
		return Row{UUID: u, MTime: mtime, Comment: s}
	}

	d, err := db.Open(filepath.Join(t.TempDir(), "erasure.fossil"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.CreateRepoSchema(d); err != nil {
		t.Fatal(err)
	}
	if err := SetPinnedKey(d, pub, t0); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Row{
		mustSign(priv, uPending, t0, nb, KindErase),
		mustSign(priv, uCanceled, t0, nb, KindErase),
		mustSign(priv, uCanceled, t0+60, t0+60, KindCancel),
		mustSign(priv, uLateCancel, t0, nb, KindErase),
		mustSign(priv, uLateCancel, nb+1, nb+1, KindCancel),
		mustSign(otherPriv, uUnverified, t0, t0, KindErase),
	} {
		if _, err := RecordSigned(d, r); err != nil {
			t.Fatal(err)
		}
	}

	// Before not-before: nothing applied.
	applied, err := ApplyDue(d, testProjectCode, nb-1)
	if err != nil || len(applied) != 0 {
		t.Fatalf("ApplyDue(nb-1) = %v, %v; want empty", applied, err)
	}
	// At not-before: uPending and uLateCancel become applied; uCanceled and uUnverified do not.
	applied, err = ApplyDue(d, testProjectCode, nb)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 2 || applied[0] != uPending || applied[1] != uLateCancel {
		t.Fatalf("ApplyDue(nb) = %v, want [%s %s]", applied, uPending, uLateCancel)
	}
	// Rotating erasure-key cannot undo already-applied erasures because they are plain rows in shun.
	otherPub, _ := testErasureKeyPair(0x77)
	if err := SetPinnedKey(d, otherPub, nb+10); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{uPending, uLateCancel} {
		shunned, err := IsShunned(d, u)
		if err != nil || !shunned {
			t.Fatalf("IsShunned(%s) after key rotation = %v, %v; want true", u, shunned, err)
		}
	}
	for _, u := range []string{uCanceled, uUnverified} {
		shunned, err := IsShunned(d, u)
		if err != nil || shunned {
			t.Fatalf("IsShunned(%s) = %v, %v; want false", u, shunned, err)
		}
	}
}
