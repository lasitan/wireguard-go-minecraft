package store

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/src/core"
)

// PutNodeNginx replaces the nginx config of one card. Any card can serve sites:
// the role only decides whether it already runs WireGuard listeners, not
// whether it can terminate HTTP.
func (s *Store) PutNodeNginx(nodeID string, cfg *core.NginxConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadMeshLocked()
	if err != nil {
		return err
	}
	n := m.FindNode(nodeID)
	if n == nil {
		return fmt.Errorf("node %q not found", nodeID)
	}
	if err := core.ValidateNginxConfig(cfg); err != nil {
		return err
	}
	if cfg != nil {
		certs, err := s.nginxCertMapLocked()
		if err != nil {
			return err
		}
		for _, site := range cfg.Sites {
			if site.TLS == nil || site.TLS.Auto {
				// Auto sites obtain their own certificate on the card.
				continue
			}
			if _, ok := certs[site.TLS.CertID]; !ok {
				return fmt.Errorf("site %s references unknown certificate %s", site.ID, site.TLS.CertID)
			}
		}
	}
	n.Nginx = cfg
	m.Revision++
	return s.replaceMeshLocked(m)
}

// CertBodies returns one certificate including its PEM pair, for the zip
// download the UI offers.
func (s *Store) CertBodies(id string) (core.NginxCert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.nginxCertMapLocked()
	if err != nil {
		return core.NginxCert{}, err
	}
	c, ok := all[id]
	if !ok {
		return core.NginxCert{}, fmt.Errorf("certificate %q not found", id)
	}
	return c, nil
}

// UpsertACMECert mirrors a certificate a card obtained through ACME. One row
// per (card, primary domain): renewals update the existing row instead of
// piling up new entries.
func (s *Store) UpsertACMECert(nodeID string, rep core.NginxCertReport) error {
	if len(rep.Domains) == 0 || rep.CertPEM == "" || rep.KeyPEM == "" {
		return nil
	}
	primary := strings.ToLower(strings.TrimSpace(rep.Domains[0]))
	if primary == "" {
		return nil
	}
	block, _ := pem.Decode([]byte(rep.CertPEM))
	if block == nil {
		return fmt.Errorf("acme cert for %s is not valid PEM", primary)
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return err
	}
	// A card's self-signed placeholder is not a certificate an operator can hand
	// to another site: it only covers the machine that wrote it. Keeping it out of
	// the library leaves the panel showing the truth, one placeholder on the card
	// until a CA signs. Judging by the file itself also covers cards still running
	// an agent that cannot flag it.
	if rep.SelfSigned || leaf.Issuer.String() == leaf.Subject.String() {
		return nil
	}
	keyBlock, _ := pem.Decode([]byte(rep.KeyPEM))
	if keyBlock == nil {
		return fmt.Errorf("acme key for %s is not valid PEM", primary)
	}
	if err := matchKey(keyBlock.Bytes, leaf); err != nil {
		return fmt.Errorf("acme pair for %s: %w", primary, err)
	}
	domainsJSON, err := json.Marshal(rep.Domains)
	if err != nil {
		return err
	}
	certPEM := normalizePEM(rep.CertPEM)
	keyPEM := normalizePEM(rep.KeyPEM)
	notAfter := leaf.NotAfter.UTC()

	s.mu.Lock()
	defer s.mu.Unlock()
	var id string
	err = s.db.QueryRow(`SELECT id FROM nginx_certs WHERE source = 'acme' AND node_id = ? AND name = ?`, nodeID, primary).Scan(&id)
	switch {
	case err == nil:
		_, err = s.db.Exec(`UPDATE nginx_certs SET cert_pem = ?, key_pem = ?, not_after = ?, domains_json = ? WHERE id = ?`,
			certPEM, keyPEM, formatTime(notAfter), string(domainsJSON), id)
		return err
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	id, err = newCertID()
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO nginx_certs(id, name, cert_pem, key_pem, not_after, created_at, domains_json, source, node_id) VALUES(?,?,?,?,?,?,?,'acme',?)`,
		id, primary, certPEM, keyPEM, formatTime(notAfter), formatTime(time.Now().UTC()), string(domainsJSON), nodeID)
	return err
}

// NginxCerts returns the certificate library without PEM bodies.
func (s *Store) NginxCerts() ([]core.NginxCert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.nginxCertMapLocked()
	if err != nil {
		return nil, err
	}
	out := make([]core.NginxCert, 0, len(all))
	for _, c := range all {
		out = append(out, c.Public())
	}
	// stable order: newest first
	sortCertsNewestFirst(out)
	return out, nil
}

func sortCertsNewestFirst(list []core.NginxCert) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j].CreatedAt.After(list[j-1].CreatedAt); j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
}

// nginxCertMapLocked loads the full library including PEM bodies (rendering
// needs them). Keys are cert ids.
func (s *Store) nginxCertMapLocked() (map[string]core.NginxCert, error) {
	rows, err := s.db.Query(`SELECT id, name, cert_pem, key_pem, not_after, created_at, domains_json, source, node_id FROM nginx_certs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]core.NginxCert{}
	for rows.Next() {
		var c core.NginxCert
		var notAfter, createdAt, domainsJSON string
		if err := rows.Scan(&c.ID, &c.Name, &c.CertPEM, &c.KeyPEM, &notAfter, &createdAt, &domainsJSON, &c.Source, &c.NodeID); err != nil {
			return nil, err
		}
		c.NotAfter = parseTime(notAfter)
		c.CreatedAt = parseTime(createdAt)
		if domainsJSON != "" {
			_ = json.Unmarshal([]byte(domainsJSON), &c.Domains)
		}
		if c.Source == "" {
			c.Source = "manual"
		}
		out[c.ID] = c
	}
	return out, rows.Err()
}

// DeleteNginxCert removes a certificate, refusing while any card still uses it
// so a live site cannot lose its cert by accident. Deleting an ACME entry is
// how an admin stops paying attention to a domain: renewals resume only after
// the site stops referencing it.
func (s *Store) DeleteNginxCert(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.loadMeshLocked()
	if err != nil {
		return err
	}
	for _, n := range m.Nodes {
		if n.Nginx == nil {
			continue
		}
		for _, site := range n.Nginx.Sites {
			if site.TLS == nil {
				continue
			}
			if site.TLS.Auto {
				// Auto sites reference no library id; they are not affected.
				continue
			}
			if site.TLS.CertID == id {
				return fmt.Errorf("certificate %s is used by %s / %s", id, n.Name, site.Name)
			}
		}
	}
	res, err := s.db.Exec(`DELETE FROM nginx_certs WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("certificate %q not found", id)
	}
	return nil
}

func matchKey(der []byte, leaf *x509.Certificate) error {
	var pub crypto.PublicKey
	if k, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		pub = &k.PublicKey
	} else if k, err := x509.ParseECPrivateKey(der); err == nil {
		pub = &k.PublicKey
	} else if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		switch v := k.(type) {
		case *rsa.PrivateKey:
			pub = &v.PublicKey
		case *ecdsa.PrivateKey:
			pub = &v.PublicKey
		case ed25519.PrivateKey:
			pub = v.Public()
		default:
			return fmt.Errorf("private key: unsupported PKCS#8 key type %T", k)
		}
	} else {
		return fmt.Errorf("private key: unsupported PEM block (need PKCS#1, SEC1 or PKCS#8)")
	}
	type equaler interface{ Equal(crypto.PublicKey) bool }
	e, ok := pub.(equaler)
	if !ok {
		return fmt.Errorf("private key type %T cannot be compared with the certificate", pub)
	}
	if !e.Equal(leaf.PublicKey) {
		return fmt.Errorf("private key does not match certificate")
	}
	return nil
}

func normalizePEM(in string) string {
	out := in
	if len(out) == 0 || out[len(out)-1] != '\n' {
		out += "\n"
	}
	return out
}

func newCertID() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "c" + hex.EncodeToString(b[:]), nil
}
