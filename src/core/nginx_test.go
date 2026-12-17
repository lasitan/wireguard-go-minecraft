package core

import (
	"strings"
	"testing"
)

func tlsCfg(port int) NginxCert {
	return NginxCert{ID: "c1", Name: "example", CertPEM: "CERT", KeyPEM: "KEY"}
}

func baseSite() NginxSite {
	return NginxSite{
		ID:      "s1",
		Name:    "a.example",
		Enabled: true,
		Listens: []NginxListen{{Port: 80}},
		WS:      NginxWS{Enabled: true, Compression: "on", ReadTimeout: "70s"},
		GRPC:    NginxGRPC{Enabled: true, ReadTimeout: "30s", BufferSize: "4k"},
		HTTP:    NginxHTTP{ClientMaxBodySize: "16m", Gzip: true, GzipCompLevel: "5"},
		Locations: []NginxLocation{
			{ID: "l1", Path: "/", Kind: "proxy", Target: "127.0.0.1:8080"},
			{ID: "l2", Path: "/api", Kind: "grpc", Target: "127.0.0.1:9090"},
		},
	}
}

// A plain :80 site must not carry a certificate — the UI blocks it and the
// server-side validation must agree.
func TestValidateRejectsCertOnPlain80(t *testing.T) {
	cfg := &NginxConfig{Enabled: true, Sites: []NginxSite{baseSite()}}
	cfg.Sites[0].TLS = &NginxTLS{CertID: "c1"}
	if err := ValidateNginxConfig(cfg); err == nil {
		t.Fatal("expected error for certificate without TLS listen")
	} else if !strings.Contains(err.Error(), "TLS listen port") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRenderIncludesWSGRPCHTTP(t *testing.T) {
	s := baseSite()
	s.Listens = append(s.Listens, NginxListen{Port: 443, TLS: true, HTTP2: true})
	s.TLS = &NginxTLS{CertID: "c1"}
	cfg := &NginxConfig{Enabled: true, Sites: []NginxSite{s}}
	out, err := RenderNginx(cfg, map[string]NginxCert{"c1": tlsCfg(443)}, nil, "mother-a")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	site := out.Files[NginxSitesDir+"/s1.conf"]
	if site == "" {
		t.Fatal("site file missing")
	}
	for _, want := range []string{
		"listen 80;",
		"listen 443 ssl http2;",
		"ssl_certificate " + NginxCertsDir + "/c1.crt;",
		"proxy_set_header Upgrade $http_upgrade;",
		"proxy_set_header Sec-WebSocket-Extensions $http_sec_websocket_extensions;",
		"proxy_read_timeout 70s;",
		"grpc_pass grpc://127.0.0.1:9090;",
		"grpc_buffer_size 4k;",
		"client_max_body_size 16m;",
		"gzip_comp_level 5;",
	} {
		if !strings.Contains(site, want) {
			t.Errorf("site config missing %q\n%s", want, site)
		}
	}
	if len(out.Certs) != 1 || out.Certs[0].ID != "c1" {
		t.Fatalf("expected cert c1 shipped, got %+v", out.Certs)
	}
	if out.Hash == "" {
		t.Fatal("hash must be set")
	}
	again, err := RenderNginx(cfg, map[string]NginxCert{"c1": tlsCfg(443)}, nil, "mother-a")
	if err != nil || again.Hash != out.Hash {
		t.Fatalf("render must be deterministic: %v %s vs %s", err, out.Hash, again.Hash)
	}
}

func TestRenderUnknownCertFails(t *testing.T) {
	s := baseSite()
	s.Listens = append(s.Listens, NginxListen{Port: 443, TLS: true})
	s.TLS = &NginxTLS{CertID: "missing"}
	if _, err := RenderNginx(&NginxConfig{Enabled: true, Sites: []NginxSite{s}}, nil, nil, "m"); err == nil {
		t.Fatal("expected unknown-certificate error")
	}
}

// Directive injection through a user field must be rejected, not sanitized into
// something that still parses as config.
func TestValidateRejectsInjection(t *testing.T) {
	s := baseSite()
	s.Name = "a.example; include /etc/passwd"
	if err := ValidateNginxConfig(&NginxConfig{Enabled: true, Sites: []NginxSite{s}}); err == nil {
		t.Fatal("expected server_name rejection")
	}
	s = baseSite()
	s.Locations[0].Target = "127.0.0.1:8080;\n}\nserver { listen 81"
	if err := ValidateNginxConfig(&NginxConfig{Enabled: true, Sites: []NginxSite{s}}); err == nil {
		t.Fatal("expected target rejection")
	}
}

func TestDisabledRendersNoFiles(t *testing.T) {
	out, err := RenderNginx(&NginxConfig{Enabled: false}, nil, nil, "m")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if out.Enabled || len(out.Files) != 0 {
		t.Fatalf("disabled config must render nothing: %+v", out)
	}
}

// Automatic TLS is delegated to the card: no library cert is shipped, the site
// points at the card-local ACME path and the domain set travels alongside.
func TestRenderAutoTLS(t *testing.T) {
	s := baseSite()
	s.Name = "a.example.com www.a.example.com"
	s.Listens = []NginxListen{{Port: 443, TLS: true, HTTP2: true}}
	s.TLS = &NginxTLS{Auto: true}
	out, err := RenderNginx(&NginxConfig{Enabled: true, Sites: []NginxSite{s}},
		nil, &NginxAcme{Enabled: true, RenewBeforeDays: 30}, "card-a")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	site := out.Files[NginxSitesDir+"/s1.conf"]
	for _, want := range []string{
		"ssl_certificate " + NginxCertsDir + "/acme/a.example.com.crt;",
		"ssl_certificate_key " + NginxCertsDir + "/acme/a.example.com.key;",
		"server_name a.example.com www.a.example.com;",
	} {
		if !strings.Contains(site, want) {
			t.Errorf("site config missing %q\n%s", want, site)
		}
	}
	if len(out.Certs) != 0 {
		t.Fatalf("auto site must not ship library certs: %+v", out.Certs)
	}
	if len(out.AcmeDomains) != 1 || len(out.AcmeDomains[0].Domains) != 2 {
		t.Fatalf("acme requests: %+v", out.AcmeDomains)
	}
	// The catch-all + per-site challenge location must be rendered when ACME
	// is on, so HTTP-01 works no matter which server block answers.
	for _, want := range []string{"/.well-known/acme-challenge/", NginxAcmeWebroot} {
		if !strings.Contains(site, want) {
			t.Errorf("site config missing challenge location %q", want)
		}
	}
	if !strings.Contains(out.Files[NginxConf], "listen 80 default_server;") {
		t.Error("main config missing the ACME catch-all server")
	}
}

// HTTP-01 cannot validate wildcards, and auto TLS without an ACME policy would
// silently produce a config that never renews.
func TestRenderAutoTLSRejectsWildcardAndMissingPolicy(t *testing.T) {
	s := baseSite()
	s.Listens = []NginxListen{{Port: 443, TLS: true}}
	s.TLS = &NginxTLS{Auto: true}
	s.Name = "*.example.com"
	if _, err := RenderNginx(&NginxConfig{Enabled: true, Sites: []NginxSite{s}},
		nil, &NginxAcme{Enabled: true}, "m"); err == nil {
		t.Fatal("expected wildcard rejection")
	}
	s.Name = "a.example.com"
	if _, err := RenderNginx(&NginxConfig{Enabled: true, Sites: []NginxSite{s}},
		nil, nil, "m"); err == nil {
		t.Fatal("expected missing-ACME error")
	}
}
