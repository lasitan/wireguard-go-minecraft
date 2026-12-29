package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The site keeps one CNAME; the TXT always lands in the delegation zone.
func TestChallengeRecordName(t *testing.T) {
	ctx := context.Background()
	noCNAME := func(context.Context, string) (string, error) { return "_acme-challenge.a.example.com.", nil }
	got, err := challengeRecordNameWith(ctx, "A.Example.com", "acme.example.net.", noCNAME)
	if err != nil || got != "a.example.com.acme.example.net" {
		t.Fatalf("fallback name = %q, %v", got, err)
	}

	// A published CNAME inside the zone decides the exact slot.
	delegated := func(context.Context, string) (string, error) {
		return "a.example.com.dcv.acme.example.net.", nil
	}
	got, err = challengeRecordNameWith(ctx, "a.example.com", "acme.example.net", delegated)
	if err != nil || got != "a.example.com.dcv.acme.example.net" {
		t.Fatalf("delegated name = %q, %v", got, err)
	}

	// Delegating somewhere else means our token cannot publish: say so instead
	// of writing into the wrong zone.
	outside := func(context.Context, string) (string, error) { return "a.example.com.other.net.", nil }
	if _, err := challengeRecordNameWith(ctx, "a.example.com", "acme.example.net", outside); err == nil {
		t.Fatal("expected an error for a CNAME outside the delegation zone")
	}

	if _, err := challengeRecordNameWith(ctx, "", "acme.example.net", noCNAME); err == nil {
		t.Fatal("expected an error without a domain")
	}
}

// Cloudflare publish / delete must hit the documented endpoints with the token.
func TestCloudflarePublishesAndDeletes(t *testing.T) {
	var posted map[string]any
	var deleted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("wrong auth header: %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/zones":
			if r.URL.Query().Get("name") != "acme.example.net" {
				t.Errorf("zone lookup name = %q", r.URL.Query().Get("name"))
			}
			_, _ = w.Write([]byte(`{"success":true,"result":[{"id":"zone1"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/zones/zone1/dns_records":
			_ = json.NewDecoder(r.Body).Decode(&posted)
			_, _ = w.Write([]byte(`{"success":true,"result":{"id":"rec1"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/zones/zone1/dns_records/rec1":
			deleted = r.URL.Path
			_, _ = w.Write([]byte(`{"success":true,"result":{"id":"rec1"}}`))
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	oldBase := cfAPIBase
	cfAPIBase = srv.URL
	defer func() { cfAPIBase = oldBase }()

	ctx := context.Background()
	c := newCFClient("tok")
	recID, err := c.putTXT(ctx, "acme.example.net", "a.example.com.acme.example.net", "value")
	if err != nil || recID != "rec1" {
		t.Fatalf("putTXT = %q, %v", recID, err)
	}
	if posted["type"] != "TXT" || posted["name"] != "a.example.com.acme.example.net" || posted["content"] != "value" {
		t.Fatalf("posted record = %+v", posted)
	}
	// Zone lookup must be cached, not repeated per call.
	if err := c.delTXT(ctx, "acme.example.net", recID); err != nil {
		t.Fatalf("delTXT: %v", err)
	}
	if deleted == "" {
		t.Fatal("delete did not run")
	}
}

func TestCloudflareReportsErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"message":"bad token"}]}`))
	}))
	defer srv.Close()
	oldBase := cfAPIBase
	cfAPIBase = srv.URL
	defer func() { cfAPIBase = oldBase }()

	_, err := newCFClient("tok").putTXT(context.Background(), "acme.example.net", "x", "y")
	if err == nil || !strings.Contains(err.Error(), "bad token") {
		t.Fatalf("error = %v", err)
	}
}

// A delegation zone that is a subdomain of the zone the token holds must still
// work: the TXT is written into the parent zone under its full name, because a
// Cloudflare token can only write inside a zone it can see.
func TestCloudflareZoneWalk(t *testing.T) {
	var posted map[string]any
	var quitPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/zones" && r.URL.Query().Get("name") == "example.net":
			_, _ = w.Write([]byte(`{"success":true,"result":[{"id":"zone1","name":"example.net"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/zones" && r.URL.Query().Get("name") != "":
			_, _ = w.Write([]byte(`{"success":true,"result":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/zones":
			_, _ = w.Write([]byte(`{"success":true,"result":[{"id":"zone1","name":"example.net"},{"id":"zone2","name":"other.org"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/zones/zone1/dns_records":
			_ = json.NewDecoder(r.Body).Decode(&posted)
			_, _ = w.Write([]byte(`{"success":true,"result":{"id":"rec1"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/zones/zone1/dns_records/rec1":
			quitPath = r.URL.Path
			_, _ = w.Write([]byte(`{"success":true,"result":{"id":"rec1"}}`))
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	oldBase := cfAPIBase
	cfAPIBase = srv.URL
	defer func() { cfAPIBase = oldBase }()
	oldNS := zoneDelegated
	zoneDelegated = func(context.Context, string) bool { return false }
	defer func() { zoneDelegated = oldNS }()

	ctx := context.Background()
	c := newCFClient("tok")
	recID, err := c.putTXT(ctx, "acme.example.net", "a.example.com.acme.example.net", "value")
	if err != nil || recID != "rec1" {
		t.Fatalf("putTXT via parent zone = %q, %v", recID, err)
	}
	if posted["name"] != "a.example.com.acme.example.net" || posted["type"] != "TXT" {
		t.Fatalf("posted record = %+v", posted)
	}
	if err := c.delTXT(ctx, "acme.example.net", recID); err != nil || quitPath == "" {
		t.Fatalf("delTXT = %v %q", err, quitPath)
	}

	// A name outside the resolved zone is refused before the API call.
	if _, err := c.putTXT(ctx, "acme.example.net", "a.example.org", "v"); err == nil {
		t.Fatal("expected an error for a name outside the zone")
	}
}

// A delegation zone that answers with its own nameservers is a zone of its own:
// writing in the parent would be shadowed, so the error asks for the missing
// permission instead.
func TestCloudflareRefusesShadowedZone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("name") == "example.net" {
			_, _ = w.Write([]byte(`{"success":true,"result":[{"id":"zone1","name":"example.net"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"result":[]}`))
	}))
	defer srv.Close()
	oldBase := cfAPIBase
	cfAPIBase = srv.URL
	defer func() { cfAPIBase = oldBase }()
	oldNS := zoneDelegated
	zoneDelegated = func(context.Context, string) bool { return true }
	defer func() { zoneDelegated = oldNS }()

	_, err := newCFClient("tok").putTXT(context.Background(), "acme.example.net", "a.example.com.acme.example.net", "v")
	if err == nil || !strings.Contains(err.Error(), "独立 zone") {
		t.Fatalf("error = %v", err)
	}
}

// Nothing visible: the error names the zones the token may edit, so a scope
// problem reads differently from a typo.
func TestCloudflareZoneNotVisible(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("name") != "" {
			_, _ = w.Write([]byte(`{"success":true,"result":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"result":[{"id":"z","name":"example.net"}]}`))
	}))
	defer srv.Close()
	oldBase := cfAPIBase
	cfAPIBase = srv.URL
	defer func() { cfAPIBase = oldBase }()

	_, err := newCFClient("tok").putTXT(context.Background(), "acme.example.org", "a.acme.example.org", "v")
	if err == nil || !strings.Contains(err.Error(), "example.net") {
		t.Fatalf("error does not name the visible zone: %v", err)
	}
}
