package api

import (
	"net/http"
	"strings"

	"golang.zx2c4.com/wireguard/src/core"
	"golang.zx2c4.com/wireguard/src/master/dnssrv"
)

// The ACME delegation zone can be served by Master itself instead of a
// third-party DNS API. Cards then publish their validation TXT through Master,
// which keeps the zone and answers for it on :53.

// dnsOptions maps the stored policy onto the DNS server's own options.
func dnsOptions(p core.NginxAcme) dnssrv.Options {
	if !p.MasterDNS() {
		return dnssrv.Options{}
	}
	return dnssrv.Options{
		Zone:   p.DNSZone,
		Listen: p.DNSListen,
		NS:     p.DNSNS,
		NSIP:   p.DNSNSIP,
	}
}

// configureDNS applies the policy to the built-in server. A failure (a port
// already in use, a zone without nameserver) is kept in the server status so the
// panel can show it instead of silently answering nothing.
func (s *Server) configureDNS(p core.NginxAcme) {
	if s.dns == nil {
		return
	}
	_ = s.dns.Configure(dnsOptions(p))
}

// handleAcmeDNS reports the built-in authoritative DNS for the panel.
func (s *Server) handleAcmeDNS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireAdmin(w, r) {
		return
	}
	if s.dns == nil {
		writeJSON(w, http.StatusOK, dnssrv.Status{Records: []dnssrv.Record{}})
		return
	}
	writeJSON(w, http.StatusOK, s.dns.Status())
}

// acmeTXTRequest is one challenge record a card publishes or removes.
type acmeTXTRequest struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// handleAcmeTXT publishes or removes a challenge TXT on behalf of a card. The
// caller proves itself with the same node token it uses for its config, so no
// browser session is involved.
func (s *Server) handleAcmeTXT(w http.ResponseWriter, r *http.Request) {
	tok := bearerToken(r)
	if tok == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing bearer token"})
		return
	}
	if _, err := s.store.DesiredForToken(tok); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": errUnauthorized})
		return
	}
	if s.dns == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "内置 DNS 未运行"})
		return
	}
	if r.Method == http.MethodDelete {
		// A DELETE echo carries the pair in the query string, which keeps the
		// cleanup path free of a body a proxy might drop.
		name := r.URL.Query().Get("name")
		value := r.URL.Query().Get("value")
		if err := s.dns.Delete(name, value); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body acmeTXTRequest
	if err := readJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.dns.Put(strings.TrimSpace(body.Name), strings.TrimSpace(body.Value)); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
