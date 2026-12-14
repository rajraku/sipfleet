package tlsutil

import "testing"

func TestSelfSigned(t *testing.T) {
	dir := t.TempDir()
	if _, made, err := SelfSigned(dir); err != nil || !made {
		t.Fatal(made, err)
	}
	if _, made, err := SelfSigned(dir); err != nil || made {
		t.Fatal("second call should load the saved certificate", made, err)
	}
}
