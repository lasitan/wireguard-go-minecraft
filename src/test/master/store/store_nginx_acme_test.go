package store_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/src/core"
)

// Any card can host nginx now: a plain client card (listenPort 0) must be
// accepted, otherwise the UI would refuse to save a spec it just offered.
func TestNginxAllowedOnClientCard(t *testing.T) {
	st := openTestStore(t)
	m := st.Snapshot()
	var client string
	for _, n := range m.Nodes {
		if !n.IsMagnetParent() {
			client = n.ID
		}
	}
	if client == "" {
		t.Skip("no client card in store")
	}
	cfg := &core.NginxConfig{Enabled: true, Sites: []core.NginxSite{{
		ID:      "s1",
		Name:    "a.example.com",
		Enabled: true,
		Listens: []core.NginxListen{{Port: 80}},
		WS:      core.NginxWS{},
		GRPC:    core.NginxGRPC{},
		HTTP:    core.NginxHTTP{},
	}}}
	if err := st.PutNodeNginx(client, cfg); err != nil {
		t.Fatalf("client card rejected: %v", err)
	}
	m2 := st.Snapshot()
	if n := m2.FindNode(client); n == nil || n.Nginx == nil || !n.Nginx.Enabled {
		t.Fatal("spec not stored on the client card")
	}
}

// A site with automatic TLS must reach the card as an ACME request, and the
// rendered config must point at the card-local certificate path.
func TestNginxAutoTLSRendersAcmeRequest(t *testing.T) {
	st := openTestStore(t)
	st.SetAcmePolicy(core.NginxAcme{Enabled: true, Email: "ops@example.com"})
	m := st.Snapshot()
	id := m.Nodes[0].ID
	cfg := &core.NginxConfig{Enabled: true, Sites: []core.NginxSite{{
		ID:      "s1",
		Name:    "a.example.com www.a.example.com",
		Enabled: true,
		Listens: []core.NginxListen{{Port: 443, TLS: true}},
		TLS:     &core.NginxTLS{Auto: true},
		WS:      core.NginxWS{},
		GRPC:    core.NginxGRPC{},
		HTTP:    core.NginxHTTP{},
	}}}
	if err := st.PutNodeNginx(id, cfg); err != nil {
		t.Fatal(err)
	}
	d, err := st.DesiredForNode(id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Nginx == nil || d.Nginx.Acme == nil || !d.Nginx.Acme.Enabled {
		t.Fatalf("acme policy not pushed: %+v", d.Nginx)
	}
	if len(d.Nginx.AcmeDomains) != 1 {
		t.Fatalf("want one acme request, got %+v", d.Nginx.AcmeDomains)
	}
	req := d.Nginx.AcmeDomains[0]
	if req.Domains[0] != "a.example.com" || len(req.Domains) != 2 {
		t.Fatalf("domains %v", req.Domains)
	}
	site := d.Nginx.Files["/etc/lasitan/nginx/sites/s1.conf"]
	want := "ssl_certificate /etc/lasitan/nginx/certs/acme/a.example.com.crt;"
	if !contains(site, want) {
		t.Fatalf("site config missing %q:\n%s", want, site)
	}
	if len(d.Nginx.Certs) != 0 {
		t.Fatalf("auto sites must not ship library certs: %+v", d.Nginx.Certs)
	}
}

// The library is filled by card reports: one row per (card, primary domain),
// refreshed in place when the certificate is renewed.
func TestUpsertACMECertDedupesRenewal(t *testing.T) {
	st := openTestStore(t)
	id := st.Snapshot().Nodes[0].ID
	certPEM, keyPEM := caSigned(t, "a.example.com", time.Now().Add(90*24*time.Hour))
	rep := core.NginxCertReport{Domains: []string{"a.example.com", "www.a.example.com"}, CertPEM: certPEM, KeyPEM: keyPEM}
	if err := st.UpsertACMECert(id, rep); err != nil {
		t.Fatal(err)
	}
	certs, err := st.NginxCerts()
	if err != nil {
		t.Fatal(err)
	}
	if len(certs) != 1 || certs[0].Source != "acme" || len(certs[0].Domains) != 2 {
		t.Fatalf("library after first report: %+v", certs)
	}

	// A self-signed placeholder only covers the card that wrote it, so it must
	// stay out of the library: the panel shows it on the card, not as a cert an
	// operator can hand to another site.
	phCert, phKey := selfSigned(t, "b.example.com", time.Now().Add(90*24*time.Hour))
	if err := st.UpsertACMECert(id, core.NginxCertReport{Domains: []string{"b.example.com"}, CertPEM: phCert, KeyPEM: phKey}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.NginxCerts(); len(got) != 1 {
		t.Fatalf("self-signed placeholder entered the library: %+v", got)
	}

	// Renewal: same domain, later expiry, must update the same row.
	cert2, key2 := caSigned(t, "a.example.com", time.Now().Add(120*24*time.Hour))
	rep2 := core.NginxCertReport{Domains: rep.Domains, CertPEM: cert2, KeyPEM: key2}
	if err := st.UpsertACMECert(id, rep2); err != nil {
		t.Fatal(err)
	}
	certs, err = st.NginxCerts()
	if err != nil {
		t.Fatal(err)
	}
	if len(certs) != 1 {
		t.Fatalf("renewal created a second row: %+v", certs)
	}
	if !certs[0].NotAfter.After(time.Now().Add(100 * 24 * time.Hour)) {
		t.Fatalf("renewal did not refresh expiry: %v", certs[0].NotAfter)
	}

	// A mismatched pair must be rejected, otherwise a broken key would be
	// shipped to a card and break nginx there.
	mismatch := core.NginxCertReport{Domains: rep.Domains, CertPEM: cert2, KeyPEM: keyPEM}
	if err := st.UpsertACMECert(id, mismatch); err == nil {
		t.Fatal("expected key/cert mismatch error")
	}

	// Unreferenced entries can be deleted.
	if err := st.DeleteNginxCert(certs[0].ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got, _ := st.NginxCerts(); len(got) != 0 {
		t.Fatalf("library not empty after delete: %+v", got)
	}
}

func selfSigned(t *testing.T, domain string, notAfter time.Time) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: domain},
		DNSNames:     []string{domain},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
}

// caSigned signs the leaf with a throwaway CA, which is what the library is for:
// only a CA-issued pair is worth handing to another site.
func caSigned(t *testing.T, domain string, notAfter time.Time) (string, string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caSerial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	caTmpl := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: domain},
		DNSNames:     []string{domain},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
}

func contains(haystack, needle string) bool { return strings.Contains(haystack, needle) }
