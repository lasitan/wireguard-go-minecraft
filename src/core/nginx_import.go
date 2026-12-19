package core

import (
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// NginxImportedSite summarizes one config file adopted from the machine's own
// nginx (a distro package, a hand-written /etc/nginx, ...).
//
// The file itself is copied byte for byte into NginxImportedDir and included
// from the managed main config, so whatever the operator already served keeps
// answering exactly as before: Lasitan takes over the process and the ports, not
// the site definitions. Editing stays in the original file, which is why the
// panel lists these rows read-only.
type NginxImportedSite struct {
	// Name is the file name inside NginxImportedDir.
	Name string `json:"name"`
	// Source is where the file came from on the machine.
	Source string `json:"source,omitempty"`
	// Servers lists the server_name values found in the file.
	Servers []string `json:"servers,omitempty"`
	// Ports lists the listen ports (sorted, deduped).
	Ports []int `json:"ports,omitempty"`
	// TLS is true when any listen carries ssl.
	TLS bool `json:"tls,omitempty"`
	// Targets lists proxy_pass / grpc_pass / root values for a quick glance.
	Targets []string `json:"targets,omitempty"`
	// Rejected explains why the file is not loaded (clash with managed sites,
	// syntax error). Empty means it is live.
	Rejected string `json:"rejected,omitempty"`
}

var (
	reServerNameDir = regexp.MustCompile(`(?mi)^[ \t]*server_name[ \t]+([^;]+);`)
	reListenDir     = regexp.MustCompile(`(?mi)^[ \t]*listen[ \t]+([^;]+);`)
	reTargetDir     = regexp.MustCompile(`(?mi)^[ \t]*(?:proxy_pass|grpc_pass|root)[ \t]+([^;]+);`)
	reListenLine    = regexp.MustCompile(`(?m)^([ \t]*listen[^;\n]*);`)
	reDefaultToken  = regexp.MustCompile(`[ \t]+default(_server)?\b`)
	reAddrPort      = regexp.MustCompile(`^(?:\[[^\]]*\]:|(?:[0-9A-Za-z._-]+:))?([0-9]{1,5})$`)
)

// ExtractServerBlocks returns every top-level server{} block written directly
// inside the http{} block of body. Hand-written nginx.conf files keep their
// vhosts inline; copying the whole file would nest a second http{} inside ours,
// so only the blocks are lifted out.
func ExtractServerBlocks(body string) []string {
	var out []string
	var stack []string
	var word strings.Builder
	wordStart := -1
	// last/lastAt hold the most recently completed word: the block name arrives
	// one whitespace before its "{".
	last, lastAt := "", -1
	start := -1

	finishWord := func() {
		if word.Len() == 0 {
			return
		}
		last, lastAt = word.String(), wordStart
		word.Reset()
		wordStart = -1
	}

	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c == '#':
			for i < len(body) && body[i] != '\n' {
				i++
			}
		case c == '"' || c == '\'':
			quote := c
			for i++; i < len(body); i++ {
				if body[i] == '\\' {
					i++
					continue
				}
				if body[i] == quote {
					break
				}
			}
		case c == '{':
			finishWord()
			if last == "server" && len(stack) == 1 && stack[0] == "http" && start < 0 {
				start = lastAt
			}
			stack = append(stack, last)
			last, lastAt = "", -1
		case c == '}':
			word.Reset()
			wordStart = -1
			last, lastAt = "", -1
			if len(stack) == 0 {
				continue
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if top == "server" && start >= 0 {
				out = append(out, body[start:i+1])
				start = -1
			}
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';':
			finishWord()
		default:
			if wordStart < 0 {
				wordStart = i
			}
			word.WriteByte(c)
		}
	}
	return out
}

// StripDefaultServer removes default/default_server from listen directives.
// The managed main config owns the default server (the ACME catch-all), and two
// defaults on the same port make `nginx -t` refuse the whole tree.
func StripDefaultServer(body string) string {
	return reListenLine.ReplaceAllStringFunc(body, func(line string) string {
		m := reListenLine.FindStringSubmatch(line)
		if len(m) < 2 {
			return line
		}
		return reDefaultToken.ReplaceAllString(m[1], "") + ";"
	})
}

// SummarizeNginxConfig reports what a config file serves: names, ports, whether
// it terminates TLS, and where requests go.
func SummarizeNginxConfig(body string) (servers []string, ports []int, tls bool, targets []string) {
	seenName := map[string]bool{}
	for _, m := range reServerNameDir.FindAllStringSubmatch(body, -1) {
		for _, f := range strings.Fields(m[1]) {
			f = strings.TrimSpace(strings.TrimSuffix(f, ";"))
			if f == "" || seenName[f] {
				continue
			}
			seenName[f] = true
			servers = append(servers, f)
		}
	}
	seenPort := map[int]bool{}
	for _, m := range reListenDir.FindAllStringSubmatch(body, -1) {
		fields := strings.Fields(m[1])
		if len(fields) == 0 {
			continue
		}
		for _, f := range fields[1:] {
			if f == "ssl" {
				tls = true
			}
		}
		if p, ok := listenPort(fields[0]); ok && !seenPort[p] {
			seenPort[p] = true
			ports = append(ports, p)
		}
	}
	sort.Ints(ports)

	seenTarget := map[string]bool{}
	for _, m := range reTargetDir.FindAllStringSubmatch(body, -1) {
		v := strings.TrimSpace(m[1])
		v = strings.TrimPrefix(v, "http://")
		v = strings.TrimPrefix(v, "https://")
		v = strings.TrimPrefix(v, "grpc://")
		v = strings.TrimPrefix(v, "grpcs://")
		if v == "" || seenTarget[v] {
			continue
		}
		seenTarget[v] = true
		targets = append(targets, v)
	}
	return servers, ports, tls, targets
}

// sharedBlocks are http-level blocks an adopted vhost may reference by name.
// Importing only server{} blocks leaves those names undefined, and nginx then
// refuses the whole tree with `host not found in upstream "<name>"`.
var sharedBlocks = map[string]bool{
	"upstream": true,
	"map":      true,
	"geo":      true,
}

// sharedDirectives are http-level single-line directives a vhost may reference
// (limit_req zone=..., proxy_cache ..., log_format ...). Same reasoning as
// sharedBlocks: without them the adopted servers cannot be loaded.
var sharedDirectives = map[string]bool{
	"log_format":         true,
	"limit_req_zone":     true,
	"limit_conn_zone":    true,
	"limit_zone":         true,
	"proxy_cache_path":   true,
	"fastcgi_cache_path": true,
	"uwsgi_cache_path":   true,
	"scgi_cache_path":    true,
}

// ExtractSharedBlocks returns the http-level definitions in body that a server{}
// block may refer to: upstream / map / geo blocks plus log-format, cache and
// limit directives. Snippets are verbatim so the adopted behaviour is unchanged;
// the caller dedupes them by SharedKey.
func ExtractSharedBlocks(body string) []string {
	var out []string
	var stack []string
	stmtStart, wordStart := -1, -1
	blockStart := -1
	var word, first strings.Builder
	// A conf.d file imported as-is sits directly inside our http{} block, so its
	// own top level is http level too; nginx.conf keeps the same names one level
	// down. Both positions count.
	atHTTP := func() bool {
		return len(stack) == 0 || (len(stack) == 1 && stack[0] == "http")
	}

	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c == '#':
			for i < len(body) && body[i] != '\n' {
				i++
			}
		case c == '"' || c == '\'':
			quote := c
			for i++; i < len(body); i++ {
				if body[i] == '\\' {
					i++
					continue
				}
				if body[i] == quote {
					break
				}
			}
		case c == '{':
			// The block name is the statement's first word: `upstream name {`
			// ends with the upstream's own name, not with the keyword.
			name := first.String()
			word.Reset()
			wordStart = -1
			if atHTTP() && sharedBlocks[name] {
				blockStart = stmtStart
			}
			stack = append(stack, name)
			stmtStart = -1
			first.Reset()
		case c == '}':
			word.Reset()
			wordStart = -1
			if len(stack) == 0 {
				continue
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if blockStart >= 0 && atHTTP() && sharedBlocks[top] {
				out = append(out, strings.TrimSpace(body[blockStart:i+1]))
				blockStart = -1
			}
			stmtStart = -1
			first.Reset()
		case c == ';':
			if atHTTP() && stmtStart >= 0 {
				name := first.String()
				snippet := strings.TrimSpace(body[stmtStart : i+1])
				if sharedDirectives[name] && !strings.Contains(snippet, "\n") {
					out = append(out, snippet)
				}
			}
			word.Reset()
			wordStart = -1
			stmtStart = -1
			first.Reset()
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			word.Reset()
			wordStart = -1
		default:
			if wordStart < 0 {
				wordStart = i
			}
			if stmtStart < 0 {
				stmtStart = i
			}
			// Only the statement's first word names the directive.
			if stmtStart == wordStart {
				first.WriteByte(c)
			}
			word.WriteByte(c)
		}
	}
	return out
}

var reTempPath = regexp.MustCompile(`(?mi)^[ \t]*(?:client_body_temp_path|proxy_temp_path|fastcgi_temp_path|uwsgi_temp_path|scgi_temp_path)[ \t]+[^;\n]*;[ \t]*\r?\n?`)

// StripTempPaths removes *_temp_path directives from an adopted file. They point
// at the distro's own cache directories (/var/lib/nginx/...), which nginx tries
// to chown to its worker user; when that fails the whole config is refused with
// `chown(...) failed (1: Operation not permitted)`. The managed main config sets
// these paths inside our own tree instead, so the adopted site still works.
func StripTempPaths(body string) string {
	return reTempPath.ReplaceAllString(body, "")
}

// SharedKey identifies a snippet returned by ExtractSharedBlocks so the agent can
// drop duplicates: two definitions of the same upstream or map make nginx refuse
// the whole tree, and adopted files often repeat what nginx.conf carries inline.
func SharedKey(snippet string) string {
	fields := strings.Fields(snippet)
	if len(fields) == 0 {
		return ""
	}
	if sharedBlocks[fields[0]] && len(fields) > 1 {
		return fields[0] + " " + fields[1]
	}
	return strings.Join(fields, " ")
}

// listenPort reads the port out of one listen value: "80", "443 ssl",
// "[::]:443", "127.0.0.1:8080", "unix:/run/x.sock".
func listenPort(v string) (int, bool) {
	if strings.HasPrefix(v, "unix:") {
		return 0, false
	}
	m := reAddrPort.FindStringSubmatch(v)
	if len(m) < 2 {
		return 0, false
	}
	p, err := strconv.Atoi(m[1])
	if err != nil || p < 1 || p > 65535 {
		return 0, false
	}
	return p, true
}

// IsPlaceholderSite reports the distro's stock welcome page: a file named
// default(.conf) whose only server_name is "_" (or nothing at all). Importing it
// would put a catch-all back on :80 and fight the managed sites.
func IsPlaceholderSite(file string, servers []string) bool {
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(file), ".conf"))
	if base != "default" {
		return false
	}
	for _, s := range servers {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "", "_", "localhost":
		default:
			return false
		}
	}
	return true
}
