package agent

import (
	"reflect"
	"testing"
)

// The ports nginx names are the ones worth reclaiming; the "still could not
// bind()" tail must not be read as a port.
func TestBusyPorts(t *testing.T) {
	out := "nginx: [emerg] bind() to 0.0.0.0:80 failed (98: Address already in use)\n" +
		"nginx: [emerg] bind() to [::]:443 failed (98: Address already in use)\n" +
		"nginx: [emerg] still could not bind()\n"
	if got := busyPorts(out); !reflect.DeepEqual(got, []int{80, 443}) {
		t.Fatalf("busyPorts = %v", got)
	}

	if got := busyPorts("nginx: [emerg] unknown directive \"x\""); len(got) != 0 {
		t.Fatalf("busyPorts on unrelated failure = %v", got)
	}
}
