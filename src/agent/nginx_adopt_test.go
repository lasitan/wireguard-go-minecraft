package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A card that already ran its own nginx must keep serving its sites after
// Lasitan takes over: every loaded file is copied into the managed tree, the
// stock welcome page is dropped, and default_server is stripped so the managed
// default server can exist.
func TestImportForeignInto(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(t.TempDir(), "imported")
	write := func(rel, body string) {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0640); err != nil {
			t.Fatal(err)
		}
	}
	write("nginx.conf", `user www-data;
http {
    include /etc/nginx/conf.d/*.conf;
    server {
        listen 80 default_server;
        server_name inline.example.com;
        location / { proxy_pass http://127.0.0.1:7000; }
    }
}`)
	write("conf.d/shop.conf", `server {
    listen 443 ssl;
    server_name shop.example.com;
    location / { proxy_pass http://127.0.0.1:7100; }
}`)
	write("sites-enabled/api.conf", `server {
    listen 8080;
    server_name api.example.com;
    root /var/www/api;
}`)
	// The distro welcome page would grab :80 back; it must not be imported.
	write("conf.d/default.conf", `server {
    listen 80 default_server;
    server_name _;
    root /usr/share/nginx/html;
}`)
	// Disabled sites live in sites-available and are never loaded.
	write("sites-available/off.conf", `server {
    listen 80;
    server_name off.example.com;
}`)

	sites, sig, err := importForeignInto(root, dest)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if sig == "" {
		t.Fatal("signature must change when sources exist")
	}
	var names, servers []string
	for _, s := range sites {
		names = append(names, s.Name)
		servers = append(servers, s.Servers...)
	}
	got := strings.Join(servers, ",")
	for _, want := range []string{"shop.example.com", "api.example.com", "inline.example.com"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %q", want, got)
		}
	}
	for _, unwanted := range []string{"off.example.com", "_"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("imported %s, which the machine does not serve: %q", unwanted, got)
		}
	}

	files, err := os.ReadDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(sites) {
		t.Fatalf("wrote %d files for %d sites", len(files), len(sites))
	}
	for _, f := range files {
		body, err := os.ReadFile(filepath.Join(dest, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "default_server") {
			t.Fatalf("%s still carries default_server", f.Name())
		}
		if !strings.Contains(string(body), "# imported from ") {
			t.Fatalf("%s lost its source header", f.Name())
		}
	}

	// Second pass with the same sources must not change anything (the caller
	// compares signatures to skip a rewrite).
	again, sig2, err := importForeignInto(root, dest)
	if err != nil {
		t.Fatal(err)
	}
	if sig2 != sig || len(again) != len(sites) {
		t.Fatalf("import is not idempotent: sig %s vs %s, %d vs %d sites", sig, sig2, len(again), len(sites))
	}

	// Removing a file on the machine prunes it from the managed tree.
	if err := os.Remove(filepath.Join(root, "conf.d", "shop.conf")); err != nil {
		t.Fatal(err)
	}
	after, sig3, err := importForeignInto(root, dest)
	if err != nil {
		t.Fatal(err)
	}
	if sig3 == sig {
		t.Fatal("signature must change when a source disappears")
	}
	for _, s := range after {
		if strings.Contains(strings.Join(s.Servers, " "), "shop.example.com") {
			t.Fatal("removed site is still imported")
		}
	}
	if left, err := os.ReadDir(dest); err == nil && len(left) != len(after) {
		t.Fatalf("stale files left behind: %d files for %d sites", len(left), len(after))
	}
}

func TestImportForeignIntoEmptyRoot(t *testing.T) {
	sites, sig, err := importForeignInto(t.TempDir(), filepath.Join(t.TempDir(), "imported"))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if len(sites) != 0 || sig != "" {
		t.Fatalf("empty root produced %d sites / sig %q", len(sites), sig)
	}
}
