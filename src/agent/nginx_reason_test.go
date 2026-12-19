package agent

import (
	"strings"
	"testing"
)

// `nginx -t` puts the reason on the [emerg] line and ends with a line that only
// says the file "test failed". Reporting the last line hides the only useful
// information, which is what operators saw before.
func TestNginxReasonPrefersEmergLine(t *testing.T) {
	out := "nginx: [emerg] \"proxy_read_timeout\" directive is duplicate in /etc/lasitan/nginx/sites/s1.conf:25\n" +
		"nginx: configuration file /etc/lasitan/nginx/nginx.conf test failed\n"
	got := nginxReason(out)
	if !strings.Contains(got, "directive is duplicate") || strings.Contains(got, "test failed") {
		t.Fatalf("want the emerg line, got %q", got)
	}
	if !strings.HasPrefix(got, "[emerg]") {
		t.Fatalf("want the nginx tag kept, got %q", got)
	}
}

func TestNginxReasonFallsBackToFirstMeaningfulLine(t *testing.T) {
	out := "nginx: [warn] conflicting server name \"a\" on 0.0.0.0:80, ignored\n" +
		"nginx: [error] open() \"/run/lasitan-nginx.pid\" failed (13: Permission denied)\n" +
		"nginx: configuration file /etc/lasitan/nginx/nginx.conf test failed\n"
	got := nginxReason(out)
	if !strings.Contains(got, "[error]") || strings.Contains(got, "test failed") {
		t.Fatalf("want the error line, got %q", got)
	}
}

func TestNginxReasonHandlesEmptyOutput(t *testing.T) {
	if got := nginxReason("  \n\n"); got == "" {
		t.Fatal("must always return something to show")
	}
}
