// Package core holds the shared mesh schema and the desired-config compiler
// used by the Master control plane and agents.
package core

import (
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	RoleServer = "server"
	RoleClient = "client"
)

// Mesh is the authoritative configuration table stored on the Master.
type Mesh struct {
	Revision int       `json:"revision"`
	Nodes    []Node    `json:"nodes"`
	Links    []Link    `json:"links"`
	Forwards []Forward `json:"forwards"`
	// Paths is Master-owned (lowest-RTT gateway per node and subnet); admin
	// mesh edits never write it.
	Paths PathChoices `json:"paths,omitempty"`
	// Relay is Master's built-in fallback relay (nil = disabled); Master-owned.
	Relay *Relay `json:"relay,omitempty"`
	// Standby maps an offline cluster member to the online member that takes
	// over its forwards; Master-owned.
	Standby map[string]string `json:"standby,omitempty"`
}

// RelayNodeID stands for Master's relay wherever a gateway node id is expected.
const RelayNodeID = "master"

// RelayEndpointHost is replaced by each agent with its own Master URL host
// when Host is empty. A CDN hostname cannot carry the camouflage TCP port.
const RelayEndpointHost = "@master"

// Relay describes Master's fallback relay: a WireGuard peer that only forwards
// between agents, used for cross-subnet traffic when no mother is reachable.
type Relay struct {
	PublicKey string `json:"publicKey"`
	Port      uint16 `json:"port"`
	// Host is Master's public IP (or a non-CDN hostname) agents dial.
	// Empty keeps Endpoint as @master:port for agents to resolve locally.
	Host string `json:"host,omitempty"`
}

// Endpoint is the address agents dial for the emergency relay.
func (r *Relay) Endpoint() string {
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = RelayEndpointHost
	}
	return net.JoinHostPort(host, strconv.Itoa(int(r.Port)))
}

// Node is a tunnel endpoint managed by Master.
// ID is a Master-assigned UUID that uniquely identifies the agent.
type Node struct {
	ID           string          `json:"id"` // UUID v4
	Name         string          `json:"name,omitempty"`
	Role         string          `json:"role"` // server | client
	PublicKey    string          `json:"publicKey"`
	PrivateKey   string          `json:"privateKey,omitempty"`
	Address      string          `json:"address"`
	ListenPort   uint16          `json:"listenPort,omitempty"`
	Endpoint     string          `json:"endpoint,omitempty"`
	MTU          int             `json:"mtu,omitempty"`
	Token        string          `json:"token"`
	Interface    string          `json:"interface,omitempty"`    // TUN name, default lc0 (Master-managed)
	PollInterval string          `json:"pollInterval,omitempty"` // default 10s (Master-managed)
	Transport    json.RawMessage `json:"transport,omitempty"`    // mother-owned TCP camouflage; children inherit
	// UdpMode selects native WireGuard UDP (no camouflage, max performance).
	// Exclusive with Transport camouflage: DesiredConfig omits Transport while
	// true. Only meaningful on magnet parents; children inherit it.
	UdpMode  bool      `json:"udpMode,omitempty"`
	LastSeen time.Time `json:"lastSeen,omitempty"`

	// Disabled nodes are removed from every peer list (tunnel down) but keep
	// their Master connection so they can be re-enabled.
	Disabled bool `json:"disabled,omitempty"`
	// Routes are extra CIDRs reachable through this node (subnet router).
	Routes []string `json:"routes,omitempty"`
	// AddressChangedAt decides IP-conflict precedence: the later change loses.
	AddressChangedAt time.Time `json:"addressChangedAt,omitempty"`
	// Cluster groups side-by-side magnet cards: members share config, and a
	// card attached to one member mother is served by every member.
	Cluster string `json:"cluster,omitempty"`
	// Nginx is the per-mother reverse-proxy config (nil = never managed).
	// Only mothers (ListenPort > 0) accept it; Master renders it to files.
	Nginx *NginxConfig `json:"nginx,omitempty"`

	// Server-observed fields (never accepted from admin mesh edits).
	PublicV4       string    `json:"publicV4,omitempty"`
	PublicV6       string    `json:"publicV6,omitempty"`
	GeoCountry     string    `json:"geoCountry,omitempty"`
	GeoCountryCode string    `json:"geoCountryCode,omitempty"`
	GeoUpdatedAt   time.Time `json:"geoUpdatedAt,omitempty"`
}

// PreserveServerFields copies Master-owned fields from cur into n, so admin
// mesh edits (which never see private keys) cannot wipe them.
func (n *Node) PreserveServerFields(cur Node) {
	if n.PrivateKey == "" {
		n.PrivateKey = cur.PrivateKey
	}
	if n.Token == "" {
		n.Token = cur.Token
	}
	n.LastSeen = cur.LastSeen
	n.PublicV4 = cur.PublicV4
	n.PublicV6 = cur.PublicV6
	n.GeoCountry = cur.GeoCountry
	n.GeoCountryCode = cur.GeoCountryCode
	n.GeoUpdatedAt = cur.GeoUpdatedAt
	if n.Address != cur.Address {
		n.AddressChangedAt = time.Now().UTC()
	} else {
		n.AddressChangedAt = cur.AddressChangedAt
	}
	// Nginx is edited through its own endpoint; a mesh edit that never saw the
	// field must not wipe it.
	if n.Nginx == nil {
		n.Nginx = cur.Nginx
	}
}

// Link means fromNode dials toNode (client→server typically).
type Link struct {
	FromNodeID string   `json:"fromNodeId"`
	ToNodeID   string   `json:"toNodeId"`
	AllowedIPs []string `json:"allowedIPs,omitempty"`
	Keepalive  int      `json:"keepalive,omitempty"`
}

// Forward is a port-forward task on nodeId toward destNodeId:destPort.
type Forward struct {
	NodeID     string `json:"nodeId"`
	Protocol   string `json:"protocol"`
	Listen     string `json:"listen"`
	DestNodeID string `json:"destNodeId"`
	// Dest is "80", "1000-1002", or "*". Empty means DestPort alone.
	// "*" forwards each listen port to the same port on the destination.
	Dest     string `json:"dest,omitempty"`
	DestPort uint16 `json:"destPort"`
}

// DesiredConfig is what an agent applies (fully Master-authored).
type DesiredConfig struct {
	Revision      int              `json:"revision"`
	NodeID        string           `json:"nodeId"`
	Role          string           `json:"role"`
	InterfaceName string           `json:"interfaceName"`
	PollInterval  string           `json:"pollInterval"`
	Interface     DesiredIface     `json:"interface"`
	Peers         []DesiredPeer    `json:"peers"`
	Forwards      []DesiredForward `json:"forwards"`
	IPForward     bool             `json:"ipForward"`
	Transport     json.RawMessage  `json:"transport,omitempty"`
	// UdpMode: native WireGuard UDP only — no camouflage applied.
	UdpMode bool `json:"udpMode,omitempty"`
	// Nginx is set only for mothers whose admin config exists; Enabled=false
	// means "stop the managed instance and remove generated sites".
	Nginx *DesiredNginx `json:"nginx,omitempty"`
}

type DesiredIface struct {
	PrivateKey string `json:"privateKey"`
	Address    string `json:"address"`
	ListenPort uint16 `json:"listenPort,omitempty"`
	MTU        int    `json:"mtu,omitempty"`
}

type DesiredPeer struct {
	PublicKey  string   `json:"publicKey"`
	Endpoint   string   `json:"endpoint,omitempty"`
	AllowedIPs []string `json:"allowedIPs"`
	Keepalive  int      `json:"keepalive,omitempty"`
}

type DesiredForward struct {
	Protocol string `json:"protocol"`
	Listen   string `json:"listen"`
	DestHost string `json:"destHost"`
	// Dest is "80", "1000-1002", or "*". Empty means DestPort alone.
	Dest     string `json:"dest,omitempty"`
	DestPort uint16 `json:"destPort"`
}

// NginxStatus is what a mother reports about its nginx instance. It is
// advisory; Master keeps only the last value per node in memory.
type NginxStatus struct {
	NodeID      string    `json:"nodeId"`
	Installed   bool      `json:"installed"`
	Version     string    `json:"version,omitempty"`
	Running     bool      `json:"running"`
	Managed     bool      `json:"managed"` // our /etc/lasitan/nginx is in use
	AppliedHash string    `json:"appliedHash,omitempty"`
	Error       string    `json:"error,omitempty"`
	UpdatedAt   time.Time `json:"updatedAt"`
	// Certs carries the PEM pairs the agent holds for auto-managed (ACME) sites.
	Certs []NginxCertReport `json:"certs,omitempty"`
	// AdoptedFrom is the config directory of the nginx this card already had
	// before Lasitan took over ("" when there was none).
	AdoptedFrom string `json:"adoptedFrom,omitempty"`
	// ForeignFrom is the config directory of an nginx on this card that Lasitan
	// has not taken over yet: the machine already runs one, and installing here
	// adopts it instead of fighting it for the ports.
	ForeignFrom string `json:"foreignFrom,omitempty"`
	// Imported lists the vhost files adopted from that nginx, served as-is.
	Imported []NginxImportedSite `json:"imported,omitempty"`
	// ImportError explains why adopted files are not live (clash with managed
	// sites, syntax error). Imported rows keep Rejected set in that case.
	ImportError string `json:"importError,omitempty"`
	// SiteError names managed sites that had to be taken out of the config
	// because nginx refused their generated file. Everything else keeps serving.
	SiteError string `json:"siteError,omitempty"`
}

// NginxCertReport is one certificate the agent holds on disk for an
// auto-managed (ACME) domain set.
type NginxCertReport struct {
	Domains  []string  `json:"domains"`
	CertPEM  string    `json:"certPem,omitempty"`
	KeyPEM   string    `json:"keyPem,omitempty"`
	NotAfter time.Time `json:"notAfter,omitempty"`
	Error    string    `json:"error,omitempty"`
	// Issuer names the CA that signed the file, so the panel can show which
	// authority browsers will trust. Empty on a self-signed file.
	Issuer string `json:"issuer,omitempty"`
	// SelfSigned marks the placeholder a card writes when no CA has signed yet:
	// the site serves TLS but every browser warns, which is the difference the
	// panel has to make obvious.
	SelfSigned bool `json:"selfSigned,omitempty"`
}

func EmptyMesh() Mesh {
	return Mesh{Revision: 0, Nodes: []Node{}, Links: []Link{}, Forwards: []Forward{}}
}

func (m *Mesh) FindNode(id string) *Node {
	for i := range m.Nodes {
		if m.Nodes[i].ID == id {
			return &m.Nodes[i]
		}
	}
	return nil
}

func (m *Mesh) FindNodeByToken(token string) *Node {
	for i := range m.Nodes {
		if m.Nodes[i].Token != "" && m.Nodes[i].Token == token {
			return &m.Nodes[i]
		}
	}
	return nil
}

// WithoutPrivateKeys strips private keys for admin GET responses (tokens are
// kept because the UI shows agent bootstrap).
func (m Mesh) WithoutPrivateKeys() Mesh {
	cp := m
	cp.Nodes = make([]Node, len(m.Nodes))
	copy(cp.Nodes, m.Nodes)
	for i := range cp.Nodes {
		cp.Nodes[i].PrivateKey = ""
	}
	return cp
}
