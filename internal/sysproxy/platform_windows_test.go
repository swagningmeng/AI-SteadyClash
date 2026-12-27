package sysproxy

import (
	"bytes"
	"testing"
)

// Use the real per-user DPAPI with a synthetic value. This never reads or
// writes the Windows proxy configuration.
func TestProtectionRoundTrip(t *testing.T) {
	synthetic := []byte("dummy settings for test only")
	b := winInet{}
	encrypted, err := b.seal(synthetic)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(encrypted, synthetic) {
		t.Fatal("unencrypted data")
	}
	plain, err := b.open(encrypted)
	if err != nil || !bytes.Equal(plain, synthetic) {
		t.Fatalf("DPAPI round trip failed: %v", err)
	}
}
