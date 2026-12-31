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
// so every TXT lives in the one delegation zone and only that zone needs write
// access. Nothing has to expose :80 for validation.
//
// That zone is either edited over the Cloudflare API or served by Master itself,
// in which case the TXT is published through Master's API.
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

// cfZone is one zone the token can edit. The name is Cloudflare's canonical
// spelling, not the one the operator typed.
type cfZone struct {
	ID   string
	Name string
}

type cfClient struct {
	token string
	zones map[string]cfZone
}

func newCFClient(token string) *cfClient {
	return &cfClient{token: strings.TrimSpace(token), zones: map[string]cfZone{}}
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

// resolveZone finds the zone that can hold name. A delegation zone is often its
// own zone in Cloudflare, but pointing it at a subdomain of a zone this token
// administers is just as valid for DNS-01: an API token only ever writes inside
// a zone it can see, so the longest visible parent is used. Typing
// acme.example.net while the token holds example.net is therefore not an error.
func (c *cfClient) resolveZone(ctx context.Context, name string) (cfZone, error) {
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	if name == "" {
		return cfZone{}, errors.New("acme: dns challenge has no delegation zone")
	}
	if z, ok := c.zones[name]; ok {
		return z, nil
	}
	for label := name; strings.Contains(label, "."); {
		z, found, err := c.lookupZone(ctx, label)
		if err != nil {
			return cfZone{}, err
		}
		if found {
			// A record written in a parent zone is shadowed when the delegation
			// zone is a zone of its own, so say which permission is missing
			// instead of waiting two minutes for a TXT that can never appear.
			if z.Name != name && zoneDelegated(ctx, name) {
				return cfZone{}, fmt.Errorf("%s 是独立 zone，token 看不到它，需要给 token 加上该 zone 的 DNS 编辑权限", name)
			}
			c.zones[name] = z
			return z, nil
		}
		label = label[strings.Index(label, ".")+1:]
		// A bare TLD is never the operator's zone, so the walk stops at two labels.
		if !strings.Contains(label, ".") {
			break
		}
	}
	// Nothing visible: name what the token can actually edit, so the operator can
	// tell a token scope problem from a typo in the delegation zone.
	if names := c.visibleZones(ctx); len(names) > 0 {
		return cfZone{}, fmt.Errorf("cloudflare zone %s 不可见，该 token 可编辑 %s", name, strings.Join(names, " "))
	}
	return cfZone{}, fmt.Errorf("cloudflare zone %s 不可见，该 token 未授权任何 zone", name)
}

// zoneDelegated reports whether name carries its own NS delegation. A zone the
// token cannot see still answers with its nameservers, which is how a record in
// the parent zone would silently stop being served.
var zoneDelegated = func(ctx context.Context, name string) bool {
	q, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if nss, err := dnsResolver.LookupNS(q, name); err == nil && len(nss) > 0 {
		return true
	}
	return false
}

func (c *cfClient) lookupZone(ctx context.Context, name string) (cfZone, bool, error) {
	var out []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := c.call(ctx, http.MethodGet, "/zones?name="+url.QueryEscape(name), nil, &out); err != nil {
		return cfZone{}, false, err
	}
	if len(out) == 0 || out[0].ID == "" {
		return cfZone{}, false, nil
	}
	z := cfZone{ID: out[0].ID, Name: out[0].Name}
	if z.Name == "" {
		z.Name = name
	}
	return z, true, nil
}

// visibleZones lists the zone names the token may edit, for error reporting.
func (c *cfClient) visibleZones(ctx context.Context) []string {
	var out []struct {
		Name string `json:"name"`
	}
	if err := c.call(ctx, http.MethodGet, "/zones?per_page=20", nil, &out); err != nil {
		return nil
	}
	names := make([]string, 0, len(out))
	for _, z := range out {
		if z.Name != "" {
			names = append(names, z.Name)
		}
	}
	return names
}

// putTXT creates the challenge record and returns its id for cleanup.
func (c *cfClient) putTXT(ctx context.Context, zone, name, value string) (string, error) {
	z, err := c.resolveZone(ctx, zone)
	if err != nil {
		return "", err
	}
	// Cloudflare rejects a record name outside the zone; catching it here keeps
	// the message about the operator's delegation zone instead of an API refusal.
	if name != z.Name && !strings.HasSuffix(name, "."+strings.ToLower(z.Name)) {
		return "", fmt.Errorf("%s 不在 zone %s 内", name, z.Name)
	}
	var rec struct {
		ID string `json:"id"`
	}
	err = c.call(ctx, http.MethodPost, "/zones/"+z.ID+"/dns_records", map[string]any{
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
	z, err := c.resolveZone(ctx, zone)
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, "/zones/"+z.ID+"/dns_records/"+recID, nil, nil)
}

// baseDomain is the name a dns-01 order validates: lowercase, no trailing dot,
// and the wildcard label dropped, because *.example.com validates example.com.
func baseDomain(domain string) string {
	d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	return strings.TrimPrefix(d, "*.")
}

// lookupCNAME is a variable so tests can answer without a resolver.
var lookupCNAME = dnsResolver.LookupCNAME

// cnameTarget reports the published CNAME of q, when it is one that actually
// points somewhere else.
func cnameTargetWith(ctx context.Context, q string, lookup func(context.Context, string) (string, error)) (string, bool) {
	cname, err := lookup(ctx, q)
	if err != nil {
		return "", false
	}
	cname = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(cname)), ".")
	if cname == "" || cname == q {
		return "", false
	}
	return cname, true
}

// challengeSlot is where the TXT must go. A published delegation CNAME wins and
// is honoured inside the delegation zone. Without one, the CA looks the TXT up
// at _acme-challenge.<domain> itself, so the record can only go into that
// domain's own zone — writing <domain>.<zone> then is a record the validator
// never reads, which is exactly the NXDOMAIN a missing CNAME produces.
func challengeSlot(ctx context.Context, identifier, zone string) (string, bool, error) {
	return challengeSlotWith(ctx, identifier, zone, lookupCNAME)
}

// challengeSlotWith only accepts the per-domain name <domain>.<zone>. A CNAME
// aimed at the zone apex is refused on purpose: the apex is one name shared by
// every domain, so all their challenge values would pile up in one answer, which
// grows past a UDP reply and slows every validation down. One name per domain
// keeps the answers one or two records each and lets many domains validate at
// the same time.
func challengeSlotWith(ctx context.Context, identifier, zone string, lookup func(context.Context, string) (string, error)) (string, bool, error) {
	d := baseDomain(identifier)
	zone = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(zone)), ".")
	if d == "" || zone == "" {
		return "", false, errors.New("dns challenge needs a domain and a delegation zone")
	}
	q := "_acme-challenge." + d
	own := d + "." + zone
	if cname, ok := cnameTargetWith(ctx, q, lookup); ok {
		if cname == zone {
			return "", false, fmt.Errorf("%s 指向了委派区本身，请改为 %s", q, own)
		}
		if !strings.HasSuffix(cname, "."+zone) {
			return "", false, fmt.Errorf("%s delegates to %s, outside %s; point it at %s", q, cname, zone, own)
		}
		return cname, true, nil
	}
	return "", false, nil
}

// directName is the record the CA reads when the site has no delegation CNAME:
// _acme-challenge.<domain> in the domain's own zone. It is only offered when this
// token may write that zone and nothing between the record and the zone is
// delegated elsewhere, since a shadowed record would never be served.
func (c *cfClient) directName(ctx context.Context, identifier string) (string, string, error) {
	name := "_acme-challenge." + baseDomain(identifier)
	z, err := c.resolveZone(ctx, name)
	if err != nil {
		return "", "", err
	}
	if shadowedByDelegation(ctx, name, z.Name) {
		return "", "", fmt.Errorf("%s 被单独委派，写不进 %s", name, z.Name)
	}
	return z.Name, name, nil
}

// shadowedByDelegation reports whether a name between record and zone carries its
// own NS delegation, which would hide anything written in the zone above it.
func shadowedByDelegation(ctx context.Context, record, zone string) bool {
	name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(record)), ".")
	zone = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(zone)), ".")
	if !strings.HasSuffix(name, "."+zone) {
		return false
	}
	labels := strings.Split(name, ".")
	zl := len(strings.Split(zone, "."))
	for i := 1; i+zl < len(labels); i++ {
		if zoneDelegated(ctx, strings.Join(labels[i:], ".")) {
			return true
		}
	}
	return false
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

// publishTXT writes the challenge record, waits until the public resolver serves
// it, and returns the cleanup that deletes it. The record must stay until the
// order has been validated, so cleanup runs after WaitAuthorization.
func (c *cfClient) publishTXT(ctx context.Context, zone, name, value string) (func(), error) {
	recID, err := c.putTXT(ctx, zone, name, value)
	if err != nil {
		return nil, fmt.Errorf("dns publish %s: %w", name, err)
	}
	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.delTXT(ctx, zone, recID); err != nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: acme dns cleanup %s: %v\n", name, err)
		}
	}
	if err := waitTXT(ctx, name, value); err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

// publishDNS writes the challenge TXT where the CA will actually read it. The
// record must stay until the order has been validated, so the returned cleanup
// runs after WaitAuthorization, never before.
func (a *acmeIssuer) publishDNS(ctx context.Context, client *acme.Client, chal *acme.Challenge, identifier string) (func(), error) {
	zone := strings.TrimSpace(a.policy.DNSZone)
	if zone == "" {
		return nil, errors.New("acme: dns challenge has no delegation zone")
	}
	value, err := client.DNS01ChallengeRecord(chal.Token)
	if err != nil {
		return nil, fmt.Errorf("acme dns record: %w", err)
	}
	if a.policy.MasterDNS() {
		return a.publishMasterDNS(ctx, identifier, value)
	}
	token := strings.TrimSpace(a.policy.DNSToken)
	if token == "" {
		return nil, errors.New("acme: dns challenge has no api token")
	}
	cf := newCFClient(token)
	target, delegated, err := challengeSlot(ctx, identifier, zone)
	if err != nil {
		return nil, err
	}
	if delegated {
		return cf.publishTXT(ctx, zone, target, value)
	}
	// Without the delegation CNAME the only record the validator reads is the
	// direct one, so use it whenever this token can edit the domain's own zone.
	zoneName, name, derr := cf.directName(ctx, identifier)
	if derr == nil {
		return cf.publishTXT(ctx, zoneName, name, value)
	}
	d := baseDomain(identifier)
	return nil, fmt.Errorf("_acme-challenge.%s 缺少 CNAME %s.%s，该 token 也改不了 %s 的 zone", d, d, strings.TrimSuffix(zone, "."), d)
}

// publishMasterDNS writes the challenge into Master's own zone. The site must
// already delegate _acme-challenge.<domain> into that zone, because the CA only
// follows that CNAME; the record itself is then one name inside the zone.
func (a *acmeIssuer) publishMasterDNS(ctx context.Context, identifier, value string) (func(), error) {
	zone := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(a.policy.DNSZone)), ".")
	target, delegated, err := challengeSlot(ctx, identifier, zone)
	if err != nil {
		return nil, err
	}
	d := baseDomain(identifier)
	if !delegated {
		return nil, fmt.Errorf("_acme-challenge.%s 缺少 CNAME %s", d, a.policy.DelegationName(d))
	}
	if err := a.masterTXT(ctx, http.MethodPost, target, value); err != nil {
		return nil, fmt.Errorf("dns publish %s: %w", target, err)
	}
	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := a.masterTXT(ctx, http.MethodDelete, target, value); err != nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: acme dns cleanup %s: %v\n", target, err)
		}
	}
	if err := waitTXT(ctx, target, value); err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

// masterTXT publishes or removes one challenge record on Master's built-in DNS.
// The card authenticates with the same node token it polls its config with.
func (a *acmeIssuer) masterTXT(ctx context.Context, method, name, value string) error {
	base := strings.TrimRight(strings.TrimSpace(a.masterURL), "/")
	if base == "" || a.masterKey == "" {
		return errors.New("acme: 内置 DNS 需要先连上 Master")
	}
	endpoint := base + "/api/acme/dns/txt"
	var body io.Reader
	if method == http.MethodDelete {
		q := url.Values{"name": {name}, "value": {value}}
		endpoint += "?" + q.Encode()
	} else {
		raw, err := json.Marshal(map[string]string{"name": name, "value": value})
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.masterKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("master http %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
