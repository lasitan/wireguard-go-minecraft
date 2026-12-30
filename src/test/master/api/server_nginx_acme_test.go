package api_test

import (
	"net/http"
	"testing"

	"golang.zx2c4.com/wireguard/src/core"
)

type acmeViewResp struct {
	Acme  core.NginxAcme `json:"acme"`
	Error string         `json:"error"`
}

// The panel edits the global ACME policy through one PUT; it must validate,
// persist, and come back in the same view the panel renders from.
func TestPutNginxAcme(t *testing.T) {
	s, c := newAPIFixture(t)

	for _, bad := range []map[string]any{
		{"enabled": true, "email": "ops.example.com"},
		{"enabled": true, "directoryUrl": "ftp://acme.example.com/dir"},
		{"enabled": true, "renewBeforeDays": 0.5},
		{"enabled": true, "renewBeforeDays": 120},
	} {
		var out acmeViewResp
		if code := c.do(http.MethodPut, "/api/nginx/acme", bad, &out); code != 400 || out.Error == "" {
			t.Fatalf("put %v: %d %+v", bad, code, out)
		}
	}

	var out acmeViewResp
	code := c.do(http.MethodPut, "/api/nginx/acme", map[string]any{
		"enabled":         true,
		"email":           " ops@example.com ",
		"directoryUrl":    "https://acme-staging-v02.api.letsencrypt.org/directory",
		"renewBeforeDays": 45,
	}, &out)
	if code != 200 {
		t.Fatalf("put ok: %d %+v", code, out)
	}
	if !out.Acme.Enabled || out.Acme.Email != "ops@example.com" || out.Acme.RenewBeforeDays != 45 {
		t.Fatalf("acme policy not normalised: %+v", out.Acme)
	}
	got := s.Store().AcmePolicy()
	if !got.Enabled || got.Email != "ops@example.com" || got.RenewBeforeDays != 45 {
		t.Fatalf("acme policy not persisted: %+v", got)
	}

	// A saved policy is what every card receives with its next spec.
	var view acmeViewResp
	if code := c.do(http.MethodGet, "/api/nginx", nil, &view); code != 200 || view.Acme.Email != "ops@example.com" {
		t.Fatalf("get nginx view: %d %+v", code, view)
	}

	anon := &apiClient{t: t, base: c.base}
	if code := anon.do(http.MethodPut, "/api/nginx/acme", map[string]any{"enabled": true}, nil); code != 401 {
		t.Fatalf("anon put: %d", code)
	}
}

// The DNS token is write-only: it must never come back through the view, and a
// blank field on a later save must keep the stored one instead of wiping it.
func TestNginxAcmeDNSTokenStaysSecret(t *testing.T) {
	s, c := newAPIFixture(t)

	var out acmeViewResp
	code := c.do(http.MethodPut, "/api/nginx/acme", map[string]any{
		"enabled":   true,
		"challenge": "dns",
		"dnsZone":   "acme.example.net",
		"dnsToken":  "cf-token-value",
	}, &out)
	if code != 200 {
		t.Fatalf("put dns policy: %d %+v", code, out)
	}
	if out.Acme.DNSToken != "" {
		t.Fatalf("response leaked the dns token: %+v", out.Acme)
	}
	if !out.Acme.DNSReady || out.Acme.Challenge != "dns" || out.Acme.DNSZone != "acme.example.net" {
		t.Fatalf("view did not reflect the dns policy: %+v", out.Acme)
	}
	if got := s.Store().AcmePolicy(); got.DNSToken != "cf-token-value" {
		t.Fatalf("token not stored: %+v", got)
	}
	var view acmeViewResp
	if code := c.do(http.MethodGet, "/api/nginx", nil, &view); code != 200 || view.Acme.DNSToken != "" || !view.Acme.DNSReady {
		t.Fatalf("get view leaked or hid wrongly: %d %+v", code, view.Acme)
	}

	// A second save from the panel leaves the token field blank: keep the token.
	out = acmeViewResp{}
	code = c.do(http.MethodPut, "/api/nginx/acme", map[string]any{
		"enabled":         true,
		"challenge":       "dns",
		"dnsZone":         "acme.example.net",
		"dnsToken":        "",
		"renewBeforeDays": 20,
	}, &out)
	if code != 200 || !out.Acme.DNSReady {
		t.Fatalf("blank token save: %d %+v", code, out.Acme)
	}
	if got := s.Store().AcmePolicy(); got.DNSToken != "cf-token-value" || got.RenewBeforeDays != 20 {
		t.Fatalf("stored policy after blank save: %+v", got)
	}

	// Enabling dns without a zone or without ever storing a token is refused.
	for _, bad := range []map[string]any{
		{"enabled": true, "challenge": "dns", "dnsToken": "t"},
		{"enabled": true, "challenge": "dns", "dnsZone": "acme.example.net", "dnsToken": ""},
	} {
		fresh, fc := newAPIFixture(t)
		_ = fresh
		var res acmeViewResp
		if code := fc.do(http.MethodPut, "/api/nginx/acme", bad, &res); code != 400 || res.Error == "" {
			t.Fatalf("put %v: %d %+v", bad, code, res)
		}
	}
}

type nginxGroupResp struct {
	CertGroups []struct {
		Base    string   `json:"base"`
		Domains []string `json:"domains"`
		Sites   []struct {
			NodeID string `json:"nodeId"`
			SiteID string `json:"siteId"`
			Name   string `json:"name"`
			Auto   bool   `json:"auto"`
			TLS    bool   `json:"tls"`
		} `json:"sites"`
	} `json:"certGroups"`
	Error string `json:"error"`
}

// The certificate page works off one row per registrable domain: it must see
// the root name, the wildcard, and every site that has to serve the pair.
func TestNginxViewCertGroups(t *testing.T) {
	s, c := newAPIFixture(t)

	var acmeOut acmeViewResp
	if code := c.do(http.MethodPut, "/api/nginx/acme", map[string]any{
		"enabled":   true,
		"challenge": "dns",
		"dnsZone":   "acme.example.net",
		"dnsToken":  "token",
		"wildcard":  true,
	}, &acmeOut); code != 200 {
		t.Fatalf("put acme: %d %+v", code, acmeOut)
	}

	n, err := s.Store().Enroll("edge", core.RoleServer, "10.9.0.2:25590", 0)
	if err != nil {
		t.Fatal(err)
	}
	site := func(id, name string) core.NginxSite {
		return core.NginxSite{
			ID:        id,
			Name:      name,
			Enabled:   true,
			Listens:   []core.NginxListen{{Port: 80}},
			Locations: []core.NginxLocation{{ID: "l" + id, Path: "/", Kind: "proxy", Target: "127.0.0.1:8080"}},
		}
	}
	cfg := core.NginxConfig{Enabled: true, Sites: []core.NginxSite{
		site("s1", "www.example.com"),
		site("s2", "api.example.com"),
		site("s3", "10.9.0.2"),
	}}
	var view nginxGroupResp
	if code := c.do(http.MethodPut, "/api/nginx/node?id="+n.ID, cfg, &view); code != 200 {
		t.Fatalf("put node: %d %+v", code, view)
	}
	if len(view.CertGroups) != 1 {
		t.Fatalf("groups = %+v, want one row", view.CertGroups)
	}
	g := view.CertGroups[0]
	if g.Base != "example.com" {
		t.Fatalf("base = %q", g.Base)
	}
	// The concrete names are covered by the wildcard, so the row asks for the two
	// names an order may actually contain.
	want := []string{"example.com", "*.example.com"}
	if len(g.Domains) != len(want) {
		t.Fatalf("domains = %v, want %v", g.Domains, want)
	}
	for i := range want {
		if g.Domains[i] != want[i] {
			t.Fatalf("domains = %v, want %v", g.Domains, want)
		}
	}
	if len(g.Sites) != 2 {
		t.Fatalf("sites = %+v, want the two domains only", g.Sites)
	}
	for _, ref := range g.Sites {
		if ref.Auto || ref.TLS || ref.NodeID != n.ID {
			t.Fatalf("site ref before deploying: %+v", ref)
		}
	}

	// Deploying a row turns TLS and the automatic certificate on for its sites.
	deployed := []core.NginxSite{site("s1", "www.example.com"), site("s2", "api.example.com")}
	for i := range deployed {
		deployed[i].Listens = append(deployed[i].Listens, core.NginxListen{Port: 443, TLS: true})
		deployed[i].TLS = &core.NginxTLS{Auto: true}
	}
	view = nginxGroupResp{}
	if code := c.do(http.MethodPut, "/api/nginx/node?id="+n.ID, core.NginxConfig{Enabled: true, Sites: deployed}, &view); code != 200 {
		t.Fatalf("put deployed node: %d %+v", code, view)
	}
	if len(view.CertGroups) != 1 || len(view.CertGroups[0].Sites) != 2 {
		t.Fatalf("groups after deploy = %+v", view.CertGroups)
	}
	for _, ref := range view.CertGroups[0].Sites {
		if !ref.Auto || !ref.TLS {
			t.Fatalf("site ref after deploying: %+v", ref)
		}
	}
}
