export type Node = {
  id: string;
  name?: string;
  role: string;
  address: string;
  endpoint?: string;
  token?: string;
  listenPort?: number;
  lastSeen?: string;
  disabled?: boolean;
  routes?: string[];
  /** Mother-owned TCP camouflage; children inherit. */
  transport?: unknown;
  /** Native WireGuard UDP instead of TCP camouflage (mother cards). */
  udpMode?: boolean;
  /** Later address change loses an IP conflict. */
  addressChangedAt?: string;
  publicV4?: string;
  publicV6?: string;
  geoCountry?: string;
  geoCountryCode?: string;
  /** Side-by-side magnet cluster id: members share config and fail over for each other. */
  cluster?: string;
};

export type NodePatch = {
  name?: string;
  address?: string;
  enabled?: boolean;
  routes?: string[];
  /** > 0 makes the node a magnet mother card; 0 clears it. */
  listenPort?: number;
  /** Dial address override ("" = public IPv4 + listenPort). */
  endpoint?: string;
  /** Attach under a mother card; "" detaches. */
  parentId?: string;
  /** Attach to several mother cards at once (replaces the whole set). */
  parentIds?: string[];
  /** Join that card's cluster and adopt its config; "" leaves the cluster. */
  clusterWith?: string;
  /** Native WireGuard UDP on a mother card. */
  udpMode?: boolean;
  /** Mother-owned TCP camouflage JSON object/string. */
  transport?: unknown;
};

/** Mother card id → attached child ids (in attach order), and the reverse. */
export type MagnetStacks = {
  parentOf: Map<string, string>;
  childrenOf: Map<string, string[]>;
};

export type LivePeer = {
  publicKey: string;
  rx: number;
  tx: number;
  lastHandshake?: string;
  /** Smoothed tunnel handshake RTT toward this peer. */
  rttMs?: number;
  nodeId?: string;
  name?: string;
};

export type LiveForward = {
  protocol: string;
  listen: string;
  rx: number;
  tx: number;
};

export type IpTraffic = {
  ip: string;
  nodeId?: string;
  name?: string;
  rx: number;
  tx: number;
  rxRate: number;
  txRate: number;
  updatedAt?: number;
};

/** Master control link: grpc / ws = long connection, http = legacy polling. */
export type LinkKind = "grpc" | "http" | "offline";

export type NodeStats = {
  nodeId: string;
  link: LinkKind;
  lastSeen?: string;
  connectedAt?: string;
  rttMs?: number;
  /** Build version from the WS Hello; absent for HTTP / pre-2.0.3 agents. */
  agentVersion?: string;
  publicV4?: string;
  publicV6?: string;
  geoCountry?: string;
  geoCountryCode?: string;
  rxRate: number;
  txRate: number;
  sampleAt?: string;
  totals: { rx: number; tx: number };
  peers: LivePeer[];
  forwards: LiveForward[];
  ips: IpTraffic[];
};

export type TrafficRange = "1h" | "24h" | "7d" | "30d";

export type TrafficPoint = { ts: number; rx: number; tx: number };

export type TrafficSeries = {
  /** Node the curve belongs to (also set on pushed frames). */
  nodeId: string;
  range: TrafficRange;
  /** Bucket width in seconds. */
  step: number;
  points: TrafficPoint[];
};

export type Link = {
  fromNodeId: string;
  toNodeId: string;
  allowedIPs?: string[];
  keepalive?: number;
};

export type Forward = {
  nodeId: string;
  protocol: string;
  listen: string;
  destNodeId: string;
  /** "80", "1000-1002", or "*". Empty falls back to destPort. */
  dest?: string;
  destPort: number;
};

export type Mesh = {
  revision: number;
  nodes: Node[];
  links: Link[];
  forwards: Forward[];
  /** Master-chosen gateway mother per node and VPN subnet (lowest RTT); "master" = relay fallback. */
  paths?: Record<string, Record<string, string>>;
  /** Present when Master's cross-subnet relay is enabled. */
  relay?: { publicKey: string; port: number; host?: string };
  /** Offline cluster member → live member currently covering its forwards. */
  standby?: Record<string, string>;
};

export type Meta = {
  enrollToken: string;
  vpnSubnet: string;
  listen: string;
  defaultIface?: string;
  defaultPoll?: string;
  transport?: unknown;
  /** Master's cross-subnet fallback relay TCP port; 0 = disabled. */
  relayPort?: number;
  /** Admin-pinned origin IP/hostname for the emergency relay; empty = auto. */
  relayHost?: string;
  /** Last auto-detected public IPv4 of this Master. */
  relayPublicV4?: string;
};

export type MetaPatch = {
  enrollToken?: string;
  vpnSubnet?: string;
  transportJson?: string;
  relayPort?: number;
  relayHost?: string;
};

export type UpdateCommands = {
  linux: string;
  linuxCn: string;
  installed: string;
  windows: string;
};

export type ReleaseInfo = {
  tag: string;
  version: string;
  url: string;
  notes: string;
  publishedAt: string;
};

export type OutdatedAgent = {
  nodeId: string;
  name: string;
  /** "" = agent too old to report its build version. */
  version: string;
};

export type VersionInfo = {
  current: string;
  latest?: string;
  hasUpdate: boolean;
  release?: ReleaseInfo;
  checkedAt?: string;
  error?: string;
  disabled?: boolean;
  releasesUrl: string;
  commands: UpdateCommands;
  outdatedAgents: OutdatedAgent[];
  /** Pushed over the UI socket; mirrored here so HTTP polling still sees it. */
  upgrades?: UpgradeReport;
};

export type AgentInstallCommands = {
  masterUrl: string;
  linux: string;
  linuxCn: string;
  windows: string;
};

export type UpgradeRequest = { master?: boolean; nodeIds?: string[]; outdated?: boolean; force?: boolean };
export type UpgradeResult = { nodeId?: string; name?: string; ok: boolean; message: string };

/** One machine in the Master's upgrade report (key = node id or "master"). */
export type UpgradeTarget = {
  key: string;
  name?: string;
  phase: "running" | "done" | "failed";
  message: string;
  from?: string;
  to?: string;
  atMs: number;
};
export type UpgradeReport = { targets: UpgradeTarget[]; atMs: number };
export type UpgradeResponse = { master?: UpgradeResult; agents: UpgradeResult[]; upgrade?: UpgradeReport };

/** sending → running (updater started, waiting for the new version) → done | failed */
export type UpgradePhase = "sending" | "running" | "done" | "failed";
export type UpgradeStatus = { phase: UpgradePhase; message: string; from: string; at: number };

export type Cam = { x: number; y: number; w: number; h: number };
export type Focus = { x: number; y: number; scale: number };

export type PlacedNode = { node: Node; x: number; y: number };

/** Traffic-light status for topology edges. */
export type EdgeStatus = "green" | "yellow" | "red" | "grey";

/** Solid = active rule; dashed = indirect reachability. Mutually exclusive per pair. */
export type EdgeKind = "solid" | "dashed" | "gateway";

export type TopologyEdge = {
  id: string;
  fromId: string;
  toId: string;
  x1: number;
  y1: number;
  x2: number;
  y2: number;
  /** Orthogonal (PCB-style) polyline. */
  pathD: string;
  kind: EdgeKind;
  status: EdgeStatus;
  /** When green, dashes animate toward Master along this orientation. */
  flowTowardMaster: boolean;
};

export type IpConflictMap = Map<string, true>;

/* —— Nginx (per mother card) ———————————————————————————————— */

export type NginxListen = { port: number; tls?: boolean; http2?: boolean };

/** Only valid when at least one listen carries TLS; plain :80 forbids certs. */
export type NginxTLS = {
  /** Library certificate id; empty when `auto` is on. */
  certId: string;
  /** Built-in ACME: the card issues and renews this certificate itself. */
  auto?: boolean;
  protocols?: string;
};

/**
 * WebSocket plumbing. nginx cannot compress ws payloads itself, so
 * compression="on" forwards the client's Sec-WebSocket-Extensions header.
 */
export type NginxWS = {
  enabled: boolean;
  compression?: "" | "on" | "off";
  readTimeout?: string;
  sendTimeout?: string;
};

export type NginxGRPC = {
  enabled: boolean;
  socketKeepalive?: boolean;
  readTimeout?: string;
  sendTimeout?: string;
  connectTimeout?: string;
  bufferSize?: string;
};

export type NginxHTTP = {
  clientMaxBodySize?: string;
  keepaliveTimeout?: string;
  sendTimeout?: string;
  proxyConnectTimeout?: string;
  proxyReadTimeout?: string;
  proxySendTimeout?: string;
  gzip?: boolean;
  gzipCompLevel?: string;
  gzipTypes?: string;
  accessLog?: boolean;
};

export type NginxLocation = {
  id: string;
  path: string;
  /** "" prefix | "=" exact | "~" regex */
  match?: "" | "=" | "~";
  kind: "proxy" | "grpc" | "static";
  target?: string;
  root?: string;
  ws?: NginxWS;
  grpc?: NginxGRPC;
  http?: NginxHTTP;
};

export type NginxSite = {
  id: string;
  name: string;
  enabled: boolean;
  listens: NginxListen[];
  tls?: NginxTLS;
  ws: NginxWS;
  grpc: NginxGRPC;
  http: NginxHTTP;
  locations?: NginxLocation[];
};

export type NginxConfig = {
  enabled: boolean;
  version?: string;
  sites?: NginxSite[];
  /** Adopted sources deleted in the panel; they are never imported again. */
  importDeleted?: string[];
};

export type NginxCert = {
  id: string;
  name: string;
  notAfter?: string;
  createdAt?: string;
  /** "acme" = issued and renewed by the card, "manual" = legacy import. */
  source?: string;
  domains?: string[];
  nodeId?: string;
};

/** Global ACME policy edited in the nginx panel; master.json only seeds it. */
export type NginxAcmePolicy = {
  enabled: boolean;
  email?: string;
  directoryUrl?: string;
  renewBeforeDays?: number;
  /** "http" or "dns"; dns validates through the CNAME delegation zone. */
  challenge?: string;
  dnsZone?: string;
  /** Who answers for dnsZone: "cloudflare" edits it by API, "master" serves it. */
  dnsProvider?: string;
  /** Where master's own authoritative DNS answers, default ":53". */
  dnsListen?: string;
  /** Nameserver the parent zone delegates dnsZone to, and its address. */
  dnsNs?: string;
  dnsNsIp?: string;
  /** Write-only: never sent to the browser, only posted when changed. */
  dnsToken?: string;
  /** True when master already holds a DNS token. */
  dnsReady?: boolean;
  /** Cover the registrable root domain plus its wildcard in every order. */
  wildcard?: boolean;
};

/** Master's built-in authoritative DNS, as the panel shows it. */
export type NginxDNSStatus = {
  zone?: string;
  listen?: string;
  ns?: string;
  nsIp?: string;
  running: boolean;
  error?: string;
  records: { name: string; value: string; expires: string }[];
};

export type NginxStatus = {
  nodeId: string;
  installed: boolean;
  version?: string;
  running: boolean;
  managed: boolean;
  appliedHash?: string;
  error?: string;
  updatedAt?: string;
  /** Certificates this card holds for its auto-TLS sites. */
  certs?: NginxCertReport[];
  /** Config directory of the nginx this card already had and we took over. */
  adoptedFrom?: string;
  /** Config directory of an nginx this card runs that we have not adopted yet:
   * installing here adopts it (sites kept, service stopped) instead of failing
   * on a busy port. */
  foreignFrom?: string;
  /** Vhost files adopted from that nginx, served as-is. */
  imported?: NginxImportedSite[];
  /** Why adopted files are not live (clash with managed sites, bad syntax). */
  importError?: string;
  /** Managed sites nginx refused, taken out so the rest keeps serving. */
  siteError?: string;
};

/** One config file inherited from the machine's own nginx. Imported once; it can
 * be deleted in the panel, and then the source file is not copied in again. */
export type NginxImportedSite = {
  name: string;
  source?: string;
  servers?: string[];
  ports?: number[];
  tls?: boolean;
  targets?: string[];
  rejected?: string;
};

export type NginxCertReport = {
  domains: string[];
  notAfter?: string;
  error?: string;
  /** CA that signed the file; empty on a self-signed placeholder. */
  issuer?: string;
  /** True while the card is serving its own placeholder, so browsers warn. */
  selfSigned?: boolean;
};

export type NginxNode = {
  id: string;
  name: string;
  cluster?: string;
  address: string;
  listenPort: number;
  online: boolean;
  disabled: boolean;
  /** Mother cards keep their own branch in the tree, but every card can host
   * nginx now. */
  mother: boolean;
  nginx?: NginxConfig;
  status?: NginxStatus;
};

/** One certificate the panel can apply for: a registrable domain with the sites
 * that have to serve it. */
export type NginxCertGroup = {
  base: string;
  domains: string[];
  sites: NginxCertSiteRef[];
  /** Record the domain's _acme-challenge must point at, when DNS-01 is on. */
  cname?: string;
  /** Target of that CNAME: this domain's own name inside the delegation zone. */
  cnameTarget?: string;
};

export type NginxCertSiteRef = {
  nodeId: string;
  nodeName?: string;
  siteId: string;
  name: string;
  /** Site already asks for an automatic certificate. */
  auto: boolean;
  /** Site already listens with TLS. */
  tls: boolean;
};

export type NginxView = {
  nodes: NginxNode[];
  certs: NginxCert[];
  acme: NginxAcmePolicy;
  certGroups: NginxCertGroup[];
  /** Present when the policy points DNS-01 at master's built-in DNS. */
  dns?: NginxDNSStatus;
};
