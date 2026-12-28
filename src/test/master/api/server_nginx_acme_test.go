package api_test

import (
	"net/http"
	"testing"

	"golang.zx2c4.com/wireguard/src/core"
)

type acmeViewResp struct {
	Acme  core.NginxAcme `json:"acme"`
	Error string         `json:"error"`
}

// The panel edits the global ACME policy through one PUT; it must validate,
// persist, and come back in the same view the panel renders from.
func TestPutNginxAcme(t *testing.T) {
	s, c := newAPIFixture(t)

	for _, bad := range []map[string]any{
		{"enabled": true, "email": "ops.example.com"},
		{"enabled": true, "directoryUrl": "ftp://acme.example.com/dir"},
		{"enabled": true, "renewBeforeDays": 0.5},
		{"enabled": true, "renewBeforeDays": 120},
	} {
		var out acmeViewResp
		if code := c.do(http.MethodPut, "/api/nginx/acme", bad, &out); code != 400 || out.Error == "" {
			t.Fatalf("put %v: %d %+v", bad, code, out)
		}
	}

	var out acmeViewResp
	code := c.do(http.MethodPut, "/api/nginx/acme", map[string]any{
		"enabled":         true,
		"email":           " ops@example.com ",
		"directoryUrl":    "https://acme-staging-v02.api.letsencrypt.org/directory",
		"renewBeforeDays": 45,
	}, &out)
	if code != 200 {
		t.Fatalf("put ok: %d %+v", code, out)
	}
	if !out.Acme.Enabled || out.Acme.Email != "ops@example.com" || out.Acme.RenewBeforeDays != 45 {
		t.Fatalf("acme policy not normalised: %+v", out.Acme)
	}
	got := s.Store().AcmePolicy()
	if !got.Enabled || got.Email != "ops@example.com" || got.RenewBeforeDays != 45 {
		t.Fatalf("acme policy not persisted: %+v", got)
	}

	// A saved policy is what every card receives with its next spec.
	var view acmeViewResp
	if code := c.do(http.MethodGet, "/api/nginx", nil, &view); code != 200 || view.Acme.Email != "ops@example.com" {
		t.Fatalf("get nginx view: %d %+v", code, view)
	}

	anon := &apiClient{t: t, base: c.base}
	if code := anon.do(http.MethodPut, "/api/nginx/acme", map[string]any{"enabled": true}, nil); code != 401 {
		t.Fatalf("anon put: %d", code)
	}
}
