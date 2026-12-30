// Package dnssrv is the authoritative DNS Master runs for the ACME delegation
// zone. A site publishes exactly one CNAME into that zone
// (_acme-challenge.example.com -> example.com.<zone>) and the validation TXT is
// written here, so no third-party DNS account or API token is involved.
//
// One zone holds one record name per certificate, so a thousand sites are a
// thousand names in the same zone; the zone itself is delegated once.
package dnssrv

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

const (
	// defaultTTL is what every answer carries: a challenge record lives minutes,
	// so nothing is worth caching longer.
	defaultTTL = 60
	// recordTTL bounds a record a card forgot to remove, e.g. a card that died
	// between publishing and accepting.
	recordTTL = time.Hour
)

// Options is the zone this server answers for. An empty Zone stops it.
type Options struct {
	Zone   string
	Listen string
	NS     string
	NSIP   string
	TTL    uint32
}

func (o Options) normalized() Options {
	o.Zone = strings.Trim(strings.ToLower(strings.TrimSpace(o.Zone)), ".")
	o.Listen = strings.TrimSpace(o.Listen)
	if o.Listen == "" {
		o.Listen = ":53"
	}
	o.NS = strings.Trim(strings.ToLower(strings.TrimSpace(o.NS)), ".")
	o.NSIP = strings.TrimSpace(o.NSIP)
	if o.TTL == 0 {
		o.TTL = defaultTTL
	}
	return o
}

// Record is one published TXT, as the panel shows it.
type Record struct {
	Name    string    `json:"name"`
	Value   string    `json:"value"`
	Expires time.Time `json:"expires"`
}

// Status is the panel's view of the built-in DNS: what it answers for, whether
// it is listening, and which challenges are published right now.
type Status struct {
	Zone    string   `json:"zone,omitempty"`
	Listen  string   `json:"listen,omitempty"`
	NS      string   `json:"ns,omitempty"`
	NSIP    string   `json:"nsIp,omitempty"`
	Running bool     `json:"running"`
	Error   string   `json:"error,omitempty"`
	Records []Record `json:"records"`
}

// Server answers for one zone and holds the challenge records in memory, backed
// by a JSON file so a Master restart does not lose a validation in flight.
type Server struct {
	mu   sync.Mutex
	path string
	opts Options
	recs map[string]map[string]time.Time // name -> value -> expiry
	udp  *dns.Server
	tcp  *dns.Server
	// bound is the address actually listening, so a panel asking for :53 and a
	// test asking for port 0 both see where the zone really answers.
	bound   string
	running bool
	err     string
}

// New loads the records persisted at path.
func New(path string) *Server {
	s := &Server{path: path, recs: map[string]map[string]time.Time{}}
	s.load()
	return s
}

// Configure makes the server answer for opts, restarting the listeners when the
// zone or address changed. An empty zone stops it and keeps the records.
func (s *Server) Configure(opts Options) error {
	o := opts.normalized()
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.Zone != "" && o.NS == "" {
		s.err = "委派区缺少 NS 名称"
		s.stop()
		return fmt.Errorf("%s", s.err)
	}
	if o.Zone != "" && net.ParseIP(o.NSIP) == nil {
		s.err = "委派区缺少 NS 地址"
		s.stop()
		return fmt.Errorf("%s", s.err)
	}
	samePlace := s.opts.Zone == o.Zone && s.opts.Listen == o.Listen
	s.opts = o
	if o.Zone == "" {
		s.stop()
		s.err = ""
		return nil
	}
	s.prune()
	if samePlace && s.running {
		s.err = ""
		return nil
	}
	s.stop()
	if err := s.start(); err != nil {
		s.err = err.Error()
		return err
	}
	s.err = ""
	return nil
}

// Status reports the current state for the panel.
func (s *Server) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	st := Status{
		Zone:   s.opts.Zone,
		Listen: s.opts.Listen,
		NS:     s.opts.NS,
		NSIP:   s.opts.NSIP,
		Error:  s.err,
		// Running is false once a bind failed, so the panel can show the address
		// that was asked for next to the reason it did not come up.
		Running: s.running,
		Records: []Record{},
	}
	if s.running && s.bound != "" {
		st.Listen = s.bound
	}
	now := time.Now()
	for name, values := range s.recs {
		for value, exp := range values {
			if exp.After(now) {
				st.Records = append(st.Records, Record{Name: name, Value: value, Expires: exp.UTC()})
			}
		}
	}
	return st
}

// Put publishes one TXT value. A name can hold several values at once: the root
// domain and its wildcard are validated on the same name with different values.
func (s *Server) Put(name, value string) error {
	name, err := s.cleanName(name)
	if err != nil {
		return err
	}
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("txt value is empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	if s.recs[name] == nil {
		s.recs[name] = map[string]time.Time{}
	}
	s.recs[name][value] = time.Now().Add(recordTTL)
	return s.save()
}

// Delete removes one value and keeps whatever else the name still needs.
func (s *Server) Delete(name, value string) error {
	name, err := s.cleanName(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if values, ok := s.recs[name]; ok {
		delete(values, value)
		if len(values) == 0 {
			delete(s.recs, name)
		}
	}
	return s.save()
}

// cleanName keeps writes inside the zone, so a card can never publish anywhere
// else on this server.
func (s *Server) cleanName(name string) (string, error) {
	n := strings.Trim(strings.ToLower(strings.TrimSpace(name)), ".")
	if n == "" {
		return "", fmt.Errorf("record name is empty")
	}
	if s.opts.Zone == "" {
		return "", fmt.Errorf("内置 DNS 没有委派区")
	}
	if n != s.opts.Zone && !strings.HasSuffix(n, "."+s.opts.Zone) {
		return "", fmt.Errorf("%s 不在委派区 %s 内", n, s.opts.Zone)
	}
	return n, nil
}

// prune drops records whose validation never finished.
func (s *Server) prune() {
	now := time.Now()
	for name, values := range s.recs {
		for value, exp := range values {
			if !exp.After(now) {
				delete(values, value)
			}
		}
		if len(values) == 0 {
			delete(s.recs, name)
		}
	}
}

func (s *Server) start() error {
	ln, err := net.Listen("tcp", s.opts.Listen)
	if err != nil {
		return fmt.Errorf("内置 DNS 监听 %s 失败: %v", s.opts.Listen, err)
	}
	host, _, _ := net.SplitHostPort(s.opts.Listen)
	if host == "" {
		host = "0.0.0.0"
	}
	// UDP must sit on the same port TCP landed on, which matters when the panel
	// (or a test) asks for port 0.
	udpAddr := net.JoinHostPort(host, strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	pc, err := net.ListenPacket("udp", udpAddr)
	if err != nil {
		_ = ln.Close()
		return fmt.Errorf("内置 DNS 监听 %s 失败: %v", udpAddr, err)
	}
	h := dns.HandlerFunc(s.answer)
	// Bind the goroutines to locals: a later stop clears the fields.
	udp := &dns.Server{PacketConn: pc, Handler: h}
	tcp := &dns.Server{Listener: ln, Handler: h}
	s.udp, s.tcp = udp, tcp
	s.bound = ln.Addr().String()
	go func() { _ = udp.ActivateAndServe() }()
	go func() { _ = tcp.ActivateAndServe() }()
	s.running = true
	return nil
}

func (s *Server) stop() {
	// Handlers take the same lock as the caller, so shutdown must not wait for
	// them forever; a second is more than a TXT answer needs.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if s.udp != nil {
		_ = s.udp.ShutdownContext(ctx)
		s.udp = nil
	}
	if s.tcp != nil {
		_ = s.tcp.ShutdownContext(ctx)
		s.tcp = nil
	}
	s.running = false
	s.bound = ""
}

// answer serves SOA/NS for the zone, the glue A of the nameserver, and the TXT
// records published for challenges. Everything else inside the zone is a name
// that does not exist, which is what a validator needs to hear.
func (s *Server) answer(w dns.ResponseWriter, req *dns.Msg) {
	if len(req.Question) != 1 {
		bad := new(dns.Msg)
		bad.SetRcode(req, dns.RcodeFormatError)
		_ = w.WriteMsg(bad)
		return
	}
	s.mu.Lock()
	zone := s.opts.Zone
	ns := s.opts.NS
	nsIP := s.opts.NSIP
	ttl := s.opts.TTL
	if ttl == 0 {
		ttl = defaultTTL
	}
	values := make([]string, 0, 4)
	name := strings.Trim(strings.ToLower(req.Question[0].Name), ".")
	for v := range s.recs[name] {
		values = append(values, v)
	}
	s.mu.Unlock()

	resp := new(dns.Msg)
	resp.SetReply(req)
	resp.Authoritative = true
	q := req.Question[0]
	if zone == "" || (name != zone && !strings.HasSuffix(name, "."+zone)) {
		// Not ours: refuse instead of pretending the name does not exist.
		resp.Rcode = dns.RcodeRefused
		_ = w.WriteMsg(resp)
		return
	}
	soa := s.soa(zone, ns, ttl)
	fqdn := dns.Fqdn(name)

	switch q.Qtype {
	case dns.TypeSOA:
		if name == zone {
			resp.Answer = append(resp.Answer, soa)
		} else {
			resp.Ns = append(resp.Ns, soa)
		}
	case dns.TypeNS:
		if name == zone {
			resp.Answer = append(resp.Answer, &dns.NS{
				Hdr: dns.RR_Header{Name: dns.Fqdn(zone), Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: ttl},
				Ns:  dns.Fqdn(ns),
			})
			if ip := net.ParseIP(nsIP); ip != nil {
				resp.Extra = append(resp.Extra, s.addr(dns.Fqdn(ns), ip, ttl))
			}
		} else {
			resp.Ns = append(resp.Ns, soa)
		}
	case dns.TypeA, dns.TypeAAAA:
		if ip := net.ParseIP(nsIP); ip != nil && name == ns {
			if rr := s.addr(fqdn, ip, ttl); (q.Qtype == dns.TypeA) == (rr.Header().Rrtype == dns.TypeA) {
				resp.Answer = append(resp.Answer, rr)
				break
			}
		}
		resp.Ns = append(resp.Ns, soa)
	case dns.TypeTXT:
		if len(values) == 0 {
			// The zone itself exists, so only a name below it can be NXDOMAIN.
			if name != zone {
				resp.Rcode = dns.RcodeNameError
			}
			resp.Ns = append(resp.Ns, soa)
			break
		}
		for _, v := range values {
			resp.Answer = append(resp.Answer, &dns.TXT{
				Hdr: dns.RR_Header{Name: fqdn, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: ttl},
				Txt: []string{v},
			})
		}
	default:
		resp.Ns = append(resp.Ns, soa)
	}
	_ = w.WriteMsg(resp)
}

func (s *Server) soa(zone, ns string, ttl uint32) dns.RR {
	return &dns.SOA{
		Hdr:     dns.RR_Header{Name: dns.Fqdn(zone), Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: ttl},
		Ns:      dns.Fqdn(ns),
		Mbox:    dns.Fqdn("hostmaster." + zone),
		Serial:  uint32(time.Now().Unix() / 60),
		Refresh: 3600,
		Retry:   600,
		Expire:  86400,
		Minttl:  ttl,
	}
}

func (s *Server) addr(name string, ip net.IP, ttl uint32) dns.RR {
	if v4 := ip.To4(); v4 != nil {
		return &dns.A{Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: ttl}, A: v4}
	}
	return &dns.AAAA{Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: ttl}, AAAA: ip}
}

type zoneFile struct {
	Records []Record `json:"records"`
}

func (s *Server) load() {
	if s.path == "" {
		return
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var zf zoneFile
	if err := json.Unmarshal(b, &zf); err != nil {
		return
	}
	now := time.Now()
	for _, r := range zf.Records {
		name := strings.Trim(strings.ToLower(strings.TrimSpace(r.Name)), ".")
		if name == "" || r.Value == "" || !r.Expires.After(now) {
			continue
		}
		if s.recs[name] == nil {
			s.recs[name] = map[string]time.Time{}
		}
		s.recs[name][r.Value] = r.Expires
	}
}

// save writes the zone file through a temp file so a crash cannot leave a
// half-written zone behind.
func (s *Server) save() error {
	if s.path == "" {
		return nil
	}
	now := time.Now()
	out := zoneFile{Records: []Record{}}
	for name, values := range s.recs {
		for value, exp := range values {
			if exp.After(now) {
				out.Records = append(out.Records, Record{Name: name, Value: value, Expires: exp.UTC()})
			}
		}
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o750); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
