package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"addons-archive/internal/core"

	_ "modernc.org/sqlite"
)

func setupPanelRoot(t *testing.T) string {
	root := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(root, "archive.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
CREATE TABLE repos(id INTEGER PRIMARY KEY, name TEXT, family TEXT, first_seen TEXT, last_ok TEXT,
  last_fail TEXT, fails INTEGER DEFAULT 0, reason TEXT);
CREATE TABLE last_run(finished TEXT, git_failures TEXT);
INSERT INTO repos(id,name,family,first_seen,last_ok,fails) VALUES(1,'Owner/Repo','fam1','2026-01-01','2026-01-02',0);
INSERT INTO repos(id,name,family,first_seen,last_ok,fails) VALUES(2,'Other/Repo','fam2','2026-01-01','2026-01-02',0);
INSERT INTO last_run VALUES('2026-01-02T00:00:00Z','');
`)
	if err != nil {
		t.Fatal(err)
	}
	writeSidecar := func(meta core.SidecarMeta, readme string) {
		if err := core.WriteSidecarMeta(core.SidecarMetaPath(root, meta.Name), meta); err != nil {
			t.Fatal(err)
		}
		if readme != "" {
			p := core.SidecarReadmePath(root, meta.Name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(readme), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeSidecar(core.SidecarMeta{
		RepoID: 1, Name: "Owner/Repo", Family: "fam1", URL: "https://github.com/Owner/Repo",
		LicenseSPDX: "MIT", Description: "Cool addon", Authors: []string{"Alice"},
		Features:  core.FeatureNames{Modules: []string{"KillAura"}, Commands: []string{"bind"}, HudElements: []string{"ArrayList"}},
		FetchedAt: "t",
	}, "# Repo README\n")
	writeSidecar(core.SidecarMeta{
		RepoID: 2, Name: "Other/Repo", Family: "fam2", URL: "https://github.com/Other/Repo",
		LicenseSPDX: "NOASSERTION", Description: "Restricted", FetchedAt: "t",
	}, "")
	return root
}

func TestPanelSearchAndDetail(t *testing.T) {
	root := setupPanelRoot(t)
	out := render(root, "", "killaura")
	if !strings.Contains(out, "Search results (1)") || !strings.Contains(out, "fam1") {
		t.Fatalf("search missing fam1: %s", out)
	}
	for _, q := range []string{"alice", "arraylist", "bind", "cool addon", "mit"} {
		out := render(root, "", q)
		if !strings.Contains(out, "fam1") {
			t.Errorf("search %q did not find fam1", q)
		}
	}
	detail := renderDetail(root, "fam1", "")
	for _, want := range []string{"Owner/Repo", "KillAura", "ArrayList", "bind", "Zenodo eligible", "Repo README"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail missing %q", want)
		}
	}
	held := renderDetail(root, "fam2", "")
	if !strings.Contains(held, "needs review / not published to Zenodo") {
		t.Fatalf("held detail missing warning: %s", held)
	}
}
