package api

import (
	"net/http"
	"strings"

	"golang.zx2c4.com/wireguard/src/core"
)

// nginxNodeView is one mother card as the nginx panel needs it: identity plus
// the configured spec and the last status the agent reported.
type nginxNodeView struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Cluster    string            `json:"cluster,omitempty"`
	Address    string            `json:"address"`
	ListenPort uint16            `json:"listenPort"`
	Online     bool              `json:"online"`
	Disabled   bool              `json:"disabled"`
	Nginx      *core.NginxConfig `json:"nginx,omitempty"`
	Status     *core.NginxStatus `json:"status,omitempty"`
}

type nginxView struct {
	Nodes []nginxNodeView  `json:"nodes"`
	Certs []core.NginxCert `json:"certs"`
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
	out := nginxView{Nodes: []nginxNodeView{}, Certs: []core.NginxCert{}}
	m := s.store.Snapshot()
	statuses := s.hub.NginxStatuses()
	for _, n := range m.Nodes {
		if !n.IsMagnetParent() || n.Disabled {
			continue
		}
		v := nginxNodeView{
			ID:         n.ID,
			Name:       n.Name,
			Cluster:    n.Cluster,
			Address:    n.Address,
			ListenPort: n.ListenPort,
			Online:     s.hub.IsConnected(n.ID),
			Disabled:   n.Disabled,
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

// handleNginxNode stores one mother's spec. Body is a core.NginxConfig; sending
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

// handleNginxCerts manages Master's shared certificate library.
func (s *Server) handleNginxCerts(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	switch r.Method {
	case http.MethodPost:
		var body struct {
			Name    string `json:"name"`
			CertPEM string `json:"certPem"`
			KeyPEM  string `json:"keyPem"`
		}
		if err := readJSON(r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		cert, err := s.store.PutNginxCert(body.Name, body.CertPEM, body.KeyPEM)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, cert)
	case http.MethodDelete:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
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
