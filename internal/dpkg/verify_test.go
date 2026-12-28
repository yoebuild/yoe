package dpkg

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

func TestVerifyInRelease_Valid(t *testing.T) {
	release := mustRead(t, "testdata/InRelease.valid")
	keyring := mustRead(t, "testdata/keyring.gpg")
	body, err := VerifyInRelease(release, keyring)
	if err != nil {
		t.Fatalf("VerifyInRelease: %v", err)
	}
	if !strings.Contains(string(body), "Codename: bookworm") {
		t.Errorf("body missing expected field; got %q", string(body))
	}
}

func TestVerifyInRelease_UntrustedKey(t *testing.T) {
	release := mustRead(t, "testdata/InRelease.valid")
	keyring := mustRead(t, "testdata/keyring.untrusted.gpg")
	_, err := VerifyInRelease(release, keyring)
	if err == nil {
		t.Fatal("VerifyInRelease: expected error for untrusted key")
	}
	var ute *UntrustedKeyError
	if !errors.As(err, &ute) {
		t.Errorf("expected *UntrustedKeyError, got %T: %v", err, err)
	}
}

func TestVerifyInRelease_ValidUntilMissing(t *testing.T) {
	// Debian stable/oldstable main InRelease omits Valid-Until; the
	// signature is the trust anchor, so verification must succeed and
	// return the body rather than rejecting on the missing field.
	release := mustRead(t, "testdata/InRelease.no-valid-until")
	keyring := mustRead(t, "testdata/keyring.gpg")
	body, err := VerifyInRelease(release, keyring)
	if err != nil {
		t.Fatalf("missing Valid-Until should verify on signature alone, got %v", err)
	}
	if len(body) == 0 {
		t.Error("expected a non-empty Release body")
	}
}

func TestVerifyInRelease_ValidUntilExpired(t *testing.T) {
	release := mustRead(t, "testdata/InRelease.expired")
	keyring := mustRead(t, "testdata/keyring.gpg")
	_, err := VerifyInRelease(release, keyring)
	if err == nil {
		t.Fatal("expected expired error")
	}
	var vue *ValidUntilExpiredError
	if !errors.As(err, &vue) {
		t.Errorf("expected *ValidUntilExpiredError, got %T: %v", err, err)
	}
}

func TestVerifyInRelease_NoSignature(t *testing.T) {
	keyring := mustRead(t, "testdata/keyring.gpg")
	_, err := VerifyInRelease([]byte("Suite: stable\n"), keyring)
	if !errors.Is(err, ErrNoSignature) {
		t.Errorf("expected ErrNoSignature, got %v", err)
	}
}

func TestReleaseHashes_PrefersStrongest(t *testing.T) {
	body := []byte("Origin: Debian\nMD5Sum:\n 0123 10 main/binary-amd64/Packages.xz\n" +
		"SHA256:\n ABCD 10 main/binary-amd64/Packages.xz\n ef01 20 main/binary-arm64/Packages.gz\n" +
		"SHA512:\n 9999 10 main/binary-amd64/Packages.xz\nAcquire-By-Hash: yes\n")
	got := ReleaseHashes(body)
	want := map[string]FileHash{
		"main/binary-amd64/Packages.xz": {"SHA512", "9999"},
		"main/binary-arm64/Packages.gz": {"SHA256", "ef01"},
	}
	if len(got) != len(want) {
		t.Fatalf("ReleaseHashes = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

func TestFileHash_Matches(t *testing.T) {
	data := []byte("x")
	ok256 := FileHash{"SHA256", "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"}
	ok512 := FileHash{"SHA512", "a4abd4448c49562d828115d13a1fccea927f52b4d5459297f8b43e42da89238bc13626e43dcb38ddb082488927ec904fb42057443983e88585179d50551afe62"}
	if !ok256.Matches(data) || !ok512.Matches(data) {
		t.Error("valid hash did not match")
	}
	if (FileHash{"SHA256", "00"}).Matches(data) || (FileHash{"MD5", ok256.Hex}).Matches(data) {
		t.Error("wrong hash or algorithm matched")
	}
}
