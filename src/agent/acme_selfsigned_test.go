package agent

import (
	"path/filepath"
	"testing"
)

// A self-signed placeholder keeps nginx startable, but it is not a certificate
// the operator asked for: counting it as issued would freeze every retry until
// the placeholder itself expired a week later.
func TestSelfSignedPlaceholderIsNotUsable(t *testing.T) {
	base := filepath.Join(t.TempDir(), "example.com")
	if err := writeSelfSigned(base, []string{"example.com", "*.example.com"}); err != nil {
		t.Fatalf("write placeholder: %v", err)
	}
	notAfter, ok := readCertNotAfter(base + ".crt")
	if ok {
		t.Fatal("self-signed placeholder counted as an issued certificate")
	}
	if notAfter.IsZero() {
		t.Fatal("placeholder expiry not readable")
	}
}
