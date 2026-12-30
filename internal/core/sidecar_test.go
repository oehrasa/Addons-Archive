package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSidecarKey(t *testing.T) {
	key, err := SidecarKey("Owner/My-Repo_1.2")
	if err != nil {
		t.Fatal(err)
	}
	if key != "Owner__My-Repo_1.2" {
		t.Fatalf("got %q", key)
	}
	for _, bad := range []string{"", "a", "a/b/c", "../x", "a/..", "a/"} {
		if _, err := SidecarKey(bad); err == nil {
			t.Errorf("expected invalid %q", bad)
		}
	}
}

func TestSidecarMetaEqualIgnoringFetchedAtAndOrder(t *testing.T) {
	a := SidecarMeta{Name: "a/b", Family: "f", LicenseSPDX: "MIT", Authors: []string{"x", "y"}, FetchedAt: "1"}
	b := SidecarMeta{Name: "a/b", Family: "f", LicenseSPDX: "MIT", Authors: []string{"y", "x"}, FetchedAt: "2"}
	if !SidecarMetaEqual(a, b) {
		t.Fatal("expected equal")
	}
	b.LicenseSPDX = "GPL-3.0-only"
	if SidecarMetaEqual(a, b) {
		t.Fatal("license change must differ")
	}
}

func TestMergeCatalogMeta(t *testing.T) {
	base := SidecarMeta{Name: "A/B", RepoID: 1, LicenseSPDX: "MIT", URL: "https://github.com/A/B"}
	entries := []CatalogEntry{
		{
			Name: "First", Description: "desc one", MCVersion: "1.21", Authors: []string{"alice"},
			Features: CatalogFeatures{
				Modules:     []CatalogFeature{{Name: "KillAura"}},
				Commands:    []CatalogFeature{{Name: "bind"}},
				HudElements: []CatalogFeature{{Name: "ArrayList"}},
			},
		},
		{
			Name: "Second", Description: "desc two", MCVersion: "1.22", Authors: []string{"alice", "bob"},
			Features: CatalogFeatures{
				Modules: []CatalogFeature{{Name: "KillAura"}, {Name: "ESP"}},
			},
		},
	}
	m := MergeCatalogMeta(base, entries)
	if m.Description != "desc one" || m.MCVersion != "1.21" {
		t.Fatalf("meta: %+v", m)
	}
	if len(m.Authors) != 2 || len(m.AddonNames) != 2 {
		t.Fatalf("authors/addons: %+v", m)
	}
	if len(m.Features.Modules) != 2 || len(m.Features.Commands) != 1 || len(m.Features.HudElements) != 1 {
		t.Fatalf("features: %+v", m.Features)
	}
}

func TestBuildManifestAndRestoreSidecars(t *testing.T) {
	root := t.TempDir()
	sc1 := SidecarMeta{
		RepoID: 1, Name: "a/b", Family: "fam", URL: "https://github.com/a/b",
		LicenseSPDX: "MIT", Description: "d", Authors: []string{"x"},
		Features: FeatureNames{Modules: []string{"M"}}, FetchedAt: "2026-01-01T00:00:00Z",
	}
	sc2 := SidecarMeta{RepoID: 2, Name: "c/d", Family: "fam", URL: "https://github.com/c/d", LicenseSPDX: "Apache-2.0"}
	m := BuildManifest("fam.git", []SidecarMeta{sc2, sc1}, time.Unix(0, 0))
	if m.Family != "fam" || len(m.Repos) != 2 || m.Repos[0].Name != "a/b" || m.Repos[1].Name != "c/d" {
		t.Fatalf("manifest: %+v", m)
	}
	mb, _ := json.MarshalIndent(m, "", "  ")
	files := map[string]string{
		"repos.json":     "manifest-url",
		"README.a__b.md": "readme-url",
		"README.c__d.md": "readme2-url",
	}
	content := map[string][]byte{
		"manifest-url": mb,
		"readme-url":   []byte("# b\n"),
		"readme2-url":  nil,
	}
	download := func(u, dest string) error {
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dest, content[u], 0o644)
	}
	if err := RestoreSidecarsFromRecord(root, "fam.git", files, download); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSidecarMeta(SidecarMetaPath(root, "a/b"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Family != "fam" || got.LicenseSPDX != "MIT" || got.FetchedAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("meta: %+v", got)
	}
	if b, err := os.ReadFile(SidecarReadmePath(root, "a/b")); err != nil || string(b) != "# b\n" {
		t.Fatalf("readme: %q %v", b, err)
	}
	if _, err := os.Stat(SidecarReadmePath(root, "c/d")); err != nil {
		t.Fatalf("expected empty readme restored: %v", err)
	}
	all, err := LoadSidecars(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(all["fam"]) != 2 {
		t.Fatalf("loaded sidecars: %+v", all)
	}
}
