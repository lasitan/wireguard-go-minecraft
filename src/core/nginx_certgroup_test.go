package core

import (
	"strings"
	"testing"
)

func autoSite(id, name string) NginxSite {
	return NginxSite{
		ID:        id,
		Name:      name,
		Enabled:   true,
		Listens:   []NginxListen{{Port: 443, TLS: true}},
		TLS:       &NginxTLS{Auto: true},
		Locations: []NginxLocation{{ID: "l" + id, Path: "/", Kind: "proxy", Target: "127.0.0.1:8080"}},
	}
}

func TestCertApex(t *testing.T) {
	cases := map[string]string{
		"example.com":          "example.com",
		"a.example.com":        "example.com",
		"*.example.com":        "example.com",
		"deep.a.example.com":   "example.com",
		"a.example.com.cn":     "example.com.cn",
		"x.shop.co.uk":         "shop.co.uk",
		"Example.COM.":         "example.com",
		"localhost":            "localhost",
		"one.two.three.four":   "three.four",
		"www.example.com:8080": "example.com",
	}
	for in, want := range cases {
		if got := CertApex(in); got != want {
			t.Fatalf("CertApex(%q) = %q, want %q", in, got, want)
		}
	}
}

// One certificate per registrable domain: the root name plus the wildcard, so
// every subdomain the operator serves is covered by a single order.
func TestAutoCertGroupWildcard(t *testing.T) {
	base, domains, err := AutoCertGroup("www.example.com api.example.com", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if base != "example.com" {
		t.Fatalf("base = %q, want example.com", base)
	}
	// www/api are covered by the wildcard, so they must not be asked for
	// separately: the CA refuses such an order as redundant.
	want := []string{"example.com", "*.example.com"}
	if len(domains) != len(want) {
		t.Fatalf("domains = %v, want %v", domains, want)
	}
	for i := range want {
		if domains[i] != want[i] {
			t.Fatalf("domains = %v, want %v", domains, want)
		}
	}

	// A wildcard server_name stands for the apex, and is not repeated twice.
	base, domains, err = AutoCertGroup("*.example.com", true)
	if err != nil || base != "example.com" || len(domains) != 2 {
		t.Fatalf("wildcard server name: %q %v %v", base, domains, err)
	}

	// Without the wildcard switch the site keeps its own name set.
	base, domains, err = AutoCertGroup("www.example.com", false)
	if err != nil || base != "www.example.com" || len(domains) != 1 {
		t.Fatalf("plain group: %q %v %v", base, domains, err)
	}

	// HTTP-01 cannot authorize a wildcard, so the name is refused there.
	if _, _, err := AutoCertGroup("*.example.com", false); err == nil {
		t.Fatal("wildcard server_name accepted without the wildcard policy")
	}
}

// A subdomain of a larger owned domain is covered by that domain's wildcard, and
// the CA names exactly this case when it refuses an order.
func TestAutoCertGroupDropsNameCoveredByWildcard(t *testing.T) {
	base, domains, err := AutoCertGroup("fuhwa.lasitan.com", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if base != "lasitan.com" {
		t.Fatalf("base = %q, want lasitan.com", base)
	}
	if len(domains) != 2 || domains[0] != "lasitan.com" || domains[1] != "*.lasitan.com" {
		t.Fatalf("domains = %v", domains)
	}
}

// Two sites of the same apex are merged into one order, so the wildcard of one
// can cover the concrete name of the other.
func TestRenderPrunesCoveredNames(t *testing.T) {
	acme := &NginxAcme{Enabled: true, Challenge: "dns", DNSZone: "acme.example.net", DNSToken: "token", Wildcard: true}
	cfg := &NginxConfig{Enabled: true, Sites: []NginxSite{
		autoSite("s1", "lasitan.com"),
		autoSite("s2", "fuhwa.lasitan.com"),
	}}
	d, err := RenderNginx(cfg, nil, acme, "card")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(d.AcmeDomains) != 1 {
		t.Fatalf("acme requests = %+v", d.AcmeDomains)
	}
	got := d.AcmeDomains[0].Domains
	if len(got) != 2 || got[0] != "lasitan.com" || got[1] != "*.lasitan.com" {
		t.Fatalf("domains = %v", got)
	}
}

func TestPruneWildcardCovered(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
	}{
		{[]string{"example.com", "*.example.com"}, []string{"example.com", "*.example.com"}},
		{[]string{"example.com", "*.example.com", "a.example.com"}, []string{"example.com", "*.example.com"}},
		{[]string{"a.example.com", "*.example.com", "b.example.org"}, []string{"*.example.com", "b.example.org"}},
		{[]string{"www.example.com", "api.example.com"}, []string{"www.example.com", "api.example.com"}},
		{[]string{"*.example.com", "*.example.com"}, []string{"*.example.com", "*.example.com"}},
	}
	for _, c := range cases {
		got := PruneWildcardCovered(c.in)
		if len(got) != len(c.want) {
			t.Fatalf("PruneWildcardCovered(%v) = %v, want %v", c.in, got, c.want)
		}
		for i := range c.want {
			if got[i] != c.want[i] {
				t.Fatalf("PruneWildcardCovered(%v) = %v, want %v", c.in, got, c.want)
			}
		}
	}
}

func TestRenderSharesOneCertificatePerDomain(t *testing.T) {
	acme := &NginxAcme{Enabled: true, Challenge: "dns", DNSZone: "acme.example.net", DNSToken: "token", Wildcard: true}
	cfg := &NginxConfig{Enabled: true, Sites: []NginxSite{
		autoSite("s1", "www.example.com"),
		autoSite("s2", "api.example.com"),
	}}
	d, err := RenderNginx(cfg, nil, acme, "card")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(d.AcmeDomains) != 1 || d.AcmeDomains[0].SiteID != "example.com" {
		t.Fatalf("acme requests = %+v, want one for example.com", d.AcmeDomains)
	}
	base := AcmeCertBase("example.com")
	for _, id := range []string{"s1", "s2"} {
		site := d.Files[NginxSitesDir+"/"+NginxFileName(id, 64)+".conf"]
		if !strings.Contains(site, "ssl_certificate "+base+".crt;") {
			t.Fatalf("site %s does not use the shared certificate:\n%s", id, site)
		}
	}
	// DNS-01 through the delegation zone: no :80 catch-all and no webroot.
	if main := d.Files[NginxConf]; strings.Contains(main, "default_server") {
		t.Fatalf("dns mode still renders the http-01 catch-all:\n%s", main)
	}
	if strings.Contains(d.Files[NginxSitesDir+"/"+NginxFileName("s1", 64)+".conf"], "acme-challenge") {
		t.Fatal("dns mode still renders the webroot location")
	}
}

func TestRenderHTTP01KeepsChallengeAndOwnName(t *testing.T) {
	acme := &NginxAcme{Enabled: true, Challenge: "http"}
	cfg := &NginxConfig{Enabled: true, Sites: []NginxSite{autoSite("s1", "www.example.com")}}
	d, err := RenderNginx(cfg, nil, acme, "card")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(d.AcmeDomains) != 1 || d.AcmeDomains[0].SiteID != "www.example.com" {
		t.Fatalf("acme requests = %+v", d.AcmeDomains)
	}
	if !strings.Contains(d.Files[NginxConf], "default_server") {
		t.Fatal("http mode lost the :80 catch-all")
	}
	if !strings.Contains(d.Files[NginxSitesDir+"/"+NginxFileName("s1", 64)+".conf"], "acme-challenge") {
		t.Fatal("http mode lost the webroot location")
	}
}

func TestNormalizeWildcardNeedsDNS(t *testing.T) {
	if _, err := NormalizeNginxAcme(NginxAcme{Enabled: true, Wildcard: true}); err == nil {
		t.Fatal("wildcard accepted on the http challenge")
	}
	got, err := NormalizeNginxAcme(NginxAcme{
		Enabled:   true,
		Wildcard:  true,
		Challenge: "dns",
		DNSZone:   "acme.example.net",
		DNSToken:  "token",
	})
	if err != nil {
		t.Fatalf("dns wildcard refused: %v", err)
	}
	if !got.Wildcard {
		t.Fatal("wildcard flag dropped")
	}
}
