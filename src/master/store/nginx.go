package store

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"time"

	"golang.zx2c4.com/wireguard/src/core"
)

// PutNodeNginx replaces the nginx config of one mother card. Only mothers
// (ListenPort > 0) accept it: nginx on a plain client card has no public
// listener to serve.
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
	if !n.IsMagnetParent() {
		return fmt.Errorf("node %s is not a mother card; nginx is only managed on mothers", nodeID)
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
			if site.TLS == nil {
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
	rows, err := s.db.Query(`SELECT id, name, cert_pem, key_pem, not_after, created_at FROM nginx_certs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]core.NginxCert{}
	for rows.Next() {
		var c core.NginxCert
		var notAfter, createdAt string
		if err := rows.Scan(&c.ID, &c.Name, &c.CertPEM, &c.KeyPEM, &notAfter, &createdAt); err != nil {
			return nil, err
		}
		c.NotAfter = parseTime(notAfter)
		c.CreatedAt = parseTime(createdAt)
		out[c.ID] = c
	}
	return out, rows.Err()
}

// PutNginxCert validates a PEM pair and stores it. The key must belong to the
// certificate, otherwise nginx -t would fail later on the mother instead of
// here where an admin can read the error.
func (s *Store) PutNginxCert(name, certPEM, keyPEM string) (core.NginxCert, error) {
	certBlock, _ := pem.Decode([]byte(certPEM))
	if certBlock == nil {
		return core.NginxCert{}, fmt.Errorf("certificate is not valid PEM")
	}
	leaf, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return core.NginxCert{}, fmt.Errorf("certificate: %w", err)
	}
	keyBlock, _ := pem.Decode([]byte(keyPEM))
	if keyBlock == nil {
		return core.NginxCert{}, fmt.Errorf("private key is not valid PEM")
	}
	if err := matchKey(keyBlock.Bytes, leaf); err != nil {
		return core.NginxCert{}, err
	}
	id, err := newCertID()
	if err != nil {
		return core.NginxCert{}, err
	}
	if name == "" {
		name = leaf.Subject.CommonName
	}
	if name == "" {
		name = id
	}
	now := time.Now().UTC()
	c := core.NginxCert{
		ID:        id,
		Name:      name,
		CertPEM:   normalizePEM(certPEM),
		KeyPEM:    normalizePEM(keyPEM),
		NotAfter:  leaf.NotAfter.UTC(),
		CreatedAt: now,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`INSERT INTO nginx_certs(id, name, cert_pem, key_pem, not_after, created_at) VALUES(?,?,?,?,?,?)`,
		c.ID, c.Name, c.CertPEM, c.KeyPEM, formatTime(c.NotAfter), formatTime(c.CreatedAt)); err != nil {
		return core.NginxCert{}, err
	}
	return c.Public(), nil
}

// DeleteNginxCert removes a certificate, refusing while any mother still uses
// it so a live site cannot lose its cert by accident.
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
			if site.TLS != nil && site.TLS.CertID == id {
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
