package secret

import (
	"path/filepath"
	"testing"
)

func TestKeyFileAndSeal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	k1, src, err := Load("", path)
	if err != nil || src != GeneratedFile {
		t.Fatalf("first load: %v %v", src, err)
	}
	k2, src, err := Load("", path)
	if err != nil || src != FromFile || k1 != k2 {
		t.Fatalf("second load: %v %v", src, err)
	}
	b, err := k1.Seal("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := k2.Open(b); err != nil || got != "hunter2" {
		t.Fatalf("open: %q %v", got, err)
	}
	other, _, _ := Load("a different secret key value", "")
	if _, err := other.Open(b); err != ErrWrongKey {
		t.Fatalf("want ErrWrongKey, got %v", err)
	}
	if _, _, err := Load("short", ""); err == nil {
		t.Fatal("short env key accepted")
	}
}
