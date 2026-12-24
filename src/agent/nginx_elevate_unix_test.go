//go:build !windows

package agent

import (
	"errors"
	"strings"
	"testing"
)

// Every rejection used to read as "密码错误", including an account that simply may
// not use sudo, which told the operator nothing about what to fix.
func TestSudoFailureNamesTheCause(t *testing.T) {
	cases := []struct {
		out  string
		want string
	}{
		{"sudo: 1 incorrect password attempt", "密码错误"},
		{"sudo: no password was provided", "密码错误"},
		{"sudo: abc is not in the sudoers file. This incident will be reported.", "账号没有 sudo 权限"},
		{"sudo: no tty present and no askpass program specified", "sudo 需要终端"},
		{"sudo: visudo: command not found", "未找到 sudo"},
	}
	for _, c := range cases {
		got := sudoFailure(errors.New("exit status 1"), c.out)
		if got == nil || got.Error() != c.want {
			t.Fatalf("%q → %v, want %s", c.out, got, c.want)
		}
	}
	// An unknown message is passed through instead of being replaced by a guess.
	got := sudoFailure(errors.New("exit status 1"), "sudo: some new refusal\nmore\n")
	if got == nil || got.Error() != "some new refusal" {
		t.Fatalf("unknown output → %v", got)
	}
}

func TestFirstLineCapsAndTrims(t *testing.T) {
	if got := firstLine("\n\n   \n hi there \nsecond"); got != "hi there" {
		t.Fatalf("firstLine = %q", got)
	}
	if got := firstLine("sudo: prefix kept out"); got != "prefix kept out" {
		t.Fatalf("prefix not removed: %q", got)
	}
	long := strings.Repeat("字", 200)
	if got := firstLine(long); len([]rune(got)) != 80 {
		t.Fatalf("length %d, want 80", len([]rune(got)))
	}
}

// The drop-in is written from the panel, so a name that cannot appear in a
// sudoers user spec must be refused rather than produce a broken file.
func TestSudoersUserNameIsSafe(t *testing.T) {
	for _, bad := range []string{"", "   ", "a b", "a:b", "a,b", "a#b", "a\nb"} {
		if err := validSudoersName(bad); err == nil {
			t.Fatalf("%q should be rejected", bad)
		}
	}
	for _, ok := range []string{"root", "chenj", "svc-lasitan"} {
		if err := validSudoersName(ok); err != nil {
			t.Fatalf("%q should be allowed: %v", ok, err)
		}
	}
}
