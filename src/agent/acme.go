package agent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"

	"golang.zx2c4.com/wireguard/src/core"
)

// The certificate library is read-only for admins: certificates are obtained
// here, on the card that actually terminates TLS, and then mirrored up to
// Master so the UI can download or delete them. Validation runs from the card:
// HTTP-01 answers on its :80, DNS-01 writes a TXT into the delegation zone.
//
// Renewal is driven by reconcile: Master pushes the auto-TLS domain set, this
// side checks expiry, re-issues when the certificate is inside the renewal
// window, and reports the result back through NginxStatus.

const (
	acmeAcctDir     = "/var/lib/lasitan-acme"
	acmeHTTPTimeout = 2 * time.Minute
	// DNS-01 waits for propagation at the public resolver, so the order needs a
	// longer budget than the file-and-listen HTTP path.
	acmeDNSTimeout  = 6 * time.Minute
	acmePlaceholder = 7 * 24 * time.Hour
)

type acmeIssuer struct {
	mu     sync.Mutex
	policy core.NginxAcme
	// masterURL / masterKey are how a card reaches Master's own API. They are
	// used only when the delegation zone is served by Master's built-in DNS.
	masterURL string
	masterKey string
}

func newAcmeIssuer(p *core.NginxAcme, masterURL, masterKey string) *acmeIssuer {
	is := &acmeIssuer{masterURL: masterURL, masterKey: masterKey}
	if p != nil {
		is.policy = *p
	}
	return is
}

func (a *acmeIssuer) renewBefore() time.Duration {
	days := a.policy.RenewBeforeDays
	if days <= 0 {
		days = 30
	}
	if days > 89 {
		days = 89
	}
	return time.Duration(days) * 24 * time.Hour
}

// ensure makes every requested domain set hold a usable certificate. A failure
// for one set never blocks the others and never fails the tunnel apply: the
// error rides along in the report so the UI can show it.
func (a *acmeIssuer) ensure(reqs []core.NginxAcmeRequest, acmeOn bool) ([]core.NginxCertReport, bool) {
	out := make([]core.NginxCertReport, 0, len(reqs))
	changed := false
	for _, req := range reqs {
		if len(req.Domains) == 0 {
			continue
		}
		primary := strings.ToLower(strings.TrimSpace(req.Domains[0]))
		if primary == "" {
			continue
		}
		base := core.AcmeCertBase(primary)
		certPath, keyPath := base+".crt", base+".key"
		// A config compiled before the pruner ran can still carry a concrete name
		// its own wildcard covers, which the CA rejects as redundant. Pruning here
		// heals that without waiting for a re-render.
		domains := core.PruneWildcardCovered(req.Domains)
		report := core.NginxCertReport{Domains: domains}

		notAfter, haveCert := readCertNotAfter(certPath)
		if haveCert {
			report.NotAfter = notAfter
		}
		needIssue := !haveCert || time.Until(notAfter) < a.renewBefore()
		if needIssue && !acmeOn {
			if !haveCert {
				// Auto TLS without a useful ACME policy: keep nginx able to start
				// on a short-lived self-signed placeholder, but write it once so a
				// retry loop does not rewrite the same files on every sync.
				if _, statErr := os.Stat(certPath); statErr != nil {
					if err := writeSelfSigned(base, domains); err != nil {
						report.Error = "self-signed placeholder: " + err.Error()
					}
				}
			}
			report.Error = joinErr(report.Error, "ACME is not configured on this Master; certificate is not renewable")
			out = append(out, a.fillPEMs(report, certPath, keyPath))
			continue
		}
		if needIssue {
			budget := acmeHTTPTimeout
			if a.policy.UsesDNS() {
				budget = acmeDNSTimeout
			}
			ctx, cancel := context.WithTimeout(context.Background(), budget)
			err := a.issue(ctx, domains, certPath, keyPath)
			cancel()
			if err != nil {
				report.Error = err.Error()
				if !haveCert {
					// Keep nginx startable; the next sync tries the order again
					// because a self-signed placeholder is not a usable certificate.
					_ = writeSelfSigned(base, domains)
				}
			} else {
				haveCert = true
				changed = true
				fmt.Fprintf(os.Stderr, "lasitan-cluster: acme issued certificate for %s\n", primary)
			}
		}
		if haveCert {
			if na, ok := readCertNotAfter(certPath); ok {
				report.NotAfter = na
			}
		}
		out = append(out, a.fillPEMs(report, certPath, keyPath))
	}
	return out, changed
}

func (a *acmeIssuer) fillPEMs(r core.NginxCertReport, certPath, keyPath string) core.NginxCertReport {
	if b, err := os.ReadFile(certPath); err == nil {
		r.CertPEM = string(b)
		// The panel has to tell a CA-signed certificate from the self-signed
		// placeholder, so read both facts out of the file it is reporting. Expiry
		// is left empty for a placeholder: its seven days say nothing about the
		// site's real lifetime.
		if v, ok := parseCertView(b); ok {
			r.SelfSigned = v.SelfSigned
			if v.SelfSigned {
				r.NotAfter = time.Time{}
			} else {
				r.Issuer = v.Issuer
				r.NotAfter = v.NotAfter
			}
		}
	}
	if b, err := os.ReadFile(keyPath); err == nil {
		r.KeyPEM = string(b)
	}
	return r
}

// issue runs one ACME order for domains over HTTP-01 and writes the pair.
func (a *acmeIssuer) issue(ctx context.Context, domains []string, certPath, keyPath string) error {
	acctKey, err := a.accountKey()
	if err != nil {
		return err
	}
	client := &acme.Client{Key: acctKey, DirectoryURL: strings.TrimSpace(a.policy.DirectoryURL)}
	if client.DirectoryURL == "" {
		client.DirectoryURL = acme.LetsEncryptURL
	}
	acct := &acme.Account{}
	if email := strings.TrimSpace(a.policy.Email); email != "" {
		acct.Contact = []string{"mailto:" + email}
	}
	if _, err := client.Register(ctx, acct, acme.AcceptTOS); err != nil && !alreadyRegistered(err) {
		return fmt.Errorf("acme register: %w", err)
	}

	order, err := client.AuthorizeOrder(ctx, acme.DomainIDs(domains...))
	if err != nil {
		return fmt.Errorf("acme order: %w", err)
	}
	for _, zurl := range order.AuthzURLs {
		authz, err := client.GetAuthorization(ctx, zurl)
		if err != nil {
			return fmt.Errorf("acme authz: %w", err)
		}
		if authz.Status == acme.StatusValid {
			continue
		}
		useDNS := a.policy.UsesDNS()
		var chal *acme.Challenge
		for _, c := range authz.Challenges {
			if useDNS && c.Type == "dns-01" {
				chal = c
				break
			}
			if !useDNS && c.Type == "http-01" {
				chal = c
				break
			}
		}
		if chal == nil {
			kind := "http-01"
			if useDNS {
				kind = "dns-01"
			}
			return fmt.Errorf("acme: %s offers no %s challenge", authz.Identifier.Value, kind)
		}
		var stop func()
		if useDNS {
			stop, err = a.publishDNS(ctx, client, chal, authz.Identifier.Value)
			if err != nil {
				return err
			}
		} else {
			resp, rerr := client.HTTP01ChallengeResponse(chal.Token)
			if rerr != nil {
				return fmt.Errorf("acme challenge: %w", rerr)
			}
			stop, err = serveChallenge(chal.Token, resp)
			if err != nil {
				return fmt.Errorf("acme challenge serve: %w", err)
			}
		}
		if _, err := client.Accept(ctx, chal); err != nil {
			stop()
			return fmt.Errorf("acme accept: %w", err)
		}
		_, werr := client.WaitAuthorization(ctx, zurl)
		stop()
		if werr != nil {
			return fmt.Errorf("acme validate %s: %w", authz.Identifier.Value, werr)
		}
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: domains}, leafKey)
	if err != nil {
		return err
	}
	der, _, err := client.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil {
		return fmt.Errorf("acme finalize: %w", err)
	}
	var chain strings.Builder
	for _, d := range der {
		if err := pem.Encode(&chain, &pem.Block{Type: "CERTIFICATE", Bytes: d}); err != nil {
			return err
		}
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return writePair(certPath, keyPath, []byte(chain.String()), keyPEM)
}

// alreadyRegistered reports whether Register failed only because this card's key
// already has an account at the CA — normal on every renewal, and on the second
// attempt after a failed order. RFC 8555 answers 200 for a known key and
// x/crypto turns that into acme.ErrAccountAlreadyExists; older servers reply 409
// as a problem document. Both leave the client's account URL cached, so the
// order can go ahead. Anything else is a real failure.
func alreadyRegistered(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, acme.ErrAccountAlreadyExists) {
		return true
	}
	var ae *acme.Error
	return errors.As(err, &ae) && ae.StatusCode == http.StatusConflict
}

// accountKey keeps one ACME account per card in /var/lib/lasitan-acme.
func (a *acmeIssuer) accountKey() (*ecdsa.PrivateKey, error) {
	path := filepath.Join(acmeAcctDir, "account.key")
	if b, err := os.ReadFile(path); err == nil {
		if block, _ := pem.Decode(b); block != nil {
			if k, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
				return k, nil
			}
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(acmeAcctDir, 0700); err != nil {
		return nil, err
	}
	body := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(path, body, 0600); err != nil {
		return nil, err
	}
	return key, nil
}

// serveChallenge publishes a token twice: as a file under the nginx webroot
// (works when nginx already serves :80) and on a temporary :80 listener (works
// during the very first issuance, before our nginx is up).
func serveChallenge(token, keyAuth string) (func(), error) {
	dir := filepath.Join(core.NginxAcmeWebroot, ".well-known", "acme-challenge")
	path := filepath.Join(dir, token)
	fileErr := error(nil)
	if err := os.MkdirAll(dir, 0755); err != nil {
		fileErr = err
	} else if err := os.WriteFile(path, []byte(keyAuth), 0644); err != nil {
		fileErr = err
	}

	ln, lnErr := net.Listen("tcp", ":80")
	var srv *http.Server
	if lnErr == nil {
		srv = &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/.well-known/acme-challenge/"+token {
					w.Header().Set("Content-Type", "text/plain")
					_, _ = w.Write([]byte(keyAuth))
					return
				}
				http.NotFound(w, r)
			}),
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() { _ = srv.Serve(ln) }()
	}
	if fileErr != nil && srv == nil {
		return func() {}, fmt.Errorf("no webroot (%v) and :80 is busy (%v)", fileErr, lnErr)
	}
	return func() {
		if srv != nil {
			_ = srv.Close()
		}
		_ = os.Remove(path)
	}, nil
}

func writePair(certPath, keyPath string, certPEM, keyPEM []byte) error {
	if err := os.MkdirAll(filepath.Dir(certPath), 0700); err != nil {
		return err
	}
	if err := os.WriteFile(certPath, certPEM, 0644); err != nil {
		return err
	}
	return os.WriteFile(keyPath, keyPEM, 0600)
}

// writeSelfSigned keeps nginx startable while a real certificate is missing.
func writeSelfSigned(base string, domains []string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: domains[0]},
		DNSNames:     domains,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(acmePlaceholder),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	return writePair(base+".crt", base+".key",
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
}

// readCertNotAfter reports the expiry of a stored certificate and whether it is
// usable. A self-signed certificate is the placeholder written when an order
// failed, so it does not count as issued: otherwise a single failure would block
// every retry until the placeholder itself expired a week later.
func readCertNotAfter(path string) (time.Time, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, false
	}
	v, ok := parseCertView(b)
	if !ok || v.SelfSigned || time.Now().After(v.NotAfter) {
		if ok {
			return v.NotAfter, false
		}
		return time.Time{}, false
	}
	return v.NotAfter, true
}

// certView is what the panel needs to know about the file on disk: when it
// expires, which CA signed it, and whether it is the self-signed placeholder the
// card wrote itself.
type certView struct {
	NotAfter   time.Time
	Issuer     string
	SelfSigned bool
}

// parseCertView reads the leaf of a PEM bundle. A file that is not a parseable
// certificate reports nothing, so a half-written file never claims to be trusted.
func parseCertView(pemBytes []byte) (certView, bool) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return certView{}, false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return certView{}, false
	}
	v := certView{NotAfter: cert.NotAfter, SelfSigned: cert.Issuer.String() == cert.Subject.String()}
	if !v.SelfSigned {
		v.Issuer = certIssuerName(cert)
	}
	return v, true
}

// certIssuerName prefers the CA's organisation ("Let's Encrypt"), the name
// operators recognise, and falls back to its common name for a CA that omits it.
// A CA name that still comes out empty is reported as its raw issuer string so the
// panel never shows a trusted certificate without saying who signed it.
func certIssuerName(cert *x509.Certificate) string {
	if org := cert.Issuer.Organization; len(org) > 0 && strings.TrimSpace(org[0]) != "" {
		return strings.TrimSpace(org[0])
	}
	if cn := strings.TrimSpace(cert.Issuer.CommonName); cn != "" {
		return cn
	}
	return cert.Issuer.String()
}

// copyAcmeCerts carries already-issued certificates into a freshly built tree,
// so writing config never throws away a valid certificate (and never drops the
// key the running nginx is using).
func copyAcmeCerts(dst string) error {
	src := filepath.Join(core.NginxCertsDir, "acme")
	entries, err := os.ReadDir(src)
	if err != nil {
		return nil
	}
	target := filepath.Join(dst, "certs", "acme")
	if err := os.MkdirAll(target, 0700); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".crt") && !strings.HasSuffix(name, ".key") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			continue
		}
		mode := os.FileMode(0644)
		if strings.HasSuffix(name, ".key") {
			mode = 0600
		}
		if err := os.WriteFile(filepath.Join(target, name), b, mode); err != nil {
			return err
		}
	}
	return nil
}

func joinErr(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "; " + b
	}
}
