//go:build !windows

package agent

import (
	"reflect"
	"testing"
)

// A LISTEN row for :80 yields the processes holding it; a row for :8080 must not
// be mistaken for :80.
func TestParseSSListeners(t *testing.T) {
	out := "LISTEN 0 511 0.0.0.0:80 0.0.0.0:* users:((\"nginx\",pid=901,fd=6),(\"nginx\",pid=877,fd=6))\n" +
		"LISTEN 0 511 [::]:80 [::]:* users:((\"nginx\",pid=901,fd=7))\n" +
		"LISTEN 0 4096 127.0.0.1:8080 0.0.0.0:* users:((\"other\",pid=42,fd=3))\n"
	got := parseSSListeners(out, 80)
	want := []portHolder{{PID: 901, Name: "nginx"}, {PID: 877, Name: "nginx"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseSSListeners = %+v", got)
	}

	// No users field: something unreadable holds the port, and that must not be
	// reported as nginx (it would then be killed).
	got = parseSSListeners("LISTEN 0 511 0.0.0.0:80 0.0.0.0:*\n", 80)
	if len(got) != 1 || got[0].Name != "" || got[0].PID != 0 {
		t.Fatalf("unknown holder = %+v", got)
	}
}

func TestParseLsofListeners(t *testing.T) {
	out := "COMMAND PID USER FD TYPE DEVICE SIZE/OFF NODE NAME\n" +
		"nginx 877 root 6u IPv4 1234 0t0 TCP *:80 (LISTEN)\n" +
		"nginx 877 root 6u IPv4 1234 0t0 TCP *:80 (LISTEN)\n"
	got := parseLsofListeners(out)
	if len(got) != 1 || got[0].PID != 877 || got[0].Name != "nginx" {
		t.Fatalf("parseLsofListeners = %+v", got)
	}
}
