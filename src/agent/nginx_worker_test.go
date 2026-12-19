package agent

import (
	"strings"
	"testing"
)

const mainConfStub = `# managed by lasitan-cluster
worker_processes auto;
error_log /var/log/x/error.log warn;

events {
    worker_connections 4096;
}

http {
    include /etc/lasitan/nginx/sites/*.conf;
}
`

func TestInjectWorkerUser(t *testing.T) {
	out := injectWorkerUser(mainConfStub, "user root;\n")
	want := "worker_processes auto;\nuser root;\n"
	if !strings.Contains(out, want) {
		t.Fatalf("directive not placed after worker_processes:\n%s", out)
	}
	if strings.Count(out, "user root;") != 1 {
		t.Fatalf("directive written %d times", strings.Count(out, "user root;"))
	}
}

func TestInjectWorkerUserSkipsWhenEmpty(t *testing.T) {
	if out := injectWorkerUser(mainConfStub, ""); out != mainConfStub {
		t.Fatalf("config rewritten without a directive:\n%s", out)
	}
}

func TestInjectWorkerUserKeepsExisting(t *testing.T) {
	body := "user www-data;\n" + mainConfStub
	if out := injectWorkerUser(body, "user root;\n"); out != body {
		t.Fatalf("existing user line replaced:\n%s", out)
	}
}

// The retry path must only fire on the chown failure, not on any other reason a
// config test can fail.
func TestNeedsWorkerFallback(t *testing.T) {
	cases := []struct {
		msg  string
		want bool
	}{
		{`nginx -t: chown("/etc/lasitan/nginx/tmp/client_body", 65534) failed (1: Operation not permitted)`, true},
		{`nginx -t: host not found in upstream "lightsail_backend" in /etc/lasitan/nginx/imported/01-x.conf:40`, false},
		{`nginx -t: [emerg] invalid server_name "嘿华-开发" in /etc/lasitan/nginx/sites/a.conf:3`, false},
		{`nginx -t: chown("/etc/lasitan/nginx/tmp/proxy", 65534) failed (2: No such file or directory)`, false},
	}
	for _, c := range cases {
		if got := needsWorkerFallback(c.msg); got != c.want {
			t.Fatalf("needsWorkerFallback(%q) = %v, want %v", c.msg, got, c.want)
		}
	}
}
