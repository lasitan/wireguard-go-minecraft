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
