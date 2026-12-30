package core

import (
	"strings"
	"testing"
)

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

func TestNormalizeNginxAcmeDNS(t *testing.T) {
	got, err := NormalizeNginxAcme(NginxAcme{
		Enabled:   true,
		Challenge: "DNS",
		DNSZone:   "ACME.Example.NET.",
		DNSToken:  "  token-value  ",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Challenge != "dns" || got.DNSZone != "acme.example.net" || got.DNSToken != "token-value" {
		t.Fatalf("dns policy not normalised: %+v", got)
	}
	if !got.UsesDNS() {
		t.Fatal("UsesDNS false for dns policy")
	}
	if got.DNSReady {
		t.Fatal("DNSReady must be view-only")
	}

	// Default stays HTTP so existing installs are untouched.
	plain, err := NormalizeNginxAcme(NginxAcme{Enabled: true})
	if err != nil || plain.Challenge != "http" {
		t.Fatalf("default challenge = %q, %v", plain.Challenge, err)
	}
}

func TestNormalizeNginxAcmeDNSRejects(t *testing.T) {
	cases := []struct {
		name string
		in   NginxAcme
	}{
		{"unknown challenge", NginxAcme{Challenge: "tls-alpn"}},
		{"dns without zone", NginxAcme{Enabled: true, Challenge: "dns", DNSToken: "t"}},
		{"dns without token", NginxAcme{Enabled: true, Challenge: "dns", DNSZone: "acme.example.net"}},
		{"zone too shallow", NginxAcme{Enabled: true, Challenge: "dns", DNSZone: "acme", DNSToken: "t"}},
		{"zone with underscore", NginxAcme{Enabled: true, Challenge: "dns", DNSZone: "acme_x.example.net", DNSToken: "t"}},
		{"zone with hyphen edge", NginxAcme{Enabled: true, Challenge: "dns", DNSZone: "-acme.example.net", DNSToken: "t"}},
		{"token with space", NginxAcme{Enabled: true, Challenge: "dns", DNSZone: "acme.example.net", DNSToken: "bad token"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := NormalizeNginxAcme(c.in); err == nil {
				t.Fatalf("expected error for %+v", c.in)
			}
		})
	}
}

func TestMaskedAcmeHidesToken(t *testing.T) {
	p := NginxAcme{DNSToken: "secret", Challenge: "dns"}.Masked()
	if p.DNSToken != "" || !p.DNSReady {
		t.Fatalf("masked policy leaked token: %+v", p)
	}
}

// A zone served by Master needs no API token at all: what the parent zone needs
// is the nameserver name and its address.
func TestNormalizeNginxAcmeMasterDNS(t *testing.T) {
	got, err := NormalizeNginxAcme(NginxAcme{
		Enabled:     true,
		Challenge:   "dns",
		DNSProvider: " Master ",
		DNSZone:     "ACME.Example.NET.",
		DNSNS:       " NS1.Example.NET. ",
		DNSNSIP:     " 203.0.113.7 ",
		DNSToken:    "leftover-token",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !got.MasterDNS() || got.DNSProvider != "master" {
		t.Fatalf("provider not normalised: %+v", got)
	}
	if got.DNSListen != ":53" {
		t.Fatalf("listen default = %q", got.DNSListen)
	}
	if got.DNSNS != "ns1.example.net" || got.DNSNSIP != "203.0.113.7" {
		t.Fatalf("delegation not normalised: %+v", got)
	}
	if got.DNSToken != "" {
		t.Fatalf("master mode must drop the api token, got %q", got.DNSToken)
	}
	if got.DelegationName("*.FuHwa.Lasitan.COM.") != "fuhwa.lasitan.com.acme.example.net" {
		t.Fatalf("delegation name = %q", got.DelegationName("fuhwa.lasitan.com"))
	}

	// The default provider stays cloudflare so existing installs are untouched.
	plain, err := NormalizeNginxAcme(NginxAcme{Enabled: true, Challenge: "dns", DNSZone: "acme.example.net", DNSToken: "t"})
	if err != nil || plain.MasterDNS() || plain.DNSProvider != "cloudflare" {
		t.Fatalf("default provider: %+v %v", plain, err)
	}
}

func TestNormalizeNginxAcmeMasterDNSRejects(t *testing.T) {
	cases := []struct {
		name string
		in   NginxAcme
	}{
		{"unknown provider", NginxAcme{Enabled: true, Challenge: "dns", DNSProvider: "route53", DNSZone: "acme.example.net"}},
		{"master without ns name", NginxAcme{Enabled: true, Challenge: "dns", DNSProvider: "master", DNSZone: "acme.example.net", DNSNSIP: "203.0.113.7"}},
		{"master without ns ip", NginxAcme{Enabled: true, Challenge: "dns", DNSProvider: "master", DNSZone: "acme.example.net", DNSNS: "ns1.example.net"}},
		{"master with bad ns ip", NginxAcme{Enabled: true, Challenge: "dns", DNSProvider: "master", DNSZone: "acme.example.net", DNSNS: "ns1.example.net", DNSNSIP: "not-an-ip"}},
		{"master with listen without port", NginxAcme{Enabled: true, Challenge: "dns", DNSProvider: "master", DNSZone: "acme.example.net", DNSNS: "ns1.example.net", DNSNSIP: "203.0.113.7", DNSListen: "53"}},
		{"master with zero port", NginxAcme{Enabled: true, Challenge: "dns", DNSProvider: "master", DNSZone: "acme.example.net", DNSNS: "ns1.example.net", DNSNSIP: "203.0.113.7", DNSListen: ":0"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := NormalizeNginxAcme(c.in); err == nil {
				t.Fatalf("expected error for %+v", c.in)
			}
		})
	}
}

// DNS-01 needs no :80 catch-all and no webroot locations, so a card on a
// delegated zone stops opening a port it never uses.
func TestRenderAcmeDNSSkipsHTTPChallenge(t *testing.T) {
	cfg := &NginxConfig{Enabled: true, Sites: []NginxSite{{
		ID:      "s1",
		Name:    "a.example.com",
		Enabled: true,
		Listens: []NginxListen{{Port: 443, TLS: true}},
		TLS:     &NginxTLS{Auto: true},
		WS:      NginxWS{},
		GRPC:    NginxGRPC{},
		HTTP:    NginxHTTP{},
	}}}
	dns := &NginxAcme{Enabled: true, Challenge: "dns", DNSZone: "acme.example.net", DNSToken: "t"}
	out, err := RenderNginx(cfg, nil, dns, "card1")
	if err != nil {
		t.Fatal(err)
	}
	main := out.Files[NginxConf]
	if strings.Contains(main, "acme-challenge") || strings.Contains(main, "default_server") {
		t.Fatalf("dns mode still renders the http-01 catch-all:\n%s", main)
	}
	site := out.Files[NginxSitesDir+"/s1.conf"]
	if strings.Contains(site, "acme-challenge") {
		t.Fatalf("dns mode still renders the webroot location:\n%s", site)
	}

	http := &NginxAcme{Enabled: true}
	out, err = RenderNginx(cfg, nil, http, "card1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Files[NginxConf], "default_server") {
		t.Fatal("http mode lost its catch-all")
	}
}
