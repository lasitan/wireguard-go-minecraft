package wire_test

import (
	. "golang.zx2c4.com/wireguard/src/core/wire"
	"reflect"
	"testing"
)

func TestUpdateCmdRoundTrip(t *testing.T) {
	for _, in := range []UpdateCmd{
		{},
		{Force: true},
		{Proxy: "https://ghfast.top/"},
		{Force: true, Proxy: "https://ghfast.top/", Release: []byte(`{"tag":"v1"}`)},
		{PkgURL: "https://master/api/agent/update/pkg?t=abc"},
		{Force: true, Release: []byte(`{"tag":"v1"}`), PkgURL: "https://master/api/agent/update/pkg?t=abc"},
	} {
		var out UpdateCmd
		if err := out.Unmarshal(in.Marshal()); err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		if !reflect.DeepEqual(in, out) {
			t.Fatalf("got %+v, want %+v", out, in)
		}
	}
}

func TestUpdateCmdLegacyPayload(t *testing.T) {
	if b := (UpdateCmd{Force: true}).Marshal(); len(b) != 1 {
		t.Fatalf("plain command should stay one byte, got %d", len(b))
	}
	var out UpdateCmd
	if err := out.Unmarshal([]byte{1}); err != nil || !out.Force || out.Proxy != "" {
		t.Fatalf("legacy decode: %+v %v", out, err)
	}
}

// An agent from before the package relay must still read the command it knows:
// the trailing PkgURL is simply ignored.
func TestUpdateCmdPkgURLIgnoredByLegacyDecoder(t *testing.T) {
	full := UpdateCmd{Force: true, Proxy: "https://ghfast.top/", Release: []byte(`{"tag":"v1"}`), PkgURL: "https://m/pkg?t=1"}
	b := full.Marshal()
	// Legacy layout: force, proxy, release — no PkgURL.
	legacy := UpdateCmd{Force: full.Force, Proxy: full.Proxy, Release: full.Release}
	lb := legacy.Marshal()
	if len(b) <= len(lb) {
		t.Fatalf("pkg url should extend the frame: %d vs %d", len(b), len(lb))
	}
	var out UpdateCmd
	if err := out.Unmarshal(lb); err != nil || out.PkgURL != "" {
		t.Fatalf("legacy frame: %+v %v", out, err)
	}
}
