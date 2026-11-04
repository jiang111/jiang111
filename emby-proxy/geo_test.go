package main

import (
	"path/filepath"
	"testing"
)

func TestCountryName(t *testing.T) {
	for cc, want := range map[string]string{"CN": "中国", "HK": "香港", "JP": "日本", "US": "美国", "??": "未知", "ZZ": "ZZ", "": "未知"} {
		if got := countryName(cc); got != want {
			t.Errorf("countryName(%q) = %q, want %q", cc, got, want)
		}
	}
}

func TestGeoWantedWithSites(t *testing.T) {
	m := NewManager(filepath.Join(t.TempDir(), "config.json"), &Config{Secret: "s"})
	if m.geoWanted() {
		t.Fatal("no sites, no acl → not wanted")
	}
	m.mu.Lock()
	m.cfg.Sites = []*Site{{ID: "s1", Name: "A", Enabled: false, Upstream: "https://a.example.net"}}
	m.mu.Unlock()
	if m.geoWanted() {
		t.Fatal("disabled site → not wanted")
	}
	m.mu.Lock()
	m.cfg.Sites[0].Enabled = true
	m.mu.Unlock()
	if !m.geoWanted() {
		t.Fatal("enabled site → wanted")
	}
}
