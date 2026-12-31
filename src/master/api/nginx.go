package api

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"golang.zx2c4.com/wireguard/src/core"
	"golang.zx2c4.com/wireguard/src/master/dnssrv"
)

// acmePolicy is what the UI needs to know about automatic certificates. The DNS
// token is a secret, so the view only carries DNSReady.
func (s *Server) acmePolicy() core.NginxAcme {
	return s.store.AcmePolicy().Masked()
}

// nginxNodeView is one card as the nginx panel needs it: identity plus the
// configured spec and the last status the agent reported.
type nginxNodeView struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Cluster    string            `json:"cluster,omitempty"`
	Address    string            `json:"address"`
	ListenPort uint16            `json:"listenPort"`
	Online     bool              `json:"online"`
	Disabled   bool              `json:"disabled"`
	Mother     bool              `json:"mother"`
	Nginx      *core.NginxConfig `json:"nginx,omitempty"`
	Status     *core.NginxStatus `json:"status,omitempty"`
}

type nginxView struct {
	Nodes []nginxNodeView  `json:"nodes"`
	Certs []core.NginxCert `json:"certs"`
	// Acme tells the UI whether automatic certificates are available at all.
	Acme core.NginxAcme `json:"acme"`
	// CertGroups is every certificate the panel can apply for: one row per
	// registrable domain, listing the sites that have to serve it.
	CertGroups []nginxCertGroup `json:"certGroups"`
	// DNS is Master's built-in authoritative zone, when the policy uses it.
	DNS *dnssrv.Status `json:"dns,omitempty"`
}

// nginxCertGroup is one certificate to apply for and deploy. Base is the
// registrable domain that names the files, Domains what the order must cover
// (root plus wildcard when the policy asks for it).
type nginxCertGroup struct {
	Base    string             `json:"base"`
	Domains []string           `json:"domains"`
	Sites   []nginxCertSiteRef `json:"sites"`
	// CNAME and CNAMETarget are the record the operator has to publish for this
	// row: the domain's _acme-challenge pointing at the name reserved for it in
	// the delegation zone. Every domain gets its own name, so the panel shows the
	// exact target instead of letting all rows aim at the zone apex.
	CNAME       string `json:"cname,omitempty"`
	CNAMETarget string `json:"cnameTarget,omitempty"`
}

// nginxCertSiteRef points at one site that has to serve the group's
// certificate, with the flags the panel needs to decide what to change.
type nginxCertSiteRef struct {
	NodeID string `json:"nodeId"`
	Node   string `json:"nodeName,omitempty"`
	SiteID string `json:"siteId"`
	Name   string `json:"name"`
	Auto   bool   `json:"auto"`
	TLS    bool   `json:"tls"`
}

func (s *Server) handleNginx(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireAdmin(w, r) {
		return
	}
	view, err := s.nginxView()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) nginxView() (nginxView, error) {
	out := nginxView{Nodes: []nginxNodeView{}, Certs: []core.NginxCert{}, Acme: s.acmePolicy(), CertGroups: []nginxCertGroup{}}
	if s.dns != nil {
		st := s.dns.Status()
		out.DNS = &st
	}
	m := s.store.Snapshot()
	statuses := s.hub.NginxStatuses()
	for _, n := range m.Nodes {
		// Every card can host nginx now; the mother flag is informational so the
		// tree can still show the topology the way it is wired.
		v := nginxNodeView{
			ID:         n.ID,
			Name:       n.Name,
			Cluster:    n.Cluster,
			Address:    n.Address,
			ListenPort: n.ListenPort,
			Online:     s.hub.IsConnected(n.ID),
			Disabled:   n.Disabled,
			Mother:     n.IsMagnetParent(),
			Nginx:      n.Nginx,
		}
		if st, ok := statuses[n.ID]; ok {
			cp := st
			v.Status = &cp
		}
		out.Nodes = append(out.Nodes, v)
	}
	certs, err := s.store.NginxCerts()
	if err != nil {
		return out, err
	}
	if certs != nil {
		out.Certs = certs
	}
	out.CertGroups = certGroups(m.Nodes, out.Acme.Wildcard, out.Nodes, out.Acme)
	return out, nil
}

// certGroups folds every enabled site of every managed card into one row per
// registrable domain. Sites whose server_name is not a public domain (an IP, a
// bare hostname) are skipped: no ACME order can cover them. Each row also carries
// the CNAME its domain needs when the policy validates through DNS.
func certGroups(nodes []core.Node, wildcard bool, views []nginxNodeView, acme core.NginxAcme) []nginxCertGroup {
	names := map[string]string{}
	for _, v := range views {
		names[v.ID] = v.Name
	}
	groups := map[string]*nginxCertGroup{}
	var order []string
	for _, n := range nodes {
		if n.Nginx == nil || !n.Nginx.Enabled {
			continue
		}
		for _, site := range n.Nginx.Sites {
			if !site.Enabled {
				continue
			}
			base, domains, err := core.AutoCertGroup(site.Name, wildcard)
			if err != nil {
				continue
			}
			g := groups[base]
			if g == nil {
				g = &nginxCertGroup{Base: base, Domains: []string{}, Sites: []nginxCertSiteRef{}}
				groups[base] = g
				order = append(order, base)
			}
			for _, d := range domains {
				if !contains(g.Domains, d) {
					g.Domains = append(g.Domains, d)
				}
			}
			tls := site.TLS != nil && hasTLSPort(site.Listens)
			g.Sites = append(g.Sites, nginxCertSiteRef{
				NodeID: n.ID,
				Node:   names[n.ID],
				SiteID: site.ID,
				Name:   site.Name,
				Auto:   site.TLS != nil && site.TLS.Auto,
				TLS:    tls,
			})
		}
	}
	sort.Strings(order)
	out := make([]nginxCertGroup, 0, len(order))
	for _, base := range order {
		g := *groups[base]
		// The panel prints this pair verbatim, so a domain always delegates to a
		// name of its own inside the zone rather than to the zone apex, where
		// every domain's values would pile up on one name.
		if acme.UsesDNS() {
			if target := acme.DelegationName(base); target != "" {
				g.CNAME = "_acme-challenge." + base
				g.CNAMETarget = target
			}
		}
		out = append(out, g)
	}
	return out
}

func hasTLSPort(listens []core.NginxListen) bool {
	for _, l := range listens {
		if l.TLS {
			return true
		}
	}
	return false
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// handleNginxNode stores one card's spec. Body is a core.NginxConfig; sending
// {"enabled":false} keeps the config but asks the agent to stop and clean up.
func (s *Server) handleNginxNode(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id query required"})
		return
	}
	switch r.Method {
	case http.MethodPut, http.MethodPost:
		var cfg core.NginxConfig
		if err := readJSON(r, &cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := s.store.PutNodeNginx(id, &cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.pushAll()
		view, err := s.nginxView()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, view)
	case http.MethodDelete:
		// "Forget" = stop and wipe sites. A nil config would leave the agent
		// with nothing to reconcile, so the old instance would keep running;
		// storing a disabled empty config makes the teardown explicit.
		if err := s.store.PutNodeNginx(id, &core.NginxConfig{Enabled: false}); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.pushAll()
		view, err := s.nginxView()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, view)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleNginxAcme stores the global automatic-certificate policy. The picture
// shows the result so the panel can re-render from one response.
func (s *Server) handleNginxAcme(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	switch r.Method {
	case http.MethodPut, http.MethodPost:
		var body core.NginxAcme
		if err := readJSON(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		// An empty token means "keep the stored one": the browser never receives
		// it back, so leaving the field blank must not wipe it.
		if strings.TrimSpace(body.DNSToken) == "" {
			body.DNSToken = s.store.AcmePolicy().DNSToken
		}
		p, err := core.NormalizeNginxAcme(body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := s.store.SaveAcmePolicy(p); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		// Master's own DNS follows the stored policy: switching provider, zone or
		// listen address takes effect here, and a bind failure shows in the view.
		s.configureDNS(p)
		s.pushAll()
		view, err := s.nginxView()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, view)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleNginxCerts manages the certificate library. It is deliberately
// read-only apart from DELETE: certificates are produced by the cards' built-in
// ACME client, never pasted in, so there is no POST here.
func (s *Server) handleNginxCerts(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	switch r.Method {
	case http.MethodGet:
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id query required"})
			return
		}
		s.writeCertZip(w, id)
	case http.MethodDelete:
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id query required"})
			return
		}
		if err := s.store.DeleteNginxCert(id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// writeCertZip streams fullchain.pem + privkey.pem as one archive. The private
// key only ever exists because a card reported it, so this is the one way an
// admin can take it away for external use.
func (s *Server) writeCertZip(w http.ResponseWriter, id string) {
	cert, err := s.store.CertBodies(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if cert.CertPEM == "" || cert.KeyPEM == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "certificate has no PEM bodies stored"})
		return
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := []struct {
		name string
		body string
	}{
		{"fullchain.pem", cert.CertPEM},
		{"privkey.pem", cert.KeyPEM},
		{"README.txt", fmt.Sprintf("domain: %s\nnotAfter: %s\nsource: %s\n", strings.Join(cert.Domains, ", "), cert.NotAfter.Format("2006-01-02"), cert.Source)},
	}
	for _, f := range files {
		entry, err := zw.Create(f.name)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if _, err := entry.Write([]byte(f.body)); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	if err := zw.Close(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	name := cert.Name
	if name == "" {
		name = id
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+sanitizeFileName(name)+`.zip"`)
	w.Header().Set("Content-Length", fmt.Sprint(buf.Len()))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func sanitizeFileName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		return "certificate"
	}
	return out
}
