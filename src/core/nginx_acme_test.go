package core

import "testing"

func TestNormalizeNginxAcmeDefaultsAndTrim(t *testing.T) {
	got, err := NormalizeNginxAcme(NginxAcme{Enabled: true, Email: "  ops@example.com ", DirectoryURL: "  "})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Email != "ops@example.com" {
		t.Fatalf("email not trimmed: %q", got.Email)
	}
	if got.DirectoryURL != "" {
		t.Fatalf("blank directory url should stay empty, got %q", got.DirectoryURL)
	}
	if got.RenewBeforeDays != DefaultAcmeRenewDays {
		t.Fatalf("renew days default = %d, want %d", got.RenewBeforeDays, DefaultAcmeRenewDays)
	}
}

func TestNormalizeNginxAcmeRejects(t *testing.T) {
	cases := []struct {
		name string
		in   NginxAcme
	}{
		{"email without at", NginxAcme{Email: "ops.example.com"}},
		{"email without domain dot", NginxAcme{Email: "ops@example"}},
		{"email with space", NginxAcme{Email: "ops @example.com"}},
		{"directory not a url", NginxAcme{DirectoryURL: "acme.example.com/dir"}},
		{"directory with bad scheme", NginxAcme{DirectoryURL: "ftp://acme.example.com/dir"}},
		{"renew days negative", NginxAcme{RenewBeforeDays: -1}},
		{"renew days too large", NginxAcme{RenewBeforeDays: 121}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := NormalizeNginxAcme(c.in); err == nil {
				t.Fatalf("expected error for %+v", c.in)
			}
		})
	}
}

func TestNormalizeNginxAcmeKeepsValidDirectory(t *testing.T) {
	got, err := NormalizeNginxAcme(NginxAcme{
		Enabled:         true,
		Email:           "ops@example.com",
		DirectoryURL:    "https://acme-staging-v02.api.letsencrypt.org/directory",
		RenewBeforeDays: 45,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.RenewBeforeDays != 45 {
		t.Fatalf("renew days = %d, want 45", got.RenewBeforeDays)
	}
	if got.DirectoryURL != "https://acme-staging-v02.api.letsencrypt.org/directory" {
		t.Fatalf("directory url rewritten: %q", got.DirectoryURL)
	}
}
