package core

import (
	"reflect"
	"strings"
	"testing"
)

const sampleConf = `# hand-written on the box
worker_processes auto;

http {
    include       mime.types;
    default_type  application/octet-stream;

    upstream app_backend {
        server 127.0.0.1:9000;
    }

    server {
        listen 80 default_server;
        server_name shop.example.com www.shop.example.com;
        location / {
            proxy_pass http://app_backend;
        }
    }

    server {
        listen [::]:443 ssl http2;
        server_name api.example.com;
        ssl_certificate /etc/letsencrypt/live/api/fullchain.pem;
        ssl_certificate_key /etc/letsencrypt/live/api/privkey.pem;
        root /var/www/api;
        location /v1/ {
            grpc_pass grpc://127.0.0.1:9090;
        }
    }
}
`

// Only blocks written directly inside http{} count: an upstream's "server
// host:port;" line has no braces and must not be mistaken for a vhost.
func TestExtractServerBlocks(t *testing.T) {
	blocks := ExtractServerBlocks(sampleConf)
	if len(blocks) != 2 {
		t.Fatalf("want 2 server blocks, got %d: %#v", len(blocks), blocks)
	}
	if !strings.HasPrefix(strings.TrimSpace(blocks[0]), "server {") {
		t.Fatalf("block 0 does not start at the server keyword: %q", blocks[0])
	}
	if !strings.Contains(blocks[0], "server_name shop.example.com") {
		t.Fatalf("block 0 lost its body: %q", blocks[0])
	}
	if !strings.Contains(blocks[1], "grpc_pass grpc://127.0.0.1:9090;") {
		t.Fatalf("block 1 lost its body: %q", blocks[1])
	}
	if strings.Contains(blocks[1], "upstream") {
		t.Fatalf("block 1 swallowed the upstream: %q", blocks[1])
	}
}

// A server{} inside stream{} is a TCP proxy, not a vhost; lifting it into the
// http block would break the config.
func TestExtractServerBlocksIgnoresStream(t *testing.T) {
	conf := `stream {
    server {
        listen 3306;
        proxy_pass 10.0.0.2:3306;
    }
}
http {
    server {
        listen 80;
        server_name web.example.com;
    }
}`
	blocks := ExtractServerBlocks(conf)
	if len(blocks) != 1 || !strings.Contains(blocks[0], "web.example.com") {
		t.Fatalf("want only the http vhost, got %#v", blocks)
	}
}

// Two defaults on one port make `nginx -t` reject the whole tree, and the
// managed config already owns the default server.
func TestStripDefaultServer(t *testing.T) {
	in := `server {
    listen 80 default_server;
    listen [::]:80 default ipv6only=on;
    listen 443 ssl;
    server_name a.example;
}`
	out := StripDefaultServer(in)
	if strings.Contains(out, "default_server") || strings.Contains(out, " default ") {
		t.Fatalf("default tokens survived: %q", out)
	}
	for _, want := range []string{"listen 80;", "listen [::]:80 ipv6only=on;", "listen 443 ssl;"} {
		if !strings.Contains(out, want) {
			t.Fatalf("lost %q in %q", want, out)
		}
	}
}

// An adopted vhost that says `proxy_pass http://lightsail_backend` only works if
// the upstream comes along; importing the server blocks alone made nginx answer
// `host not found in upstream`.
func TestExtractSharedBlocks(t *testing.T) {
	snips := ExtractSharedBlocks(sampleConf)
	joined := strings.Join(snips, "\n")
	if !strings.Contains(joined, "upstream app_backend") {
		t.Fatalf("upstream not lifted out: %q", joined)
	}
	if !strings.Contains(joined, "server 127.0.0.1:9000;") {
		t.Fatalf("upstream body lost: %q", joined)
	}
	if strings.Contains(joined, "server_name") || strings.Contains(joined, "proxy_pass") {
		t.Fatalf("vhost content leaked into the shared block: %q", joined)
	}
	if key := SharedKey("upstream app_backend {\n server 127.0.0.1:9000;\n}"); key != "upstream app_backend" {
		t.Fatalf("SharedKey = %q", key)
	}
}

func TestExtractSharedBlocksDirectives(t *testing.T) {
	conf := `http {
    log_format main '$remote_addr - $request';
    limit_req_zone $binary_remote_addr zone=one:10m rate=1r/s;
    proxy_cache_path /var/cache/nginx levels=1:2 keys_zone=cache1:10m;
    server {
        listen 80;
        server_name a.example;
        limit_req zone=one burst=5;
    }
}`
	snips := ExtractSharedBlocks(conf)
	joined := strings.Join(snips, "\n")
	for _, want := range []string{"log_format main", "limit_req_zone", "proxy_cache_path"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "limit_req zone=one") {
		t.Fatalf("server-level directive lifted out: %q", joined)
	}
}

// The distro's *_temp_path points into /var/lib/nginx, which nginx chowns to its
// worker user; when that fails the whole config is refused with
// `chown(...) failed (1: Operation not permitted)`.
func TestStripTempPaths(t *testing.T) {
	in := `server {
    client_body_temp_path /var/lib/nginx/body;
    proxy_temp_path /var/lib/nginx/proxy 1 2;
    server_name a.example;
    location / { proxy_pass http://127.0.0.1:8080; }
}`
	out := StripTempPaths(in)
	if strings.Contains(out, "/var/lib/nginx") {
		t.Fatalf("temp paths survived: %q", out)
	}
	for _, want := range []string{"server_name a.example;", "proxy_pass http://127.0.0.1:8080;"} {
		if !strings.Contains(out, want) {
			t.Fatalf("lost %q in %q", want, out)
		}
	}
}

func TestSummarizeNginxConfig(t *testing.T) {
	servers, ports, tls, targets := SummarizeNginxConfig(sampleConf)
	if !reflect.DeepEqual(servers, []string{"shop.example.com", "www.shop.example.com", "api.example.com"}) {
		t.Fatalf("servers = %#v", servers)
	}
	if !reflect.DeepEqual(ports, []int{80, 443}) {
		t.Fatalf("ports = %#v", ports)
	}
	if !tls {
		t.Fatal("443 ssl should mark the file as TLS")
	}
	if !reflect.DeepEqual(targets, []string{"app_backend", "/var/www/api", "127.0.0.1:9090"}) {
		t.Fatalf("targets = %#v", targets)
	}
}

func TestSummarizeListensForms(t *testing.T) {
	cases := map[string]int{
		"80;":                   80,
		"443 ssl;":              443,
		"[::]:8080;":            8080,
		"127.0.0.1:9001;":       9001,
		"8443 ssl http2;":       8443,
		"unix:/run/t.sock;":     0,
		"listen 70000;":         0,
		"[::]:443 ssl default;": 443,
	}
	for line, want := range cases {
		_, ports, _, _ := SummarizeNginxConfig("server {\n    listen " + line + "\n}")
		got := 0
		if len(ports) > 0 {
			got = ports[0]
		}
		if got != want {
			t.Fatalf("listen %q → %d, want %d", line, got, want)
		}
	}
}

// The distro's stock welcome page would fight the managed sites for :80.
func TestIsPlaceholderSite(t *testing.T) {
	if !IsPlaceholderSite("/etc/nginx/sites-available/default", []string{"_"}) {
		t.Fatal("default site with server_name _ should be skipped")
	}
	if !IsPlaceholderSite("/etc/nginx/conf.d/default.conf", nil) {
		t.Fatal("default.conf without server_name should be skipped")
	}
	if IsPlaceholderSite("/etc/nginx/sites-enabled/default", []string{"shop.example.com"}) {
		t.Fatal("a real vhost named default must be kept")
	}
	if IsPlaceholderSite("/etc/nginx/conf.d/shop.conf", []string{"_"}) {
		t.Fatal("only files named default are placeholders")
	}
}

// The generated main config has to load the adopted files, otherwise adopting a
// machine would silently drop every site it served.
func TestRenderIncludesImportedDir(t *testing.T) {
	out, err := RenderNginx(&NginxConfig{Enabled: true, Sites: []NginxSite{baseSite()}}, nil, nil, "card-a")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	main := out.Files[NginxConf]
	if !strings.Contains(main, "include "+NginxImportedDir+"/*.conf;") {
		t.Fatalf("main config does not include adopted vhosts:\n%s", main)
	}
}
