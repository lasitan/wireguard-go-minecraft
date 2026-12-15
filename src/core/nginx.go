package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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
	NginxLogDir   = "/var/log/lasitan-nginx"
	NginxPID      = "/run/lasitan-nginx.pid"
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

// NginxTLS selects a certificate from Master's certificate library.
type NginxTLS struct {
	CertID    string `json:"certId"`
	Protocols string `json:"protocols,omitempty"` // default TLSv1.2 TLSv1.3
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

// NginxCert is one entry of Master's certificate library.
type NginxCert struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CertPEM   string    `json:"certPem,omitempty"`
	KeyPEM    string    `json:"keyPem,omitempty"`
	NotAfter  time.Time `json:"notAfter,omitempty"`
	CreatedAt time.Time `json:"createdAt,omitempty"`
}

// Public drops the PEM bodies for list responses.
func (c NginxCert) Public() NginxCert {
	c.CertPEM = ""
	c.KeyPEM = ""
	return c
}

// DesiredNginx is the rendered nginx spec pushed to one mother.
type DesiredNginx struct {
	Enabled bool `json:"enabled"`
	// Hash lets the agent skip work when nothing changed.
	Hash  string            `json:"hash"`
	Files map[string]string `json:"files,omitempty"`
	// Certs carry the PEMs the generated config references.
	Certs []DesiredNginxCert `json:"certs,omitempty"`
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
)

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

// ValidateNginxConfig rejects values that could break (or inject into) the
// generated config. Called on every admin write.
func ValidateNginxConfig(cfg *NginxConfig) error {
	if cfg == nil {
		return nil
	}
	seenCert := false
	for i := range cfg.Sites {
		s := &cfg.Sites[i]
		if strings.TrimSpace(s.ID) == "" {
			return fmt.Errorf("site %d: id required", i)
		}
		if !reName.MatchString(sanitize(s.Name, 253)) {
			return fmt.Errorf("site %s: invalid server_name %q", s.ID, s.Name)
		}
		if len(s.Listens) == 0 {
			return fmt.Errorf("site %s: at least one listen port required", s.ID)
		}
		sawTLS := false
		for _, l := range s.Listens {
			if l.Port < 1 || l.Port > 65535 {
				return fmt.Errorf("site %s: bad port %d", s.ID, l.Port)
			}
			if l.TLS {
				sawTLS = true
			}
		}
		if s.TLS != nil {
			if !sawTLS {
				return fmt.Errorf("site %s: certificate requires a TLS listen port (plain :80 cannot use TLS)", s.ID)
			}
			if strings.TrimSpace(s.TLS.CertID) == "" {
				return fmt.Errorf("site %s: certId required", s.ID)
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
		for j := range s.Locations {
			loc := &s.Locations[j]
			if !rePath.MatchString(sanitize(loc.Path, 255)) {
				return fmt.Errorf("site %s location %s: invalid path %q", s.ID, loc.ID, loc.Path)
			}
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
		if !reTimeout.MatchString(sanitize(t, 12)) {
			return fmt.Errorf("bad ws timeout %q", t)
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
		if !reTimeout.MatchString(sanitize(t, 12)) {
			return fmt.Errorf("bad grpc timeout %q", t)
		}
	}
	if g.BufferSize != "" && !reSize.MatchString(sanitize(g.BufferSize, 12)) {
		return fmt.Errorf("bad grpc buffer size %q", g.BufferSize)
	}
	return nil
}

func validateHTTP(h NginxHTTP) error {
	for _, v := range []string{h.ClientMaxBodySize, h.GzipCompLevel} {
		if v == "" {
			continue
		}
		if !reSize.MatchString(sanitize(v, 12)) {
			return fmt.Errorf("bad http size %q", v)
		}
	}
	for _, t := range []string{h.KeepaliveTimeout, h.SendTimeout, h.ProxyConnectTimeout, h.ProxyReadTimeout, h.ProxySendTimeout} {
		if t == "" {
			continue
		}
		if !reTimeout.MatchString(sanitize(t, 12)) {
			return fmt.Errorf("bad http timeout %q", t)
		}
	}
	if h.GzipTypes != "" && !reTypes.MatchString(sanitize(h.GzipTypes, 255)) {
		return fmt.Errorf("bad gzip types %q", h.GzipTypes)
	}
	return nil
}

// RenderNginx turns one mother's admin config into the files the agent writes.
// certs maps certificate ids to their PEM pair (from Master's certificate
// library). Rendering is deterministic: same input, same Hash.
func RenderNginx(cfg *NginxConfig, certs map[string]NginxCert, nodeLabel string) (*DesiredNginx, error) {
	if cfg == nil {
		return nil, nil
	}
	if err := ValidateNginxConfig(cfg); err != nil {
		return nil, err
	}
	out := &DesiredNginx{Enabled: cfg.Enabled, Files: map[string]string{}}
	if !cfg.Enabled {
		// Keep the hash stable so re-pushing a disabled config is a no-op.
		out.Hash = hashFiles(nil, nil)
		return out, nil
	}

	files := map[string]string{}
	files[NginxConf] = renderNginxMain(nodeLabel)

	used := map[string]bool{}
	for _, s := range cfg.Sites {
		if !s.Enabled {
			continue
		}
		if s.TLS != nil {
			used[s.TLS.CertID] = true
		}
		files[NginxSitesDir+"/"+sanitize(s.ID, 64)+".conf"] = renderNginxSite(s)
	}
	for id := range used {
		c, ok := certs[id]
		if !ok {
			return nil, fmt.Errorf("certificate %s not found in library", id)
		}
		out.Certs = append(out.Certs, DesiredNginxCert{ID: id, CertPEM: c.CertPEM, KeyPEM: c.KeyPEM})
	}
	sort.Slice(out.Certs, func(i, j int) bool { return out.Certs[i].ID < out.Certs[j].ID })
	out.Files = files
	out.Hash = hashFiles(files, out.Certs)
	return out, nil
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

func renderNginxMain(nodeLabel string) string {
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

    include ` + NginxSitesDir + `/*.conf;
}
`)
	return b.String()
}

func renderNginxSite(s NginxSite) string {
	var b strings.Builder
	b.WriteString("# site: " + sanitize(s.Name, 253) + " (" + sanitize(s.ID, 64) + ")\n")
	b.WriteString("server {\n")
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
		id := sanitize(s.TLS.CertID, 64)
		b.WriteString("    ssl_certificate " + NginxCertsDir + "/" + id + ".crt;\n")
		b.WriteString("    ssl_certificate_key " + NginxCertsDir + "/" + id + ".key;\n")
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
	writeHTTPBlock(b, http, "        ", true)

	ws := site.WS
	if loc.WS != nil {
		ws = *loc.WS
	}
	grpc := site.GRPC
	if loc.GRPC != nil {
		grpc = *loc.GRPC
	}
	switch strings.ToLower(loc.Kind) {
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
			writeTimeout(b, "        ", "proxy_read_timeout", ws.ReadTimeout)
			writeTimeout(b, "        ", "proxy_send_timeout", ws.SendTimeout)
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
