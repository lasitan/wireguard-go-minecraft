package wire_test

import (
	. "golang.zx2c4.com/wireguard/src/core/wire"
	"reflect"
	"testing"
)

func TestSudoCmdRoundTrip(t *testing.T) {
	for _, in := range []SudoCmd{
		{},
		{Password: "hunter2"},
		{Password: "p@ss w0rd!\"'\n"},
	} {
		var out SudoCmd
		if err := out.Unmarshal(in.Marshal()); err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		if !reflect.DeepEqual(in, out) {
			t.Fatalf("got %+v, want %+v", out, in)
		}
	}
}

func TestSudoAckRoundTrip(t *testing.T) {
	for _, in := range []SudoAck{
		{OK: true, Message: "已提权"},
		{OK: false, Message: "密码错误"},
	} {
		var out SudoAck
		if err := out.Unmarshal(in.Marshal()); err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		if !reflect.DeepEqual(in, out) {
			t.Fatalf("got %+v, want %+v", out, in)
		}
	}
}

// A password must never be allowed to blow up the frame budget.
func TestSudoCmdRejectsOversizedPassword(t *testing.T) {
	big := make([]byte, 4<<10)
	for i := range big {
		big[i] = 'a'
	}
	var out SudoCmd
	if err := out.Unmarshal((SudoCmd{Password: string(big)}).Marshal()); err == nil {
		t.Fatal("oversized password accepted")
	}
}
