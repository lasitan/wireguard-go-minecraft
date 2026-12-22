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

	sites, sig, err := importForeignInto(root, dest, nil)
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
	again, sig2, err := importForeignInto(root, dest, nil)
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
	after, sig3, err := importForeignInto(root, dest, nil)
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
	sites, sig, err := importForeignInto(t.TempDir(), filepath.Join(t.TempDir(), "imported"), nil)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if len(sites) != 0 || sig != "" {
		t.Fatalf("empty root produced %d sites / sig %q", len(sites), sig)
	}
}

// An adopted site belongs to the project after the import: deleting it in the
// panel must keep it out on every later sync, and must not touch the others.
func TestImportKeepsDeletedSitesOut(t *testing.T) {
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
	write("nginx.conf", `http {
    server {
        listen 80;
        server_name inline.example.com;
        location / { proxy_pass http://127.0.0.1:7000; }
    }
    server {
        listen 81;
        server_name second.example.com;
        location / { proxy_pass http://127.0.0.1:7001; }
    }
}`)
	write("conf.d/shop.conf", `server {
    listen 443 ssl;
    server_name shop.example.com;
    location / { proxy_pass http://127.0.0.1:7100; }
}`)

	sites, sig, err := importForeignInto(root, dest, nil)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	names := map[string]string{}
	for _, s := range sites {
		names[strings.Join(s.Servers, ",")] = s.Source
	}
	shopKey := names["shop.example.com"]
	secondKey := names["second.example.com"]
	if shopKey == "" || secondKey == "" {
		t.Fatalf("import keys not reported: %v", names)
	}

	// Delete one file-backed site and one inline block, keeping the other block.
	deleted := []string{shopKey, secondKey}
	after, sig2, err := importForeignInto(root, dest, deleted)
	if err != nil {
		t.Fatalf("import after delete: %v", err)
	}
	if sig2 == sig {
		t.Fatal("signature must change when an adopted source is deleted")
	}
	var kept []string
	for _, s := range after {
		kept = append(kept, strings.Join(s.Servers, ","))
	}
	if !strings.Contains(strings.Join(kept, " "), "inline.example.com") {
		t.Fatalf("deleting one inline block removed the others: %v", kept)
	}
	for _, gone := range []string{"shop.example.com", "second.example.com"} {
		if strings.Contains(strings.Join(kept, " "), gone) {
			t.Fatalf("%s came back after deletion: %v", gone, kept)
		}
	}
	// The files of the deleted sites are gone from the managed tree, so nginx no
	// longer serves them.
	left, err := os.ReadDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != len(after) {
		t.Fatalf("%d files left for %d live sites", len(left), len(after))
	}

	// Importing again with the same delete list changes nothing (idempotent).
	_, sig3, err := importForeignInto(root, dest, deleted)
	if err != nil {
		t.Fatal(err)
	}
	if sig3 != sig2 {
		t.Fatalf("repeat import not stable: %s vs %s", sig2, sig3)
	}
}

// File names must not shift when another adopted source appears or disappears,
// otherwise a delete list keyed by source would keep hitting different files.
func TestImportFileNamesAreStable(t *testing.T) {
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
	write("conf.d/b.conf", "server { listen 8080; server_name b.example; }")
	first, _, err := importForeignInto(root, dest, nil)
	if err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	for _, s := range first {
		before[s.Source] = s.Name
	}
	// A file sorting before the existing one used to renumber everything.
	write("conf.d/a.conf", "server { listen 8081; server_name a.example; }")
	second, _, err := importForeignInto(root, dest, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range second {
		if want, ok := before[s.Source]; ok && s.Name != want {
			t.Fatalf("%s renamed %s → %s after another file appeared", s.Source, want, s.Name)
		}
	}
}

// An adopted vhost that proxies to a named upstream only loads if the upstream
// block comes along. nginx.conf keeps those inline, and importing server blocks
// alone produced `host not found in upstream "lightsail_backend"`.
func TestImportBringsAdoptedUpstreams(t *testing.T) {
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
	write("nginx.conf", `http {
    upstream lightsail_backend {
        server 127.0.0.1:7000;
    }
    server {
        listen 80 default_server;
        server_name cloud.lasitan.com;
        location / { proxy_pass http://lightsail_backend; }
    }
}`)
	// A temp path in the adopted file points at /var/lib/nginx, which nginx tries
	// to chown and fails on; it must not survive the import.
	write("conf.d/cloud.conf", `server {
    listen 443 ssl;
    client_body_temp_path /var/lib/nginx/body;
    server_name cloud.lasitan.com;
    location / { proxy_pass http://lightsail_backend; }
}`)

	sites, _, err := importForeignInto(root, dest, nil)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	shared, err := os.ReadFile(filepath.Join(dest, sharedFileName))
	if err != nil {
		t.Fatalf("shared definitions not written: %v", err)
	}
	if !strings.Contains(string(shared), "upstream lightsail_backend") {
		t.Fatalf("upstream lost: %s", shared)
	}
	if strings.Count(string(shared), "upstream lightsail_backend") != 1 {
		t.Fatalf("upstream defined twice: %s", shared)
	}
	for _, s := range sites {
		if s.Name == sharedFileName {
			t.Fatal("shared file must not be listed as a site")
		}
		body, err := os.ReadFile(filepath.Join(dest, s.Name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "/var/lib/nginx") {
			t.Fatalf("%s still points at a distro temp path", s.Name)
		}
	}
}

// The same upstream already defined by an imported file must not be copied into
// the shared file: nginx refuses duplicate upstream names.
func TestImportDoesNotDuplicateUpstreams(t *testing.T) {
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
	write("nginx.conf", `http {
    upstream api_backend {
        server 127.0.0.1:8000;
    }
    server { listen 80; server_name a.example; }
}`)
	// This file already defines the upstream itself, so importing it plus the
	// shared copy would define the name twice.
	write("conf.d/api.conf", `upstream api_backend {
    server 127.0.0.1:8000;
}
server {
    listen 8081;
    server_name api.example;
    location / { proxy_pass http://api_backend; }
}`)

	if _, _, err := importForeignInto(root, dest, nil); err != nil {
		t.Fatalf("import: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, sharedFileName)); err == nil {
		body, _ := os.ReadFile(filepath.Join(dest, sharedFileName))
		if strings.Contains(string(body), "api_backend") {
			t.Fatalf("duplicate upstream copied into shared file: %s", body)
		}
	}
}
