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
