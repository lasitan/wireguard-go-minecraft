package api

import (
	"testing"

	"golang.zx2c4.com/wireguard/src/core"
)

// The panel prints the CNAME of every certificate row verbatim, so the API has
// to name the record the domain needs rather than leaving the browser to rebuild
// it from the delegation zone.
func TestCertGroupsCarryCNAME(t *testing.T) {
	nodes := []core.Node{{
		ID:   "n1",
		Name: "web",
		Nginx: &core.NginxConfig{
			Enabled: true,
			Sites: []core.NginxSite{{
				ID:      "s1",
				Name:    "fuhwa.lasitan.com",
				Enabled: true,
				Listens: []core.NginxListen{{Port: 443, TLS: true}},
			}},
		},
	}}
	views := []nginxNodeView{{ID: "n1", Name: "web"}}

	dns := core.NginxAcme{Enabled: true, Challenge: "dns", DNSProvider: "master", DNSZone: "acme.kongchengli.cn"}
	got := certGroups(nodes, true, views, dns)
	if len(got) != 1 {
		t.Fatalf("groups = %d", len(got))
	}
	if got[0].CNAME != "_acme-challenge.lasitan.com" {
		t.Fatalf("cname = %q", got[0].CNAME)
	}
	// One name per domain, never the zone apex: pointing every row at the apex
	// would stack all their values on one name.
	if got[0].CNAMETarget != "lasitan.com.acme.kongchengli.cn" {
		t.Fatalf("cname target = %q", got[0].CNAMETarget)
	}

	// HTTP-01 publishes under the domain's own zone, so there is no delegation
	// record for the panel to show.
	plain := certGroups(nodes, false, views, core.NginxAcme{Enabled: true, Challenge: "http"})
	if len(plain) != 1 {
		t.Fatalf("groups = %d", len(plain))
	}
	if plain[0].CNAME != "" || plain[0].CNAMETarget != "" {
		t.Fatalf("http challenge carried a cname: %+v", plain[0])
	}
}
