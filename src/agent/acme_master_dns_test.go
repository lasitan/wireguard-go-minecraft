package agent

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/crypto/acme"

	"golang.zx2c4.com/wireguard/src/core"
)

// fakeZone is a throwaway authoritative zone that only answers the TXT records
// the test puts into it, so no public resolver is involved.
type fakeZone struct {
	mu     sync.Mutex
	addr   string
	srv    *dns.Server
	values map[string][]string
}

func newFakeZone(t *testing.T) *fakeZone {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	z := &fakeZone{addr: pc.LocalAddr().String(), values: map[string][]string{}}
	z.srv = &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(req)
		if len(req.Question) == 1 && req.Question[0].Qtype == dns.TypeTXT {
			name := strings.TrimSuffix(strings.ToLower(req.Question[0].Name), ".")
			z.mu.Lock()
			vals := append([]string{}, z.values[name]...)
			z.mu.Unlock()
			for _, v := range vals {
				m.Answer = append(m.Answer, &dns.TXT{
					Hdr: dns.RR_Header{Name: req.Question[0].Name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 60},
					Txt: []string{v},
				})
			}
			if len(vals) == 0 {
				m.Rcode = dns.RcodeNameError
			}
		}
		_ = w.WriteMsg(m)
	})}
	go func() { _ = z.srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = z.srv.Shutdown() })
	return z
}

func (z *fakeZone) set(name string, values []string) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if len(values) == 0 {
		delete(z.values, name)
		return
	}
	z.values[name] = values
}

func (z *fakeZone) get(name string) []string {
	z.mu.Lock()
	defer z.mu.Unlock()
	return append([]string{}, z.values[name]...)
}

// fakeMaster accepts the two calls a card makes: publish and clean up.
type fakeMaster struct {
	mu     sync.Mutex
	zone   *fakeZone
	status int
	posted []string
	query  []string
}

func (m *fakeMaster) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer node-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		m.mu.Lock()
		status := m.status
		m.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("nope"))
			return
		}
		switch r.Method {
		case http.MethodPost:
			var req struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			m.posted = append(m.posted, req.Name+"="+req.Value)
			m.mu.Unlock()
			m.zone.set(req.Name, append(m.zone.get(req.Name), req.Value))
			w.Write([]byte(`{"ok":true}`))
		case http.MethodDelete:
			q := r.URL.Query()
			name, value := q.Get("name"), q.Get("value")
			m.mu.Lock()
			m.query = append(m.query, name+"="+value)
			m.mu.Unlock()
			kept := []string{}
			for _, v := range m.zone.get(name) {
				if v != value {
					kept = append(kept, v)
				}
			}
			m.zone.set(name, kept)
			w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
}

// withResolver points the agent's public lookups at the fake zone for one test.
func withResolver(t *testing.T, z *fakeZone) {
	t.Helper()
	old := dnsResolver
	t.Cleanup(func() { dnsResolver = old })
	dnsResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 2 * time.Second}
			return d.DialContext(ctx, "udp", z.addr)
		},
	}
}

func withCNAME(t *testing.T, target string) {
	t.Helper()
	old := lookupCNAME
	t.Cleanup(func() { lookupCNAME = old })
	lookupCNAME = func(ctx context.Context, host string) (string, error) {
		return target, nil
	}
}

func masterIssuer(base, zone string) *acmeIssuer {
	return &acmeIssuer{
		policy: core.NginxAcme{
			Enabled:     true,
			Challenge:   "dns",
			DNSProvider: "master",
			DNSZone:     zone,
			DNSListen:   ":53",
			DNSNS:       "ns1.kongchengli.cn",
			DNSNSIP:     "203.0.113.7",
		},
		masterURL: base,
		masterKey: "node-token",
	}
}

// The card publishes the TXT into Master's zone and removes it afterwards, with
// no third-party token anywhere in the path.
func TestPublishMasterDNS(t *testing.T) {
	zone := newFakeZone(t)
	withResolver(t, zone)
	const delegZone = "acme.kongchengli.cn"
	const target = "fuhwa.lasitan.com.acme.kongchengli.cn"
	withCNAME(t, target+".")

	fm := &fakeMaster{zone: zone}
	srv := httptest.NewServer(fm.handler())
	defer srv.Close()

	a := masterIssuer(srv.URL, delegZone)
	cleanup, err := a.publishMasterDNS(context.Background(), "fuhwa.lasitan.com", "value-1")
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if got := zone.get(target); len(got) != 1 || got[0] != "value-1" {
		t.Fatalf("zone did not receive the record: %v", got)
	}
	cleanup()
	if got := zone.get(target); len(got) != 0 {
		t.Fatalf("cleanup left %v", got)
	}
	fm.mu.Lock()
	defer fm.mu.Unlock()
	if len(fm.posted) != 1 || len(fm.query) != 1 {
		t.Fatalf("master calls: post=%v delete=%v", fm.posted, fm.query)
	}
	if fm.query[0] != target+"=value-1" {
		t.Fatalf("cleanup targeted %q", fm.query[0])
	}
}

// Without the delegation CNAME the CA would look somewhere this card cannot
// publish, so the error must name the record the operator still has to add.
func TestPublishMasterDNSNeedsCNAME(t *testing.T) {
	zone := newFakeZone(t)
	withResolver(t, zone)
	// A resolver answer equal to the queried name is not a CNAME, which is what a
	// site without the delegation record looks like.
	withCNAME(t, "_acme-challenge.fuhwa.lasitan.com.")

	fm := &fakeMaster{zone: zone}
	srv := httptest.NewServer(fm.handler())
	defer srv.Close()

	a := masterIssuer(srv.URL, "acme.kongchengli.cn")
	_, err := a.publishMasterDNS(context.Background(), "fuhwa.lasitan.com", "value-1")
	if err == nil || !strings.Contains(err.Error(), "缺少 CNAME") {
		t.Fatalf("want a missing-cname error, got %v", err)
	}
}

// A rejected publish must not look like success, otherwise the card would wait
// for a record that never arrives.
func TestMasterTXTReportsHTTPFailure(t *testing.T) {
	fm := &fakeMaster{zone: newFakeZone(t), status: http.StatusForbidden}
	srv := httptest.NewServer(fm.handler())
	defer srv.Close()

	a := masterIssuer(srv.URL, "acme.kongchengli.cn")
	err := a.masterTXT(context.Background(), http.MethodPost, "x.acme.kongchengli.cn", "v")
	if err == nil || !strings.Contains(err.Error(), "master http 403") {
		t.Fatalf("want the http failure, got %v", err)
	}
}

// The issuer refuses to publish anywhere before Master is reachable, instead of
// silently waiting out the validation budget.
func TestMasterTXTNeedsMasterURL(t *testing.T) {
	a := &acmeIssuer{policy: core.NginxAcme{Enabled: true, Challenge: "dns", DNSProvider: "master", DNSZone: "acme.kongchengli.cn"}}
	err := a.masterTXT(context.Background(), http.MethodPost, "x.acme.kongchengli.cn", "v")
	if err == nil || !strings.Contains(err.Error(), "内置 DNS") {
		t.Fatalf("want the missing-master error, got %v", err)
	}
}

// publishDNS must route master policies away from Cloudflare entirely: the
// Cloudflare token field is empty here and still the order proceeds.
func TestPublishDNSRoutesToMaster(t *testing.T) {
	zone := newFakeZone(t)
	withResolver(t, zone)
	const target = "fuhwa.lasitan.com.acme.kongchengli.cn"
	withCNAME(t, target+".")

	fm := &fakeMaster{zone: zone}
	srv := httptest.NewServer(fm.handler())
	defer srv.Close()

	a := masterIssuer(srv.URL, "acme.kongchengli.cn")
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	client := &acme.Client{Key: key}
	chal := &acme.Challenge{Token: "token-123"}
	value, err := client.DNS01ChallengeRecord(chal.Token)
	if err != nil {
		t.Fatal(err)
	}

	cleanup, err := a.publishDNS(context.Background(), client, chal, "fuhwa.lasitan.com")
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if got := zone.get(target); len(got) != 1 || got[0] != value {
		t.Fatalf("record value: %v", got)
	}
	cleanup()
	if got := zone.get(target); len(got) != 0 {
		t.Fatalf("cleanup left %v", got)
	}
}
