package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Nginx is configured per mother card (ListenPort > 0). Master renders the whole
// config and ships it as files; agents only install/validate/reload. That keeps
// nginx templating testable in Go and out of the agent's critical path.
//
// Paths on the mother (owned by Lasitan, never the distro's /etc/nginx):
//
//	/etc/lasitan/nginx/nginx.conf
//	/etc/lasitan/nginx/sites/<siteID>.conf
//	/etc/lasitan/nginx/certs/<certID>.crt|.key
const (
	NginxDir      = "/etc/lasitan/nginx"
	NginxConf     = NginxDir + "/nginx.conf"
	NginxSitesDir = NginxDir + "/sites"
	NginxCertsDir = NginxDir + "/certs"
	// NginxImportedDir holds vhost files adopted from the machine's own nginx.
	// The agent writes them, Master never renders them: they are served as-is so
	// an existing deployment keeps working when Lasitan takes the box over.
	NginxImportedDir = NginxDir + "/imported"
	NginxLogDir      = "/var/log/lasitan-nginx"
	NginxPID         = "/run/lasitan-nginx.pid"
	// NginxTmpDir holds the request-body and proxy caches. Keeping them inside
	// our own tree means nginx never touches /var/lib/nginx, whose ownership on
	// a packaged install makes `nginx -t` fail with chown(...) not permitted
	// whenever the agent does not run as root.
	NginxTmpDir = NginxDir + "/tmp"
	// NginxAcmeWebroot holds the HTTP-01 challenge files the ACME client writes
	// and the managed nginx serves under /.well-known/acme-challenge/.
	NginxAcmeWebroot = NginxDir + "/acme"
)

// NginxConfig is what an admin edits for one mother card.
type NginxConfig struct {
	// Enabled installs and manages nginx on this mother. Turning it off stops
	// the managed instance and removes its generated sites.
	Enabled bool `json:"enabled"`
	// Version is a hint only (empty = distro default).
	Version string `json:"version,omitempty"`
	// Sites is the main branch of the UI: one server{} each.
	Sites []NginxSite `json:"sites,omitempty"`
	// ImportDeleted lists adopted sources (see NginxImportedSite.Source) the
	// operator removed in the panel. They are imported once and belong to the
	// project afterwards, so a deletion must survive every later sync instead of
	// the source file being copied back in.
	ImportDeleted []string `json:"importDeleted,omitempty"`
}

// NginxSite is one server{} block.
type NginxSite struct {
	ID string `json:"id"`
	// Name is server_name (space separated names allowed).
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// Listens is the port list. TLS is only allowed when at least one listen
	// carries TLS; a plain :80 site must not reference a certificate.
	Listens []NginxListen `json:"listens"`
	TLS     *NginxTLS     `json:"tls,omitempty"`
	// Site-level defaults; locations may override each block.
	WS        NginxWS         `json:"ws"`
	GRPC      NginxGRPC       `json:"grpc"`
	HTTP      NginxHTTP       `json:"http"`
	Locations []NginxLocation `json:"locations,omitempty"`
}

type NginxListen struct {
	Port  int  `json:"port"`
	TLS   bool `json:"tls,omitempty"`
	HTTP2 bool `json:"http2,omitempty"`
}

// NginxTLS selects a certificate for a site: either an entry of Master's
// certificate library (CertID) or, when Auto is set, a certificate the card
// obtains and renews itself through the built-in ACME client.
type NginxTLS struct {
	CertID string `json:"certId"`
	// Auto means "issue and renew on the card via ACME HTTP-01". The library
	// only mirrors the result, so the admin never pastes PEM by hand.
	Auto      bool   `json:"auto,omitempty"`
	Protocols string `json:"protocols,omitempty"` // default TLSv1.2 TLSv1.3
}

// NginxAcme is the global ACME policy pushed down with every desired nginx
// spec, so a card can issue certificates on its own without extra config.
type NginxAcme struct {
	Enabled         bool   `json:"enabled"`
	Email           string `json:"email,omitempty"`
	DirectoryURL    string `json:"directoryUrl,omitempty"`
	RenewBeforeDays int    `json:"renewBeforeDays,omitempty"`
	// Challenge is the validation method: "http" (default) or "dns". DNS-01
	// runs against a CNAME delegation zone, so the served domain never has to
	// expose :80 for the challenge.
	Challenge string `json:"challenge,omitempty"`
	// DNSZone is the DCV delegation zone. Every domain publishes its TXT at
	// <domain>.<DNSZone>; the customer zone only carries one CNAME.
	DNSZone string `json:"dnsZone,omitempty"`
	// DNSProvider says who serves DNSZone: "cloudflare" (default) edits it over
	// the Cloudflare API with DNSToken, "master" means Master itself answers for
	// the zone and the cards write the TXT through Master.
	DNSProvider string `json:"dnsProvider,omitempty"`
	// DNSListen is where Master's built-in DNS answers, default ":53".
	DNSListen string `json:"dnsListen,omitempty"`
	// DNSNS / DNSNSIP are the nameserver and glue address the parent zone must
	// delegate DNSZone to, e.g. ns1.kongchengli.cn at the Master public address.
	DNSNS   string `json:"dnsNs,omitempty"`
	DNSNSIP string `json:"dnsNsIp,omitempty"`
	// DNSToken is the Cloudflare API token allowed to edit DNSZone. It is a
	// secret: the UI only ever sees DNSReady, never the token itself.
	DNSToken string `json:"dnsToken,omitempty"`
	// DNSReady tells the UI a token is stored, without handing it back.
	DNSReady bool `json:"dnsReady,omitempty"`
	// Wildcard asks every order to cover the registrable apex plus its
	// wildcard (<apex> and *.<apex>) instead of the site names only, so one
	// certificate serves the whole domain. Wildcards need DNS-01.
	Wildcard bool `json:"wildcard,omitempty"`
}

// UsesDNS reports whether certificates are validated through the delegated
// zone instead of HTTP-01.
func (p NginxAcme) UsesDNS() bool {
	return strings.EqualFold(strings.TrimSpace(p.Challenge), "dns")
}

// MasterDNS reports whether the delegation zone is served by Master itself
// instead of a third-party API.
func (p NginxAcme) MasterDNS() bool {
	return p.UsesDNS() && strings.EqualFold(strings.TrimSpace(p.DNSProvider), "master")
}

// DelegationName is the record a site's _acme-challenge CNAME must point at.
// One zone holds one name per domain, so a thousand sites need one zone and one
// CNAME each, not one subdomain each.
func (p NginxAcme) DelegationName(domain string) string {
	zone := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(p.DNSZone)), ".")
	d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	d = strings.TrimPrefix(d, "*.")
	if d == "" || zone == "" {
		return ""
	}
	return d + "." + zone
}

// Masked drops the DNS token before the policy leaves for the browser.
func (p NginxAcme) Masked() NginxAcme {
	if p.DNSToken != "" {
		p.DNSReady = true
	}
	p.DNSToken = ""
	return p
}

// NginxAcmeRequest asks one card to hold a valid certificate for Domains.
// Domains[0] is the primary name and names the files on disk.
type NginxAcmeRequest struct {
	SiteID  string   `json:"siteId"`
	Domains []string `json:"domains"`
}

// AcmeCertBase is the on-disk path prefix (without .crt/.key) for an
// auto-managed certificate. Master renders config against it and the agent
// writes there, so both sides must use this function.
func AcmeCertBase(domain string) string {
	return NginxCertsDir + "/acme/" + sanitize(domain, 253)
}

// NginxWS maps to proxy_* websocket plumbing. nginx cannot compress websocket
// payloads itself (permessage-deflate is end-to-end), so Compression=on means
// "pass the client's Sec-WebSocket-Extensions through"; off strips the header.
type NginxWS struct {
	Enabled     bool   `json:"enabled"`
	Compression string `json:"compression,omitempty"` // "" | "on"
	ReadTimeout string `json:"readTimeout,omitempty"`
	SendTimeout string `json:"sendTimeout,omitempty"`
}

// NginxGRPC maps to grpc_pass and its tuning directives.
type NginxGRPC struct {
	Enabled         bool   `json:"enabled"`
	SocketKeepalive bool   `json:"socketKeepalive,omitempty"`
	ReadTimeout     string `json:"readTimeout,omitempty"`
	SendTimeout     string `json:"sendTimeout,omitempty"`
	ConnectTimeout  string `json:"connectTimeout,omitempty"`
	BufferSize      string `json:"bufferSize,omitempty"`
}

// NginxHTTP holds the plain-HTTP/proxy knobs exposed in the site form.
type NginxHTTP struct {
	ClientMaxBodySize   string `json:"clientMaxBodySize,omitempty"`
	KeepaliveTimeout    string `json:"keepaliveTimeout,omitempty"`
	SendTimeout         string `json:"sendTimeout,omitempty"`
	ProxyConnectTimeout string `json:"proxyConnectTimeout,omitempty"`
	ProxyReadTimeout    string `json:"proxyReadTimeout,omitempty"`
	ProxySendTimeout    string `json:"proxySendTimeout,omitempty"`
	Gzip                bool   `json:"gzip,omitempty"`
	GzipCompLevel       string `json:"gzipCompLevel,omitempty"`
	GzipTypes           string `json:"gzipTypes,omitempty"`
	AccessLog           bool   `json:"accessLog,omitempty"`
}

// NginxLocation is one location{} inside a site.
type NginxLocation struct {
	ID    string `json:"id"`
	Path  string `json:"path"`            // "/" or "/api/"
	Match string `json:"match,omitempty"` // "" prefix | "=" exact | "~" regex
	// Kind: proxy (default) | grpc | static.
	Kind   string `json:"kind"`
	Target string `json:"target,omitempty"` // host:port for proxy/grpc
	Root   string `json:"root,omitempty"`   // static only
	// Per-location overrides; nil inherits the site-level block.
	WS   *NginxWS   `json:"ws,omitempty"`
	GRPC *NginxGRPC `json:"grpc,omitempty"`
	HTTP *NginxHTTP `json:"http,omitempty"`
}

// NginxCert is one entry of Master's certificate library. Entries are never
// pasted by hand: they either mirror a card's ACME certificate (Source=acme)
// or a certificate imported before the library became read-only (Source=manual,
// legacy rows kept so existing configs keep working).
type NginxCert struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CertPEM   string    `json:"certPem,omitempty"`
	KeyPEM    string    `json:"keyPem,omitempty"`
	NotAfter  time.Time `json:"notAfter,omitempty"`
	CreatedAt time.Time `json:"createdAt,omitempty"`
	// Domains is the SAN set the entry covers; used to dedupe renewals.
	Domains []string `json:"domains,omitempty"`
	// Source: "acme" (auto) | "manual" (legacy import, no renewal).
	Source string `json:"source,omitempty"`
	// NodeID is the card that holds the private key for ACME entries.
	NodeID string `json:"nodeId,omitempty"`
}

// Public drops the PEM bodies for list responses.
func (c NginxCert) Public() NginxCert {
	c.CertPEM = ""
	c.KeyPEM = ""
	return c
}

// DesiredNginx is the rendered nginx spec pushed to one card.
type DesiredNginx struct {
	Enabled bool `json:"enabled"`
	// Hash lets the agent skip work when nothing changed.
	Hash  string            `json:"hash"`
	Files map[string]string `json:"files,omitempty"`
	// Certs carry the PEMs the generated config references.
	Certs []DesiredNginxCert `json:"certs,omitempty"`
	// Acme is the policy for certificates the card issues itself.
	Acme *NginxAcme `json:"acme,omitempty"`
	// AcmeDomains lists the auto-TLS sites that need a live certificate.
	AcmeDomains []NginxAcmeRequest `json:"acmeDomains,omitempty"`
	// ImportDeleted carries the adopted sources the operator deleted, so the card
	// stops copying them in.
	ImportDeleted []string `json:"importDeleted,omitempty"`
}

type DesiredNginxCert struct {
	ID      string `json:"id"`
	CertPEM string `json:"certPem"`
	KeyPEM  string `json:"keyPem"`
}

var (
	reTimeout = regexp.MustCompile(`^[0-9]{1,5}(ms|s|m|h|d)?$`)
	reSize    = regexp.MustCompile(`^[0-9]{1,5}[kmgKMG]?$`)
	reName    = regexp.MustCompile(`^[A-Za-z0-9.*_~-]{1,253}$`)
	reTarget  = regexp.MustCompile(`^[A-Za-z0-9._:\[\]/-]{1,255}$`)
	rePath    = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,254}$`)
	reRoot    = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,254}$`)
	reTypes   = regexp.MustCompile(`^[A-Za-z0-9._+/* -]{0,255}$`)
	reFileID  = regexp.MustCompile(`[^A-Za-z0-9._-]`)
)

// NginxFileName turns a site or certificate id into the file name both sides
// must agree on. Master writes the path into the config and the agent creates
// the file, so one shared function is the only way the two cannot drift; a "/"
// left in an id would put the file in a subdirectory that `include sites/*.conf`
// never matches.
func NginxFileName(v string, max int) string {
	out := reFileID.ReplaceAllString(strings.TrimSpace(v), "")
	if len(out) > max {
		out = out[:max]
	}
	out = strings.Trim(out, ".")
	if out == "" {
		return "x"
	}
	return out
}

func sanitize(v string, max int) string {
	v = strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', '\t', ';', '{', '}', '"', '\'', '\\':
			return -1
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, v)
	if len(v) > max {
		v = v[:max]
	}
	return strings.TrimSpace(v)
}

// DefaultAcmeRenewDays is the renewal window used when the panel leaves it at
// zero, so a saved policy always means the same thing to the cards.
const DefaultAcmeRenewDays = 30

// NormalizeNginxAcme trims the panel's ACME policy, applies the default renewal
// window and rejects values a card could not use. The returned policy is what
// gets stored and pushed, so callers can save the result verbatim.
func NormalizeNginxAcme(p NginxAcme) (NginxAcme, error) {
	out := NginxAcme{
		Enabled:         p.Enabled,
		Email:           strings.TrimSpace(p.Email),
		DirectoryURL:    strings.TrimSpace(p.DirectoryURL),
		RenewBeforeDays: p.RenewBeforeDays,
		DNSZone:         strings.TrimPrefix(strings.TrimSpace(p.DNSZone), "."),
		DNSToken:        strings.TrimSpace(p.DNSToken),
		DNSListen:       strings.TrimSpace(p.DNSListen),
		DNSNS:           strings.TrimPrefix(strings.TrimSpace(p.DNSNS), "."),
		DNSNSIP:         strings.TrimSpace(p.DNSNSIP),
		Wildcard:        p.Wildcard,
	}
	out.DNSZone = strings.TrimSuffix(strings.ToLower(out.DNSZone), ".")
	out.DNSNS = strings.TrimSuffix(strings.ToLower(out.DNSNS), ".")
	out.DNSProvider = strings.ToLower(strings.TrimSpace(p.DNSProvider))
	switch strings.ToLower(strings.TrimSpace(p.Challenge)) {
	case "", "http":
		out.Challenge = "http"
	case "dns":
		out.Challenge = "dns"
	default:
		return out, fmt.Errorf("challenge %q is neither http nor dns", p.Challenge)
	}
	// DNSReady is view-only: it is set by Masked, never stored.
	out.DNSReady = false
	// A wildcard name can only be authorized through DNS-01, so the switch is
	// refused on the HTTP policy instead of silently issuing nothing.
	if out.Wildcard && out.Challenge != "dns" {
		return out, fmt.Errorf("a wildcard certificate needs the dns challenge")
	}
	if out.Email != "" {
		at := strings.IndexByte(out.Email, '@')
		if at <= 0 || at == len(out.Email)-1 || strings.ContainsAny(out.Email, " \t\r\n") || !strings.Contains(out.Email[at:], ".") {
			return out, fmt.Errorf("email %q is not a usable address", out.Email)
		}
	}
	if out.DirectoryURL != "" {
		if len(out.DirectoryURL) > 200 {
			return out, fmt.Errorf("directory url is longer than 200 characters")
		}
		u, err := url.Parse(out.DirectoryURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return out, fmt.Errorf("directory url must be an http or https address")
		}
	}
	if out.Challenge == "dns" {
		if out.DNSZone != "" {
			if err := ValidateDNSZone(out.DNSZone); err != nil {
				return out, err
			}
		} else if out.Enabled {
			return out, fmt.Errorf("dns challenge needs a delegation zone")
		}
		switch out.DNSProvider {
		case "":
			out.DNSProvider = "cloudflare"
		case "cloudflare":
		case "master":
			// Master serves the zone itself, so there is no third-party token;
			// what the parent zone needs instead is a delegation to this host.
			if err := normalizeMasterDNS(&out); err != nil {
				return out, err
			}
		default:
			return out, fmt.Errorf("dns provider %q is neither cloudflare nor master", p.DNSProvider)
		}
		if out.DNSProvider == "master" {
			// A token belongs to the Cloudflare path; never keep one around for a
			// zone nobody edits over the API.
			out.DNSToken = ""
		} else if out.DNSToken != "" {
			if len(out.DNSToken) > 200 || strings.ContainsAny(out.DNSToken, " \t\r\n") {
				return out, fmt.Errorf("dns token is not usable")
			}
		} else if out.Enabled {
			return out, fmt.Errorf("dns challenge needs an api token")
		}
	}
	if out.RenewBeforeDays == 0 {
		out.RenewBeforeDays = DefaultAcmeRenewDays
	}
	if out.RenewBeforeDays < 1 || out.RenewBeforeDays > 90 {
		return out, fmt.Errorf("renew before days must be between 1 and 90")
	}
	return out, nil
}

// normalizeMasterDNS fills the defaults for Master's built-in authoritative DNS
// and rejects values the server could not use. Only the two delegation records
// matter to the operator: where this host answers, and the name/address the
// parent zone delegates the delegation zone to.
func normalizeMasterDNS(p *NginxAcme) error {
	if p.DNSListen == "" {
		p.DNSListen = ":53"
	}
	_, port, err := net.SplitHostPort(p.DNSListen)
	if err != nil {
		return fmt.Errorf("dns listen address must look like :53")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("dns listen port is not a usable port")
	}
	if p.DNSNS != "" {
		if err := ValidateDNSZone(p.DNSNS); err != nil {
			return fmt.Errorf("nameserver name is not usable: %w", err)
		}
	} else if p.Enabled {
		return fmt.Errorf("built-in dns needs a nameserver name")
	}
	if p.DNSNSIP != "" {
		if net.ParseIP(p.DNSNSIP) == nil {
			return fmt.Errorf("nameserver address is not an ip")
		}
	} else if p.Enabled {
		return fmt.Errorf("built-in dns needs a nameserver address")
	}
	return nil
}

// ValidateDNSZone accepts a plain delegation zone: lowercase labels of letters,
// digits and hyphens, at least two of them. Wildcards and underscores are
// refused because the TXT record is built as <domain>.<zone>.
func ValidateDNSZone(zone string) error {
	if zone == "" || len(zone) > 253 {
		return fmt.Errorf("delegation zone %q is empty or too long", zone)
	}
	labels := strings.Split(zone, ".")
	if len(labels) < 2 {
		return fmt.Errorf("delegation zone %q needs at least two labels", zone)
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 {
			return fmt.Errorf("delegation zone %q has an empty or too long label", zone)
		}
		if l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("delegation zone %q has a label starting or ending with a hyphen", zone)
		}
		for _, r := range l {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return fmt.Errorf("delegation zone %q has an illegal character", zone)
			}
		}
	}
	return nil
}

// ValidateNginxConfig rejects values that could break (or inject into) the
// generated config. Called on every admin write.
func ValidateNginxConfig(cfg *NginxConfig) error {
	if cfg == nil {
		return nil
	}
	seenCert := false
	seenID := map[string]string{}
	for i := range cfg.Sites {
		s := &cfg.Sites[i]
		if strings.TrimSpace(s.ID) == "" {
			return fmt.Errorf("site %d: id required", i)
		}
		// The file name is the sanitized id: two ids that sanitize the same way
		// would silently overwrite each other instead of both being served.
		fileID := NginxFileName(s.ID, 64)
		if other, dup := seenID[fileID]; dup {
			return fmt.Errorf("site %s: same file name as site %s", s.ID, other)
		}
		seenID[fileID] = s.ID
		if err := ValidateServerName(s.Name); err != nil {
			return fmt.Errorf("site %s: %w", s.ID, err)
		}
		if len(s.Listens) == 0 {
			return fmt.Errorf("site %s: at least one listen port required", s.ID)
		}
		sawTLS := false
		ports := map[int]bool{}
		for _, l := range s.Listens {
			if l.Port < 1 || l.Port > 65535 {
				return fmt.Errorf("site %s: bad port %d", s.ID, l.Port)
			}
			// nginx refuses a second listen on the same port inside one server.
			if ports[l.Port] {
				return fmt.Errorf("site %s: port %d listed twice", s.ID, l.Port)
			}
			ports[l.Port] = true
			if l.TLS {
				sawTLS = true
			}
		}
		if s.TLS != nil {
			if !sawTLS {
				return fmt.Errorf("site %s: certificate requires a TLS listen port (plain :80 cannot use TLS)", s.ID)
			}
			if s.TLS.Auto {
				// Wildcard names are allowed here; whether the current policy can
				// validate them is decided at render time, where the policy is known.
				if _, err := autoNames(s.Name, true); err != nil {
					return fmt.Errorf("site %s: %w", s.ID, err)
				}
			} else if strings.TrimSpace(s.TLS.CertID) == "" {
				return fmt.Errorf("site %s: certId required", s.ID)
			}
			if err := validateProtocols(s.TLS.Protocols); err != nil {
				return fmt.Errorf("site %s: %w", s.ID, err)
			}
			seenCert = true
		}
		if err := validateWS(s.WS); err != nil {
			return fmt.Errorf("site %s: %w", s.ID, err)
		}
		if err := validateGRPC(s.GRPC); err != nil {
			return fmt.Errorf("site %s: %w", s.ID, err)
		}
		if err := validateHTTP(s.HTTP); err != nil {
			return fmt.Errorf("site %s: %w", s.ID, err)
		}
		locs := map[string]bool{}
		for j := range s.Locations {
			loc := &s.Locations[j]
			if !rePath.MatchString(sanitize(loc.Path, 255)) {
				return fmt.Errorf("site %s location %s: invalid path %q", s.ID, loc.ID, loc.Path)
			}
			// Two locations with the same match+path make nginx refuse the file.
			key := strings.ToLower(strings.TrimSpace(loc.Match)) + " " + sanitize(loc.Path, 255)
			if locs[key] {
				return fmt.Errorf("site %s location %s: duplicate location %q", s.ID, loc.ID, loc.Path)
			}
			locs[key] = true
			switch strings.ToLower(loc.Kind) {
			case "", "proxy", "grpc":
				if !reTarget.MatchString(sanitize(loc.Target, 255)) {
					return fmt.Errorf("site %s location %s: invalid target %q", s.ID, loc.ID, loc.Target)
				}
			case "static":
				if !reRoot.MatchString(sanitize(loc.Root, 255)) {
					return fmt.Errorf("site %s location %s: invalid root %q", s.ID, loc.ID, loc.Root)
				}
			default:
				return fmt.Errorf("site %s location %s: unknown kind %q", s.ID, loc.ID, loc.Kind)
			}
			if loc.WS != nil {
				if err := validateWS(*loc.WS); err != nil {
					return fmt.Errorf("site %s location %s: %w", s.ID, loc.ID, err)
				}
			}
			if loc.GRPC != nil {
				if err := validateGRPC(*loc.GRPC); err != nil {
					return fmt.Errorf("site %s location %s: %w", s.ID, loc.ID, err)
				}
			}
			if loc.HTTP != nil {
				if err := validateHTTP(*loc.HTTP); err != nil {
					return fmt.Errorf("site %s location %s: %w", s.ID, loc.ID, err)
				}
			}
		}
	}
	_ = seenCert
	return nil
}

func validateWS(w NginxWS) error {
	if !w.Enabled {
		return nil
	}
	switch strings.ToLower(sanitize(w.Compression, 8)) {
	case "", "on", "off":
	default:
		return fmt.Errorf("ws compression must be on/off")
	}
	for _, t := range []string{w.ReadTimeout, w.SendTimeout} {
		if t == "" {
			continue
		}
		if err := checkTimeout(t); err != nil {
			return fmt.Errorf("bad ws timeout %q", t)
		}
	}
	return nil
}

// validateProtocols keeps ssl_protocols to the values nginx actually accepts.
// An unknown token makes nginx refuse the whole config with
// `invalid value "..." in /etc/lasitan/nginx/sites/...`, which used to take every
// site down with it.
func validateProtocols(v string) error {
	v = strings.TrimSpace(sanitize(v, 40))
	if v == "" {
		return nil
	}
	for _, tok := range strings.Fields(v) {
		switch tok {
		case "SSLv2", "SSLv3", "TLSv1", "TLSv1.1", "TLSv1.2", "TLSv1.3":
		default:
			return fmt.Errorf("unknown ssl protocol %q", tok)
		}
	}
	return nil
}

func validateGRPC(g NginxGRPC) error {
	if !g.Enabled {
		return nil
	}
	for _, t := range []string{g.ReadTimeout, g.SendTimeout, g.ConnectTimeout} {
		if t == "" {
			continue
		}
		if err := checkTimeout(t); err != nil {
			return fmt.Errorf("bad grpc timeout %q", t)
		}
	}
	if g.BufferSize != "" && !reSize.MatchString(sanitize(g.BufferSize, 12)) {
		return fmt.Errorf("bad grpc buffer size %q", g.BufferSize)
	}
	return nil
}

// checkTimeout accepts what nginx accepts: a number with an optional unit, and
// small enough that nginx's millisecond conversion cannot overflow. A value like
// `99999h` passes a shape check but nginx then refuses it with "invalid value".
func checkTimeout(v string) error {
	v = sanitize(v, 12)
	if !reTimeout.MatchString(v) {
		return fmt.Errorf("shape")
	}
	num, unit := v, "s"
	for _, u := range []string{"ms", "s", "m", "h", "d"} {
		if strings.HasSuffix(v, u) {
			num = strings.TrimSuffix(v, u)
			unit = u
			break
		}
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 0 {
		return fmt.Errorf("number")
	}
	per := map[string]int64{"ms": 1, "s": 1000, "m": 60000, "h": 3600000, "d": 86400000}[unit]
	if n >= 0 && int64(n)*per > 2147483647 {
		return fmt.Errorf("overflow")
	}
	return nil
}

func validateHTTP(h NginxHTTP) error {
	if v := h.ClientMaxBodySize; v != "" {
		if !reSize.MatchString(sanitize(v, 12)) {
			return fmt.Errorf("bad http size %q", v)
		}
	}
	// gzip_comp_level is 1..9; nginx refuses 0 or 12 as an invalid value and
	// takes the whole config with it.
	if v := strings.TrimSpace(h.GzipCompLevel); v != "" {
		n, err := strconv.Atoi(sanitize(v, 2))
		if err != nil || n < 1 || n > 9 {
			return fmt.Errorf("bad gzip level %q", h.GzipCompLevel)
		}
	}
	for _, t := range []string{h.KeepaliveTimeout, h.SendTimeout, h.ProxyConnectTimeout, h.ProxyReadTimeout, h.ProxySendTimeout} {
		if t == "" {
			continue
		}
		if err := checkTimeout(t); err != nil {
			return fmt.Errorf("bad http timeout %q", t)
		}
	}
	if h.GzipTypes != "" && !reTypes.MatchString(sanitize(h.GzipTypes, 255)) {
		return fmt.Errorf("bad gzip types %q", h.GzipTypes)
	}
	return nil
}

// ValidateServerName accepts one or more space-separated names, matching what
// the site form promises ("a.com www.a.com") while still rejecting anything
// that could close the directive or start a new block.
func ValidateServerName(name string) error {
	fields := strings.Fields(sanitize(name, 253))
	if len(fields) == 0 {
		return fmt.Errorf("server_name required")
	}
	if len(fields) > 20 {
		return fmt.Errorf("server_name holds at most 20 names")
	}
	for _, f := range fields {
		if !reName.MatchString(f) {
			return fmt.Errorf("invalid server_name %q", f)
		}
	}
	return nil
}

// multiLabelSuffixes are public suffixes that occupy two labels, so the
// registrable apex of a.example.com.cn is example.com.cn, not com.cn.
var multiLabelSuffixes = map[string]bool{
	"com.cn": true, "net.cn": true, "org.cn": true, "gov.cn": true, "edu.cn": true,
	"co.uk": true, "org.uk": true, "ac.uk": true, "gov.uk": true,
	"com.hk": true, "org.hk": true, "com.tw": true, "com.sg": true,
	"co.jp": true, "co.kr": true, "co.nz": true, "com.au": true, "net.au": true,
	"com.br": true, "com.mx": true, "com.tr": true, "com.sa": true,
}

// CertApex is the registrable root domain of a host:
// a.example.com and *.example.com both give example.com.
func CertApex(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimPrefix(h, "*.")
	h = strings.TrimSuffix(h, ".")
	// A port on server_name never belongs to the name the order covers.
	if i := strings.LastIndex(h, ":"); i > 0 {
		h = h[:i]
	}
	labels := strings.Split(h, ".")
	if len(labels) <= 2 {
		return h
	}
	last2 := labels[len(labels)-2] + "." + labels[len(labels)-1]
	if multiLabelSuffixes[last2] && len(labels) >= 3 {
		return labels[len(labels)-3] + "." + last2
	}
	return last2
}

// autoNames expands a server_name value into the DNS names an order should
// cover. Wildcard names are only accepted when the policy validates through
// DNS-01, and they are reduced to the apex they stand for.
func autoNames(serverName string, wildcard bool) ([]string, error) {
	fields := strings.Fields(serverName)
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		n := strings.ToLower(strings.TrimSuffix(sanitize(f, 253), "."))
		n = strings.TrimSuffix(n, ":")

		if n == "" || n == "_" || n == "localhost" {
			continue
		}
		if strings.Contains(n, "*") {
			if !wildcard {
				return nil, fmt.Errorf("wildcard %q cannot use automatic ACME (HTTP-01 needs a concrete host)", f)
			}
			if strings.Count(n, "*") != 1 || !strings.HasPrefix(n, "*.") {
				return nil, fmt.Errorf("invalid wildcard %q for automatic ACME", f)
			}
			n = strings.TrimPrefix(n, "*.")
		}
		if !reName.MatchString(n) || !strings.Contains(n, ".") {
			return nil, fmt.Errorf("invalid domain %q for automatic ACME", f)
		}
		// An address is not a name any CA will issue for, and it must never be
		// grouped as if the last two labels were a domain.
		if net.ParseIP(n) != nil {
			return nil, fmt.Errorf("%q is an address, not a domain, so it cannot use automatic ACME", f)
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("automatic ACME needs a real domain in server_name")
	}
	if len(out) > 20 {
		out = out[:20]
	}
	// Same apex twice (a.com a.com) would put a duplicate SAN in the order.
	out = mergeDomains(nil, out)
	return out, nil
}

// AutoDomains expands a server_name value into the DNS names an ACME order
// should cover. The first name is the primary and names the files on disk;
// wildcards are rejected because HTTP-01 cannot validate them.
func AutoDomains(serverName string) ([]string, error) {
	return autoNames(serverName, false)
}

// AutoCertGroup decides which certificate an auto-TLS site belongs to.
//
// Without wildcard the certificate is the site's own name set. With wildcard
// every site under one apex shares a single certificate covering the root
// domain and *.<apex>, so the panel can apply one certificate per domain and
// deploy it to every site of that domain. The apex is Domains[0] because the
// file names on disk are derived from it.
func AutoCertGroup(serverName string, wildcard bool) (string, []string, error) {
	names, err := autoNames(serverName, wildcard)
	if err != nil {
		return "", nil, err
	}
	if !wildcard {
		return names[0], names, nil
	}
	apex := CertApex(names[0])
	domains := []string{apex, "*." + apex}
	for _, n := range names {
		domains = mergeDomains(domains, []string{n})
	}
	return apex, PruneWildcardCovered(domains), nil
}

// PruneWildcardCovered drops the names a wildcard in the same set already
// covers. A CA refuses such an order outright: asking for both *.example.com and
// www.example.com is "redundant with a wildcard domain in the same request",
// and the concrete name proves nothing the wildcard does not already prove.
// The apex itself is never covered by its own wildcard, so it stays.
func PruneWildcardCovered(names []string) []string {
	wild := map[string]bool{}
	for _, n := range names {
		if strings.HasPrefix(n, "*.") {
			wild[strings.TrimPrefix(n, "*.")] = true
		}
	}
	if len(wild) == 0 {
		return names
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		if strings.HasPrefix(n, "*.") {
			out = append(out, n)
			continue
		}
		covered := false
		for base := range wild {
			if n != base && strings.HasSuffix(n, "."+base) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, n)
		}
	}
	return out
}

// RenderNginx turns one card's admin config into the files the agent writes.
// certs maps library ids to their PEM pair; acme carries the built-in ACME
// policy and the domains the admin deleted from the library (skipped).
// Rendering is deterministic: same input, same Hash.
func RenderNginx(cfg *NginxConfig, certs map[string]NginxCert, acme *NginxAcme, nodeLabel string) (*DesiredNginx, error) {
	if cfg == nil {
		return nil, nil
	}
	if err := ValidateNginxConfig(cfg); err != nil {
		return nil, err
	}
	out := &DesiredNginx{Enabled: cfg.Enabled, Files: map[string]string{}}
	out.ImportDeleted = cleanImportKeys(cfg.ImportDeleted)
	if !cfg.Enabled {
		// Keep the hash stable so re-pushing a disabled config is a no-op.
		out.Hash = hashFiles(nil, nil)
		return out, nil
	}

	files := map[string]string{}
	acmeOn := acme != nil && acme.Enabled
	// HTTP-01 needs the catch-all and the webroot locations; DNS-01 through a
	// delegation zone needs neither, so the card stops opening :80 for nothing.
	http01 := acmeOn && !acme.UsesDNS()
	files[NginxConf] = renderNginxMain(nodeLabel, http01)

	used := map[string]bool{}
	auto := map[string][]string{}
	var autoOrder []string
	wildcard := acme != nil && acme.Wildcard
	for _, s := range cfg.Sites {
		if !s.Enabled {
			continue
		}
		certBase := ""
		if s.TLS != nil {
			if s.TLS.Auto {
				if acme == nil || !acme.Enabled {
					return nil, fmt.Errorf("site %s: automatic certificate needs ACME configured on this Master", s.ID)
				}
				base, domains, err := AutoCertGroup(s.Name, wildcard)
				if err != nil {
					return nil, fmt.Errorf("site %s: %w", s.ID, err)
				}
				certBase = base
				if _, ok := auto[base]; !ok {
					autoOrder = append(autoOrder, base)
				}
				auto[base] = mergeDomains(auto[base], domains)
			} else {
				used[s.TLS.CertID] = true
			}
		}
		files[NginxSitesDir+"/"+NginxFileName(s.ID, 64)+".conf"] = renderNginxSite(s, http01, certBase)
	}
	for id := range used {
		c, ok := certs[id]
		if !ok {
			return nil, fmt.Errorf("certificate %s not found in library", id)
		}
		out.Certs = append(out.Certs, DesiredNginxCert{ID: id, CertPEM: c.CertPEM, KeyPEM: c.KeyPEM})
	}
	sort.Slice(out.Certs, func(i, j int) bool { return out.Certs[i].ID < out.Certs[j].ID })
	sort.Strings(autoOrder)
	for _, base := range autoOrder {
		// Sites of the same apex are merged, so the wildcard of one site can cover
		// the concrete name of another; the order must not carry both.
		out.AcmeDomains = append(out.AcmeDomains, NginxAcmeRequest{SiteID: base, Domains: PruneWildcardCovered(auto[base])})
	}
	out.Acme = acme
	out.Files = files
	out.Hash = hashFiles(files, out.Certs)
	// A deleted adopted site changes nothing in Files, yet the card must rewrite
	// its imported tree, so the deletion is part of the hash the agent compares.
	if len(out.ImportDeleted) > 0 {
		out.Hash += "-i" + hashStrings(out.ImportDeleted)
	}
	if len(out.AcmeDomains) > 0 {
		seed := make([]string, 0, len(out.AcmeDomains))
		for _, r := range out.AcmeDomains {
			seed = append(seed, r.SiteID+"="+strings.Join(r.Domains, ","))
		}
		out.Hash += "-" + hashStrings(seed)
	}
	return out, nil
}

// cleanImportKeys trims, dedupes and sorts the adopted sources an operator
// deleted, so the rendered hash does not depend on the order the UI sent.
func cleanImportKeys(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, k := range in {
		k = strings.TrimSpace(k)
		if k == "" || len(k) > 512 || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func mergeDomains(dst, add []string) []string {
	if len(dst) == 0 {
		return append([]string(nil), add...)
	}
	seen := map[string]bool{}
	for _, d := range dst {
		seen[d] = true
	}
	// Domains[0] is the primary name that files on disk are named after, so it
	// must stay in front.
	for _, d := range add {
		if !seen[d] {
			seen[d] = true
			dst = append(dst, d)
		}
	}
	return dst
}

func hashStrings(vals []string) string {
	h := sha256.New()
	for _, v := range vals {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:8]
}

func hashFiles(files map[string]string, certs []DesiredNginxCert) string {
	h := sha256.New()
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(files[k]))
		h.Write([]byte{0})
	}
	for _, c := range certs {
		h.Write([]byte(c.ID))
		h.Write([]byte(c.CertPEM))
		h.Write([]byte(c.KeyPEM))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func renderNginxMain(nodeLabel string, http01 bool) string {
	var b strings.Builder
	b.WriteString("# managed by lasitan-cluster — do not edit by hand\n")
	if nodeLabel != "" {
		b.WriteString("# mother: " + sanitize(nodeLabel, 64) + "\n")
	}
	b.WriteString(`worker_processes auto;
error_log ` + NginxLogDir + `/error.log warn;
pid ` + NginxPID + `;

events {
    worker_connections 4096;
}

http {
    default_type application/octet-stream;
    types {
        text/html                 html htm;
        text/css                  css;
        text/plain                txt;
        application/javascript    js mjs;
        application/json          json;
        application/wasm          wasm;
        image/png                 png;
        image/jpeg                jpg jpeg;
        image/svg+xml             svg;
        image/webp                webp;
        font/woff2                woff2;
        application/octet-stream  bin;
    }
    sendfile on;
    tcp_nopush on;
    server_tokens off;
    keepalive_timeout 65;
    client_max_body_size 32m;
    gzip on;
    gzip_comp_level 5;
    gzip_min_length 1024;
    gzip_types text/plain text/css application/json application/javascript application/wasm image/svg+xml;
    access_log ` + NginxLogDir + `/access.log;
    # Temp paths live in our own tree: the distro build points them at
    # /var/lib/nginx, which nginx cannot chown to its worker user when the agent
    # is not root, and the config test then dies with
    # chown(...) failed (Operation not permitted).
    client_body_temp_path ` + NginxTmpDir + `/client_body;
    proxy_temp_path ` + NginxTmpDir + `/proxy;
    fastcgi_temp_path ` + NginxTmpDir + `/fastcgi;
    uwsgi_temp_path ` + NginxTmpDir + `/uwsgi;
    scgi_temp_path ` + NginxTmpDir + `/scgi;

    include ` + NginxSitesDir + `/*.conf;
    # vhosts adopted from this machine's own nginx; served unchanged
    include ` + NginxImportedDir + `/*.conf;
`)
	if http01 {
		// Catch-all on :80 so HTTP-01 works before (and independent of) any
		// site: the ACME client drops tokens under NginxAcmeWebroot.
		// It must stay inside `http`: a bare `server` at the top level is
		// refused by nginx (`"server" directive is not allowed here`), which
		// took the whole card down whenever ACME was on.
		b.WriteString(`
    # ACME HTTP-01 catch-all (built-in certificate renewal)
    server {
        listen 80 default_server;
        server_name _;
        location ^~ /.well-known/acme-challenge/ {
            root ` + NginxAcmeWebroot + `;
            default_type text/plain;
        }
        location / { return 404; }
    }
`)
	}
	b.WriteString("}\n")
	return b.String()
}

func renderNginxSite(s NginxSite, http01 bool, acmeBase string) string {
	var b strings.Builder
	b.WriteString("# site: " + sanitize(s.Name, 253) + " (" + sanitize(s.ID, 64) + ")\n")
	b.WriteString("server {\n")
	if http01 {
		// Same webroot as the catch-all: a request for this host may land in
		// this block instead of the default server.
		b.WriteString("    location ^~ /.well-known/acme-challenge/ { root " + NginxAcmeWebroot + "; default_type text/plain; }\n")
	}
	tls := s.TLS != nil
	http2 := false
	for _, l := range s.Listens {
		flags := ""
		if l.TLS {
			flags = " ssl"
		}
		if l.TLS && l.HTTP2 {
			flags += " http2"
			http2 = true
		}
		b.WriteString(fmt.Sprintf("    listen %d%s;\n", l.Port, flags))
	}
	if s.Name != "" {
		b.WriteString("    server_name " + sanitize(s.Name, 253) + ";\n")
	}
	if tls {
		base := ""
		if s.TLS.Auto {
			// Certificate lives on the card, issued and renewed by its own
			// ACME client; Master never sees or writes the private key. The
			// group key is the shared certificate of the site's domain.
			if acmeBase != "" {
				base = AcmeCertBase(acmeBase)
			}
		} else {
			base = NginxCertsDir + "/" + NginxFileName(s.TLS.CertID, 64)
		}
		if base == "" {
			base = NginxCertsDir + "/" + NginxFileName(s.TLS.CertID, 64)
		}
		b.WriteString("    ssl_certificate " + base + ".crt;\n")
		b.WriteString("    ssl_certificate_key " + base + ".key;\n")
		protos := strings.TrimSpace(sanitize(s.TLS.Protocols, 40))
		if protos == "" {
			protos = "TLSv1.2 TLSv1.3"
		}
		b.WriteString("    ssl_protocols " + protos + ";\n")
		b.WriteString("    ssl_session_cache shared:SSL:10m;\n")
		b.WriteString("    ssl_session_timeout 1h;\n")
	}
	_ = http2
	writeHTTPBlock(&b, s.HTTP, "    ", false)

	locs := s.Locations
	if len(locs) == 0 {
		locs = []NginxLocation{{Path: "/", Kind: "proxy", Target: "127.0.0.1:8080"}}
	}
	for _, loc := range locs {
		writeLocation(&b, loc, s)
	}
	b.WriteString("}\n")
	return b.String()
}

func writeLocation(b *strings.Builder, loc NginxLocation, site NginxSite) {
	mod := ""
	switch strings.ToLower(loc.Match) {
	case "=":
		mod = "= "
	case "~":
		mod = "~ "
	}
	b.WriteString("    location " + mod + sanitize(loc.Path, 255) + " {\n")
	http := site.HTTP
	if loc.HTTP != nil {
		http = *loc.HTTP
	}

	ws := site.WS
	if loc.WS != nil {
		ws = *loc.WS
	}
	grpc := site.GRPC
	if loc.GRPC != nil {
		grpc = *loc.GRPC
	}
	kind := strings.ToLower(loc.Kind)
	// WS read/send timeouts are the very same nginx directives as the HTTP
	// ones (`proxy_read_timeout` / `proxy_send_timeout`). Emitting both in one
	// block makes nginx refuse the whole file with
	// `"proxy_read_timeout" directive is duplicate`, so the WS value wins and
	// each directive is written once.
	if (kind == "" || kind == "proxy") && ws.Enabled {
		if strings.TrimSpace(ws.ReadTimeout) != "" {
			http.ProxyReadTimeout = ws.ReadTimeout
		}
		if strings.TrimSpace(ws.SendTimeout) != "" {
			http.ProxySendTimeout = ws.SendTimeout
		}
	}
	writeHTTPBlock(b, http, "        ", true)

	switch kind {
	case "static":
		b.WriteString("        root " + sanitize(loc.Root, 255) + ";\n")
		b.WriteString("        try_files $uri $uri/ =404;\n")
	case "grpc":
		b.WriteString("        grpc_pass grpc://" + sanitize(loc.Target, 255) + ";\n")
		if grpc.Enabled {
			if grpc.SocketKeepalive {
				b.WriteString("        grpc_socket_keepalive on;\n")
			}
			writeTimeout(b, "        ", "grpc_connect_timeout", grpc.ConnectTimeout)
			writeTimeout(b, "        ", "grpc_read_timeout", grpc.ReadTimeout)
			writeTimeout(b, "        ", "grpc_send_timeout", grpc.SendTimeout)
			if grpc.BufferSize != "" {
				b.WriteString("        grpc_buffer_size " + sanitize(grpc.BufferSize, 12) + ";\n")
			}
		}
	default:
		b.WriteString("        proxy_pass http://" + sanitize(loc.Target, 255) + ";\n")
		b.WriteString("        proxy_http_version 1.1;\n")
		b.WriteString("        proxy_set_header Host $host;\n")
		b.WriteString("        proxy_set_header X-Real-IP $remote_addr;\n")
		b.WriteString("        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\n")
		b.WriteString("        proxy_set_header X-Forwarded-Proto $scheme;\n")
		if ws.Enabled {
			b.WriteString("        proxy_set_header Upgrade $http_upgrade;\n")
			b.WriteString("        proxy_set_header Connection \"upgrade\";\n")
			// nginx cannot compress ws payloads; "on" forwards the client's
			// extension offer so a compressing backend can negotiate.
			if strings.EqualFold(sanitize(ws.Compression, 8), "on") {
				b.WriteString("        proxy_set_header Sec-WebSocket-Extensions $http_sec_websocket_extensions;\n")
			}
		}
	}
	b.WriteString("    }\n")
}

// writeHTTPBlock emits the HTTP knobs. Inside a location the proxy_* timeouts
// mean the same thing, so the same block is reused.
func writeHTTPBlock(b *strings.Builder, h NginxHTTP, indent string, inLocation bool) {
	if h.ClientMaxBodySize != "" {
		b.WriteString(indent + "client_max_body_size " + sanitize(h.ClientMaxBodySize, 12) + ";\n")
	}
	if !inLocation && h.KeepaliveTimeout != "" {
		b.WriteString(indent + "keepalive_timeout " + sanitize(h.KeepaliveTimeout, 12) + ";\n")
	}
	writeTimeout(b, indent, "send_timeout", h.SendTimeout)
	writeTimeout(b, indent, "proxy_connect_timeout", h.ProxyConnectTimeout)
	writeTimeout(b, indent, "proxy_read_timeout", h.ProxyReadTimeout)
	writeTimeout(b, indent, "proxy_send_timeout", h.ProxySendTimeout)
	if h.Gzip {
		b.WriteString(indent + "gzip on;\n")
		if h.GzipCompLevel != "" {
			b.WriteString(indent + "gzip_comp_level " + sanitize(h.GzipCompLevel, 12) + ";\n")
		}
		if h.GzipTypes != "" {
			b.WriteString(indent + "gzip_types " + sanitize(h.GzipTypes, 255) + ";\n")
		}
	}
	if !inLocation && !h.AccessLog {
		b.WriteString(indent + "access_log off;\n")
	}
}

func writeTimeout(b *strings.Builder, indent, directive, v string) {
	if strings.TrimSpace(v) == "" {
		return
	}
	b.WriteString(indent + directive + " " + sanitize(v, 12) + ";\n")
}

func nginxPortOrDefault(p int) int {
	if p <= 0 {
		return 80
	}
	return p
}

// NginxPorts returns the ports a site listens on (used by the UI to warn about
// certificate-less TLS and port clashes).
func (s NginxSite) NginxPorts() []int {
	out := make([]int, 0, len(s.Listens))
	for _, l := range s.Listens {
		out = append(out, nginxPortOrDefault(l.Port))
	}
	sort.Ints(out)
	return out
}

// UsesTLS reports whether any listen carries TLS (and thus may use a cert).
func (s NginxSite) UsesTLS() bool {
	for _, l := range s.Listens {
		if l.TLS {
			return true
		}
	}
	return false
}

// PortKey is a small helper for the UI/API validation messages.
func PortKey(p int) string { return strconv.Itoa(p) }
