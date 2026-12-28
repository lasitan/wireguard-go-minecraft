package store_test

import (
	"testing"

	"golang.zx2c4.com/wireguard/src/core"
	. "golang.zx2c4.com/wireguard/src/master/store"
)

// A policy saved from the panel must survive a restart; master.json only seeds
// the very first start, otherwise a restart would silently undo the edit.
func TestAcmePolicyPanelValueSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAcmePolicy(core.NginxAcme{
		Enabled:         true,
		Email:           "panel@example.com",
		DirectoryURL:    "https://acme-staging-v02.api.letsencrypt.org/directory",
		RenewBeforeDays: 12,
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	st2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()
	st2.SeedAcmePolicy(core.NginxAcme{Enabled: false, Email: "master.json@example.com"})
	got := st2.AcmePolicy()
	if !got.Enabled || got.Email != "panel@example.com" || got.RenewBeforeDays != 12 {
		t.Fatalf("panel policy lost on restart: %+v", got)
	}
	if got.DirectoryURL != "https://acme-staging-v02.api.letsencrypt.org/directory" {
		t.Fatalf("directory url lost: %q", got.DirectoryURL)
	}
}

func TestAcmePolicySeedAppliesWithoutPanelValue(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	st.SeedAcmePolicy(core.NginxAcme{Enabled: true, Email: "master.json@example.com", RenewBeforeDays: 40})
	got := st.AcmePolicy()
	if !got.Enabled || got.Email != "master.json@example.com" || got.RenewBeforeDays != 40 {
		t.Fatalf("seed not applied: %+v", got)
	}
}
