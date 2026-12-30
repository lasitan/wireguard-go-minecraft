package agent

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"golang.org/x/crypto/acme"
)

// A card keeps one account key forever, so every renewal re-registers a known
// key. That answer must not abort the order; a genuine refusal must.
func TestAlreadyRegistered(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"rfc8555 known key", acme.ErrAccountAlreadyExists, true},
		{"wrapped known key", fmt.Errorf("acme register: %w", acme.ErrAccountAlreadyExists), true},
		{"legacy conflict", &acme.Error{StatusCode: http.StatusConflict}, true},
		{"bad nonce", &acme.Error{StatusCode: http.StatusBadRequest}, false},
		{"plain failure", errors.New("dial tcp: no route"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := alreadyRegistered(c.err); got != c.want {
			t.Fatalf("%s: alreadyRegistered = %v, want %v", c.name, got, c.want)
		}
	}
}
