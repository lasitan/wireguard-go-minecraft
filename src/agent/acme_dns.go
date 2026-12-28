package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/acme"
)

// DNS-01 through a CNAME delegation zone (DCV).
//
// Each served domain keeps exactly one record in its own zone:
//
//	_acme-challenge.example.com CNAME example.com.<delegation zone>
//
// so every TXT lives in the one delegation zone and only that zone needs an API
// token. Nothing has to expose :80 for validation.
//
// Records are written to Cloudflare; both endpoints are variables so tests can
// point them at a local server.
var (
	cfAPIBase = "https://api.cloudflare.com/client/v4"
	cfHTTP    = &http.Client{Timeout: 30 * time.Second}

	// dnsPollEvery / dnsPollFor bound the wait for the new TXT to become public.
	dnsPollEvery = 3 * time.Second
	dnsPollFor   = 2 * time.Minute

	// dnsResolver asks a public resolver directly: the card's local resolver may
	// serve a cached negative answer for a record that was just published.
	dnsResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, "udp", "1.1.1.1:53")
		},
	}
)

type cfClient struct {
	token string
	zones map[string]string
}

func newCFClient(token string) *cfClient {
	return &cfClient{token: strings.TrimSpace(token), zones: map[string]string{}}
}

type cfEnvelope struct {
	Success bool `json:"success"`
	Errors  []struct {
		Message string `json:"message"`
	} `json:"errors"`
	Result json.RawMessage `json:"result"`
}

func (c *cfClient) call(ctx context.Context, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfAPIBase+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := cfHTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	var env cfEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("cloudflare %s %s: http %d", method, path, res.StatusCode)
	}
	if !env.Success {
		msg := fmt.Sprintf("http %d", res.StatusCode)
		if len(env.Errors) > 0 && env.Errors[0].Message != "" {
			msg = env.Errors[0].Message
		}
		return fmt.Errorf("cloudflare %s %s: %s", method, path, msg)
	}
	if out != nil && len(env.Result) > 0 {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

func (c *cfClient) zoneID(ctx context.Context, zone string) (string, error) {
	if id, ok := c.zones[zone]; ok {
		return id, nil
	}
	var out []struct {
		ID string `json:"id"`
	}
	if err := c.call(ctx, http.MethodGet, "/zones?name="+url.QueryEscape(zone), nil, &out); err != nil {
		return "", err
	}
	if len(out) == 0 {
		return "", fmt.Errorf("cloudflare zone %s is not visible to this token", zone)
	}
	c.zones[zone] = out[0].ID
	return out[0].ID, nil
}

// putTXT creates the challenge record and returns its id for cleanup.
func (c *cfClient) putTXT(ctx context.Context, zone, name, value string) (string, error) {
	id, err := c.zoneID(ctx, zone)
	if err != nil {
		return "", err
	}
	var rec struct {
		ID string `json:"id"`
	}
	err = c.call(ctx, http.MethodPost, "/zones/"+id+"/dns_records", map[string]any{
		"type":    "TXT",
		"name":    name,
		"content": value,
		"ttl":     60,
	}, &rec)
	if err != nil {
		return "", err
	}
	if rec.ID == "" {
		return "", errors.New("cloudflare did not return a record id")
	}
	return rec.ID, nil
}

func (c *cfClient) delTXT(ctx context.Context, zone, recID string) error {
	id, err := c.zoneID(ctx, zone)
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, "/zones/"+id+"/dns_records/"+recID, nil, nil)
}

// challengeRecordName is where the TXT must go. A published CNAME wins, so a
// site that already delegates (even to a different slot in our zone) works;
// otherwise the documented <domain>.<zone> slot is used.
func challengeRecordName(ctx context.Context, domain, zone string) (string, error) {
	return challengeRecordNameWith(ctx, domain, zone, dnsResolver.LookupCNAME)
}

func challengeRecordNameWith(ctx context.Context, domain, zone string, lookup func(context.Context, string) (string, error)) (string, error) {
	d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	// A wildcard order still validates the base name.
	d = strings.TrimPrefix(d, "*.")
	zone = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(zone)), ".")
	if d == "" || zone == "" {
		return "", errors.New("dns challenge needs a domain and a delegation zone")
	}
	q := "_acme-challenge." + d
	if cname, err := lookup(ctx, q); err == nil {
		cname = strings.TrimSuffix(strings.ToLower(cname), ".")
		if cname != "" && cname != q {
			if !strings.HasSuffix(cname, "."+zone) {
				return "", fmt.Errorf("%s delegates to %s, outside %s", q, cname, zone)
			}
			return cname, nil
		}
	}
	return d + "." + zone, nil
}

// waitTXT blocks until the public resolver answers the value, so Accept is only
// sent once Let's Encrypt's own lookup has a chance to succeed.
func waitTXT(ctx context.Context, name, value string) error {
	deadline := time.Now().Add(dnsPollFor)
	for {
		if txts, err := dnsResolver.LookupTXT(ctx, name); err == nil {
			for _, t := range txts {
				if t == value {
					return nil
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("txt %s is not visible after %s", name, dnsPollFor)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(dnsPollEvery):
		}
	}
}

// publishDNS writes the challenge TXT into the delegation zone and returns the
// cleanup that removes it. The record must stay until the order has been
// validated, so cleanup runs after WaitAuthorization, never before.
func (a *acmeIssuer) publishDNS(ctx context.Context, client *acme.Client, chal *acme.Challenge, identifier string) (func(), error) {
	zone := strings.TrimSpace(a.policy.DNSZone)
	if zone == "" {
		return nil, errors.New("acme: dns challenge has no delegation zone")
	}
	token := strings.TrimSpace(a.policy.DNSToken)
	if token == "" {
		return nil, errors.New("acme: dns challenge has no api token")
	}
	value, err := client.DNS01ChallengeRecord(chal.Token)
	if err != nil {
		return nil, fmt.Errorf("acme dns record: %w", err)
	}
	name, err := challengeRecordName(ctx, identifier, zone)
	if err != nil {
		return nil, err
	}
	cf := newCFClient(token)
	recID, err := cf.putTXT(ctx, zone, name, value)
	if err != nil {
		return nil, fmt.Errorf("dns publish %s: %w", name, err)
	}
	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := cf.delTXT(ctx, zone, recID); err != nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: acme dns cleanup %s: %v\n", name, err)
		}
	}
	if err := waitTXT(ctx, name, value); err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}
