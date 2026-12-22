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

// Deleting an adopted site produces no file change, so the deletion itself must
// move the hash — otherwise the card never re-renders and the site comes back.
func TestRenderHashesImportDeleted(t *testing.T) {
	cfg := &NginxConfig{Enabled: true, Sites: []NginxSite{baseSite()}}
	base, err := RenderNginx(cfg, nil, nil, "card")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ImportDeleted = []string{"  /etc/nginx/conf.d/a.conf  ", "", "/etc/nginx/nginx.conf#2", "/etc/nginx/conf.d/a.conf"}
	withDel, err := RenderNginx(cfg, nil, nil, "card")
	if err != nil {
		t.Fatal(err)
	}
	if withDel.Hash == base.Hash {
		t.Fatal("hash unchanged by importDeleted")
	}
	want := []string{"/etc/nginx/conf.d/a.conf", "/etc/nginx/nginx.conf#2"}
	if len(withDel.ImportDeleted) != len(want) {
		t.Fatalf("cleaned keys %v, want %v", withDel.ImportDeleted, want)
	}
	for i := range want {
		if withDel.ImportDeleted[i] != want[i] {
			t.Fatalf("cleaned keys %v, want %v", withDel.ImportDeleted, want)
		}
	}
	// Order of the same deletions must not matter: two UIs may send them
	// differently and the hash has to stay identical.
	cfg.ImportDeleted = []string{"/etc/nginx/nginx.conf#2", "/etc/nginx/conf.d/a.conf"}
	again, err := RenderNginx(cfg, nil, nil, "card")
	if err != nil {
		t.Fatal(err)
	}
	if again.Hash != withDel.Hash {
		t.Fatalf("hash depends on delete order: %s vs %s", withDel.Hash, again.Hash)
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

// The WS read/send timeouts are the same directives as the HTTP ones. When both
// are set, nginx refuses the whole file with
// `"proxy_read_timeout" directive is duplicate`, which is exactly the failure an
// operator cannot diagnose from `nginx -t` output alone.
func TestRenderWSAndHTTPTimeoutsDoNotDuplicate(t *testing.T) {
	s := baseSite()
	s.WS = NginxWS{Enabled: true, ReadTimeout: "80s", SendTimeout: "90s"}
	s.HTTP = NginxHTTP{ProxyReadTimeout: "60s", ProxySendTimeout: "61s"}
	out, err := RenderNginx(&NginxConfig{Enabled: true, Sites: []NginxSite{s}}, nil, nil, "m")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	site := out.Files[NginxSitesDir+"/s1.conf"]
	loc := site[strings.Index(site, "location / {"):]
	loc = loc[:strings.Index(loc, "\n    }")]
	if n := strings.Count(loc, "proxy_read_timeout"); n != 1 {
		t.Fatalf("proxy_read_timeout written %d times in one location\n%s", n, loc)
	}
	if n := strings.Count(loc, "proxy_send_timeout"); n != 1 {
		t.Fatalf("proxy_send_timeout written %d times in one location\n%s", n, loc)
	}
	// The WS value wins: it is the one that describes the upgrade traffic.
	if !strings.Contains(loc, "proxy_read_timeout 80s;") || !strings.Contains(loc, "proxy_send_timeout 90s;") {
		t.Fatalf("ws timeouts must win over the site HTTP ones\n%s", loc)
	}
}

// The generated main config must own its temp paths; leaving them to the distro
// default makes nginx chown /var/lib/nginx when it starts, which fails with
// `chown(...) failed (1: Operation not permitted)` for an unprivileged agent.
func TestRenderOwnsTempPaths(t *testing.T) {
	out, err := RenderNginx(&NginxConfig{Enabled: true, Sites: []NginxSite{baseSite()}}, nil, nil, "m")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	main := out.Files[NginxConf]
	for _, name := range []string{
		"client_body_temp_path", "proxy_temp_path", "fastcgi_temp_path",
		"uwsgi_temp_path", "scgi_temp_path",
	} {
		want := name + " " + NginxTmpDir + "/"
		if !strings.Contains(main, want) {
			t.Fatalf("main config does not own %s\n%s", name, main)
		}
	}
	httpAt := strings.Index(main, "\nhttp {")
	closeAt := strings.LastIndex(main, "\n}")
	if p := strings.Index(main, "client_body_temp_path"); p < httpAt || p > closeAt {
		t.Fatalf("temp paths must sit inside http{}:\n%s", main)
	}
}

// The ACME catch-all has to live inside `http`; a top-level `server` makes
// nginx refuse the whole config ("server" directive is not allowed here).
func TestRenderAcmeCatchAllInsideHTTP(t *testing.T) {
	s := baseSite()
	out, err := RenderNginx(&NginxConfig{Enabled: true, Sites: []NginxSite{s}},
		nil, &NginxAcme{Enabled: true, Email: "a@b.c"}, "m")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	main := out.Files[NginxConf]
	if strings.Count(main, "default_server") != 1 {
		t.Fatalf("expected exactly one ACME catch-all\n%s", main)
	}
	// Everything after the last closing brace at column 0 is outside http.
	tail := main[strings.LastIndex(main, "\n}"):]
	if strings.Contains(tail, "server {") {
		t.Fatalf("ACME catch-all rendered outside the http block\n%s", main)
	}
	if strings.Count(main, "listen 80 default_server;") != 1 {
		t.Fatalf("ACME catch-all must listen on :80 once\n%s", main)
	}
}

// Two locations with the same match+path, or one port twice, are refused by
// nginx as a whole file; catch them before they reach the card.
func TestValidateRejectsDuplicateListenAndLocation(t *testing.T) {
	s := baseSite()
	s.Listens = []NginxListen{{Port: 80}, {Port: 80, TLS: false}}
	if err := ValidateNginxConfig(&NginxConfig{Enabled: true, Sites: []NginxSite{s}}); err == nil {
		t.Fatal("expected duplicate port rejection")
	}
	s = baseSite()
	s.Locations = append(s.Locations, NginxLocation{ID: "l3", Path: "/", Kind: "proxy", Target: "127.0.0.1:8081"})
	if err := ValidateNginxConfig(&NginxConfig{Enabled: true, Sites: []NginxSite{s}}); err == nil {
		t.Fatal("expected duplicate location rejection")
	}
}

// nginx answers `invalid value "TLSv1.9"` and refuses the whole config, so an
// unknown protocol must never reach the file.
func TestValidateRejectsUnknownSSLProtocol(t *testing.T) {
	s := baseSite()
	s.Listens = []NginxListen{{Port: 443, TLS: true}}
	s.TLS = &NginxTLS{CertID: "c1", Protocols: "TLSv1.2 TLSv1.9"}
	if err := ValidateNginxConfig(&NginxConfig{Enabled: true, Sites: []NginxSite{s}}); err == nil {
		t.Fatal("expected unknown protocol rejection")
	}
	s.TLS.Protocols = "TLSv1.2 TLSv1.3"
	if err := ValidateNginxConfig(&NginxConfig{Enabled: true, Sites: []NginxSite{s}}); err != nil {
		t.Fatalf("known protocols rejected: %v", err)
	}
}

// Two ids that sanitize to the same file name would silently overwrite one
// another in sites/.
func TestValidateRejectsSiteFileCollision(t *testing.T) {
	a := baseSite()
	a.ID = "site/1"
	b := baseSite()
	b.ID = "site1"
	b.Name = "b.example"
	b.Listens = []NginxListen{{Port: 8080}}
	if err := ValidateNginxConfig(&NginxConfig{Enabled: true, Sites: []NginxSite{a, b}}); err == nil {
		t.Fatal("expected file name collision rejection")
	}
}

// Values nginx answers with `invalid value` take the whole configuration down.
func TestValidateRejectsValuesNginxWouldRefuse(t *testing.T) {
	cases := []struct {
		name  string
		patch func(*NginxSite)
		ok    bool
	}{
		{"gzip level 12", func(s *NginxSite) { s.HTTP.GzipCompLevel = "12" }, false},
		{"gzip level 0", func(s *NginxSite) { s.HTTP.GzipCompLevel = "0" }, false},
		{"gzip level 9", func(s *NginxSite) { s.HTTP.GzipCompLevel = "9" }, true},
		{"timeout overflows ms", func(s *NginxSite) { s.HTTP.ProxyReadTimeout = "99999h" }, false},
		{"timeout in range", func(s *NginxSite) { s.HTTP.ProxyReadTimeout = "600s" }, true},
		{"ws timeout overflows", func(s *NginxSite) { s.WS.ReadTimeout = "99999d" }, false},
	}
	for _, c := range cases {
		s := baseSite()
		c.patch(&s)
		err := ValidateNginxConfig(&NginxConfig{Enabled: true, Sites: []NginxSite{s}})
		if c.ok && err != nil {
			t.Fatalf("%s: rejected a valid value: %v", c.name, err)
		}
		if !c.ok && err == nil {
			t.Fatalf("%s: accepted a value nginx would refuse", c.name)
		}
	}
}
