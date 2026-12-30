package api_test

import (
	"net"
	"net/http"
	"strings"
	"testing"

	"golang.zx2c4.com/wireguard/src/core"
)

type dnsStatus struct {
	Zone    string `json:"zone"`
	Listen  string `json:"listen"`
	NS      string `json:"ns"`
	NSIP    string `json:"nsIp"`
	Running bool   `json:"running"`
	Error   string `json:"error"`
	Records []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"records"`
}

type nginxDNSView struct {
	Acme core.NginxAcme `json:"acme"`
	DNS  dnsStatus      `json:"dns"`
}

// freeAddr reserves a port and hands it back, since the policy only accepts a
// real port and the fixture's Master must be able to bind it.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func masterPolicy(listen string) map[string]any {
	return map[string]any{
		"enabled":     true,
		"challenge":   "dns",
		"dnsProvider": "master",
		"dnsZone":     "acme.example.net",
		"dnsListen":   listen,
		"dnsNs":       "ns1.acme.example.net",
		"dnsNsIp":     "203.0.113.7",
	}
}

// stopBuiltinDNS puts the policy back on the Cloudflare path so the fixture does
// not leave a listener behind for the next test.
func stopBuiltinDNS(t *testing.T, c *apiClient) {
	t.Helper()
	t.Cleanup(func() {
		c.do(http.MethodPut, "/api/nginx/acme", map[string]any{
			"enabled":     true,
			"challenge":   "dns",
			"dnsZone":     "acme.example.net",
			"dnsProvider": "cloudflare",
			"dnsToken":    "token",
		}, nil)
	})
}

// startBuiltinDNS saves a master policy and retries on another port when the
// port it picked was taken between the probe and the bind.
func startBuiltinDNS(t *testing.T, c *apiClient) nginxDNSView {
	t.Helper()
	var out nginxDNSView
	for i := 0; i < 5; i++ {
		out = nginxDNSView{}
		if code := c.do(http.MethodPut, "/api/nginx/acme", masterPolicy(freeAddr(t)), &out); code != 200 {
			t.Fatalf("put master policy: %d %+v", code, out)
		}
		if out.DNS.Running {
			return out
		}
	}
	t.Fatalf("built-in dns did not start: %+v", out.DNS)
	return out
}

// A policy that points DNS-01 at Master must bring the built-in server up, and
// the panel view must say where it answers and how the parent zone delegates.
func TestNginxAcmeMasterDNSStarts(t *testing.T) {
	s, c := newAPIFixture(t)
	stopBuiltinDNS(t, c)

	var out nginxDNSView
	body := masterPolicy(freeAddr(t))
	body["dnsToken"] = "should-be-dropped"
	code := c.do(http.MethodPut, "/api/nginx/acme", body, &out)
	if code != 200 {
		t.Fatalf("put master policy: %d %+v", code, out)
	}
	if out.Acme.DNSProvider != "master" || out.Acme.DNSToken != "" {
		t.Fatalf("policy not normalised: %+v", out.Acme)
	}
	if got := s.Store().AcmePolicy(); got.DNSToken != "" || !got.MasterDNS() {
		t.Fatalf("stored policy: %+v", got)
	}
	if !out.DNS.Running {
		// A port can be taken between the probe and the bind; one retry is enough
		// to tell that apart from a policy that cannot start at all.
		out = startBuiltinDNS(t, c)
	}
	if out.DNS.Zone != "acme.example.net" || out.DNS.NS != "ns1.acme.example.net" || out.DNS.NSIP != "203.0.113.7" {
		t.Fatalf("dns status: %+v", out.DNS)
	}
	if out.DNS.Listen == "127.0.0.1:0" {
		t.Fatalf("status should report the bound address, got %q", out.DNS.Listen)
	}

	// The panel reads the same status from the DNS endpoint.
	var st dnsStatus
	if code := c.do(http.MethodGet, "/api/acme/dns", nil, &st); code != 200 || !st.Running {
		t.Fatalf("get dns status: %d %+v", code, st)
	}
	anon := &apiClient{t: t, base: c.base}
	if code := anon.do(http.MethodGet, "/api/acme/dns", nil, nil); code != 401 {
		t.Fatalf("anon dns status: %d", code)
	}

	// Switching back to Cloudflare stops the listener.
	if code := c.do(http.MethodPut, "/api/nginx/acme", map[string]any{
		"enabled":     true,
		"challenge":   "dns",
		"dnsProvider": "cloudflare",
		"dnsZone":     "acme.example.net",
		"dnsToken":    "cf-token",
	}, nil); code != 200 {
		t.Fatalf("put cloudflare policy: %d", code)
	}
	if st := s.Store().AcmePolicy(); st.MasterDNS() {
		t.Fatalf("policy still master: %+v", st)
	}
	var after dnsStatus
	if code := c.do(http.MethodGet, "/api/acme/dns", nil, &after); code != 200 || after.Running {
		t.Fatalf("dns still running after switching provider: %+v", after)
	}
}

// A card publishes its challenge with its own node token and cleans it up the
// same way; no browser session and no third-party token are involved.
func TestAcmeTXTWithNodeToken(t *testing.T) {
	s, c := newAPIFixture(t)
	stopBuiltinDNS(t, c)

	startBuiltinDNS(t, c)

	node, err := s.Store().Enroll("card", core.RoleClient, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	card := &apiClient{t: t, base: c.base, token: node.Token}
	name := "fuhwa.lasitan.com.acme.example.net"

	if code := card.do(http.MethodPost, "/api/acme/dns/txt", map[string]string{
		"name":  name,
		"value": "one",
	}, nil); code != 200 {
		t.Fatalf("post txt: %d", code)
	}
	// The root domain and its wildcard share the name with different values.
	if code := card.do(http.MethodPost, "/api/acme/dns/txt", map[string]string{
		"name":  name,
		"value": "two",
	}, nil); code != 200 {
		t.Fatalf("post second txt: %d", code)
	}

	var st dnsStatus
	if code := c.do(http.MethodGet, "/api/acme/dns", nil, &st); code != 200 || len(st.Records) != 2 {
		t.Fatalf("records after publish: %d %+v", code, st)
	}

	if code := card.do(http.MethodDelete, "/api/acme/dns/txt?name="+name+"&value=one", nil, nil); code != 200 {
		t.Fatalf("delete txt: %d", code)
	}
	if code := c.do(http.MethodGet, "/api/acme/dns", nil, &st); code != 200 || len(st.Records) != 1 || st.Records[0].Value != "two" {
		t.Fatalf("records after delete: %d %+v", code, st.Records)
	}

	// Writes stay inside the zone even with a valid token.
	if code := card.do(http.MethodPost, "/api/acme/dns/txt", map[string]string{
		"name":  "evil.example.org",
		"value": "v",
	}, nil); code != 400 {
		t.Fatalf("out-of-zone write: %d", code)
	}
	if code := card.do(http.MethodPost, "/api/acme/dns/txt", map[string]string{"name": name, "value": ""}, nil); code != 400 {
		t.Fatalf("empty value: %d", code)
	}

	// Knowing the URL is not enough: without a valid node token the write fails.
	anon := &apiClient{t: t, base: c.base}
	if code := anon.do(http.MethodPost, "/api/acme/dns/txt", map[string]string{"name": name, "value": "v"}, nil); code != 401 {
		t.Fatalf("anon post: %d", code)
	}
	wrong := &apiClient{t: t, base: c.base, token: "not-a-node-token"}
	if code := wrong.do(http.MethodPost, "/api/acme/dns/txt", map[string]string{"name": name, "value": "v"}, nil); code != 401 {
		t.Fatalf("bad token post: %d", code)
	}
}

// A port that is already taken must surface as a reason in the panel instead of
// a silently dead zone.
func TestNginxAcmeMasterDNSBindFailure(t *testing.T) {
	_, c := newAPIFixture(t)
	stopBuiltinDNS(t, c)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	taken := ln.Addr().String()

	var out nginxDNSView
	code := c.do(http.MethodPut, "/api/nginx/acme", masterPolicy(taken), &out)
	if code != 200 {
		t.Fatalf("put policy: %d %+v", code, out)
	}
	if out.DNS.Running || out.DNS.Error == "" {
		t.Fatalf("bind failure not reported: %+v", out.DNS)
	}
	if !strings.Contains(out.DNS.Error, taken) {
		t.Fatalf("error should name the address: %q", out.DNS.Error)
	}
}
