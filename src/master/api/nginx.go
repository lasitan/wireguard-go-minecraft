package api

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"strings"

	"golang.zx2c4.com/wireguard/src/core"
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
	out := nginxView{Nodes: []nginxNodeView{}, Certs: []core.NginxCert{}, Acme: s.acmePolicy()}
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
	return out, nil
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
