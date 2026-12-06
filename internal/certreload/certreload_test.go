package certreload

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writePair(t *testing.T, dir, cn string, mtime time.Time) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	cf, kf := filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")
	os.WriteFile(cf, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(kf, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
	os.Chtimes(cf, mtime, mtime)
	os.Chtimes(kf, mtime, mtime)
	return cf, kf
}

func served(t *testing.T, r *Reloader) string {
	t.Helper()
	c, err := r.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	x, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return x.Subject.CommonName
}

func TestReloader_PicksUpRenewedPair(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour)
	cf, kf := writePair(t, dir, "old", base)
	r, err := New(cf, kf, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	r.now = func() time.Time { return clock }

	writePair(t, dir, "new", base.Add(time.Minute))
	if got := served(t, r); got != "old" {
		t.Fatalf("within interval: got %q, want old", got)
	}
	clock = clock.Add(2 * time.Minute)
	if got := served(t, r); got != "new" {
		t.Fatalf("after interval: got %q, want new", got)
	}
}

func TestReloader_KeepsOldCertOnBadPair(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour)
	cf, kf := writePair(t, dir, "old", base)
	r, err := New(cf, kf, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	r.now = func() time.Time { return clock }

	// Cert rewritten, key not yet: a mismatched pair.
	keep, _ := os.ReadFile(kf)
	writePair(t, dir, "new", base.Add(time.Minute))
	os.WriteFile(kf, keep, 0o600)
	os.Chtimes(kf, base.Add(time.Minute), base.Add(time.Minute))
	clock = clock.Add(2 * time.Minute)
	if got := served(t, r); got != "old" {
		t.Fatalf("mismatched pair: got %q, want old", got)
	}

	// The key lands: the next check loads the new pair.
	writePair(t, dir, "fixed", base.Add(2*time.Minute))
	clock = clock.Add(2 * time.Minute)
	if got := served(t, r); got != "fixed" {
		t.Fatalf("after fix: got %q, want fixed", got)
	}
}

func TestNew_FailsOnMissingFiles(t *testing.T) {
	if _, err := New("/nonexistent/cert.pem", "/nonexistent/key.pem", 0); err == nil {
		t.Fatal("want error for missing files")
	}
}
