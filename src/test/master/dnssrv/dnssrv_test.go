package dnssrv_test

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miekg/dns"

	"golang.zx2c4.com/wireguard/src/master/dnssrv"
)

const zone = "acme.example.net"

// serve brings a server up on a real local socket, since the whole point of the
// built-in DNS is that a public validator can ask it over UDP.
func serve(t *testing.T, path string) (*dnssrv.Server, string) {
	t.Helper()
	s := dnssrv.New(path)
	err := s.Configure(dnssrv.Options{
		Zone:   zone,
		Listen: "127.0.0.1:0",
		NS:     "ns1." + zone,
		NSIP:   "192.0.2.10",
	})
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	t.Cleanup(func() { _ = s.Configure(dnssrv.Options{}) })
	addr := s.Status().Listen
	if addr == "" || addr == "127.0.0.1:0" {
		t.Fatalf("server did not report a real address: %q", addr)
	}
	return s, addr
}

func ask(t *testing.T, addr, name string, qtype uint16) *dns.Msg {
	t.Helper()
	c := &dns.Client{Timeout: 5 * time.Second}
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	resp, _, err := c.Exchange(m, addr)
	if err != nil {
		t.Fatalf("exchange %s: %v", name, err)
	}
	return resp
}

func txtValues(m *dns.Msg) []string {
	out := []string{}
	for _, rr := range m.Answer {
		if v, ok := rr.(*dns.TXT); ok {
			out = append(out, v.Txt...)
		}
	}
	return out
}

// The validator reads a TXT that was just published, and both the root domain
// and its wildcard land on the same name with different values.
func TestServesTXTSameNameManyValues(t *testing.T) {
	s, addr := serve(t, "")

	name := "fuhwa.example.com." + zone
	if err := s.Put(name, "first-value"); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := s.Put(name, "second-value"); err != nil {
		t.Fatalf("put: %v", err)
	}

	resp := ask(t, addr, name, dns.TypeTXT)
	if resp.Rcode != dns.RcodeSuccess {
		t.Fatalf("rcode %s", dns.RcodeToString[resp.Rcode])
	}
	got := txtValues(resp)
	if len(got) != 2 {
		t.Fatalf("want two values on one name, got %v", got)
	}
	if !resp.Authoritative {
		t.Fatal("answer must be authoritative")
	}

	// Deleting one value must leave the other: the two validations overlap.
	if err := s.Delete(name, "first-value"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	got = txtValues(ask(t, addr, name, dns.TypeTXT))
	if len(got) != 1 || got[0] != "second-value" {
		t.Fatalf("delete took the wrong value: %v", got)
	}
}

// A name inside the zone without a challenge is NXDOMAIN, which is what tells a
// validator the record really is missing rather than SERVFAIL.
func TestMissingNameIsNXDOMAIN(t *testing.T) {
	_, addr := serve(t, "")
	resp := ask(t, addr, "nothing."+zone, dns.TypeTXT)
	if resp.Rcode != dns.RcodeNameError {
		t.Fatalf("rcode %s, want NXDOMAIN", dns.RcodeToString[resp.Rcode])
	}
	if len(resp.Ns) == 0 {
		t.Fatal("NXDOMAIN should carry the SOA")
	}
}

// Names outside the zone are refused, so a misdirected card cannot make this
// server answer for someone else's domain.
func TestOutsideZoneIsRefused(t *testing.T) {
	_, addr := serve(t, "")
	resp := ask(t, addr, "example.org", dns.TypeTXT)
	if resp.Rcode != dns.RcodeRefused {
		t.Fatalf("rcode %s, want REFUSED", dns.RcodeToString[resp.Rcode])
	}
}

// The delegation works only if the zone names its own nameserver and the address
// is returned as glue; both are checked here.
func TestZoneNSAndGlue(t *testing.T) {
	_, addr := serve(t, "")

	resp := ask(t, addr, zone, dns.TypeNS)
	if len(resp.Answer) != 1 {
		t.Fatalf("want one NS, got %v", resp.Answer)
	}
	if ns, ok := resp.Answer[0].(*dns.NS); !ok || ns.Ns != "ns1."+zone+"." {
		t.Fatalf("ns answer: %v", resp.Answer)
	}
	if len(resp.Extra) == 0 {
		t.Fatal("NS answer should carry the glue A")
	}

	a := ask(t, addr, "ns1."+zone, dns.TypeA)
	if len(a.Answer) != 1 {
		t.Fatalf("glue A: %v", a.Answer)
	}
	if rr, ok := a.Answer[0].(*dns.A); !ok || rr.A.String() != "192.0.2.10" {
		t.Fatalf("glue address: %v", a.Answer)
	}

	if soa := ask(t, addr, zone, dns.TypeSOA); len(soa.Answer) != 1 {
		t.Fatalf("soa: %v", soa.Answer)
	}
}

// Writes are bounded by the zone, not by the caller.
func TestPutOutsideZoneRejected(t *testing.T) {
	s, _ := serve(t, "")
	if err := s.Put("evil.example.org", "v"); err == nil {
		t.Fatal("put outside the zone must fail")
	}
	if err := s.Put(zone, "v"); err != nil {
		t.Fatalf("apex record must be allowed: %v", err)
	}
	if len(s.Status().Records) != 1 {
		t.Fatalf("records: %+v", s.Status().Records)
	}
}

// A Master restart in the middle of a validation must find the record again.
func TestRecordsSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acme-dns.json")
	s, _ := serve(t, path)
	name := "keep.example.com." + zone
	if err := s.Put(name, "still-here"); err != nil {
		t.Fatalf("put: %v", err)
	}
	_ = s.Configure(dnssrv.Options{})

	_, addr2 := serve(t, path)
	if got := txtValues(ask(t, addr2, name, dns.TypeTXT)); len(got) != 1 || got[0] != "still-here" {
		t.Fatalf("record did not survive the restart: %v", got)
	}

	// An expired record is dropped on load instead of being served stale.
	raw := []byte(`{"records":[{"name":"gone.example.com.` + zone + `","value":"old","expires":"2020-01-01T00:00:00Z"}]}`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	third := dnssrv.New(path)
	if len(third.Status().Records) != 0 {
		t.Fatalf("expired record loaded: %+v", third.Status().Records)
	}
}

// Turning the policy off stops the listener but keeps the zone records, so a
// policy edit flapping in the panel does not lose a validation already running.
func TestConfigureOffKeepsRecords(t *testing.T) {
	s, _ := serve(t, "")
	name := "keep.example.com." + zone
	if err := s.Put(name, "v"); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := s.Configure(dnssrv.Options{}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	st := s.Status()
	if st.Running || len(st.Records) != 1 {
		t.Fatalf("after stop: %+v", st)
	}
}

// A bad NS address must not leave a half-started listener behind.
func TestConfigureRejectsIncompleteZone(t *testing.T) {
	s := dnssrv.New("")
	if err := s.Configure(dnssrv.Options{Zone: zone, Listen: "127.0.0.1:0", NS: "ns1." + zone}); err == nil {
		t.Fatal("missing NS address must fail")
	}
	st := s.Status()
	if st.Running || st.Error == "" {
		t.Fatalf("status after a rejected configure: %+v", st)
	}
}

// The panel shows the address the socket really got, so the operator can point
// the registrar at it without guessing.
func TestStatusReportsBoundAddress(t *testing.T) {
	_, addr := serve(t, "")
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" || port == "0" {
		t.Fatalf("bound address %q", addr)
	}
}
