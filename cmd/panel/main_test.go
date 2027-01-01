package main

import (
	"database/sql"
	"net/http/httptest"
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
	if err := os.WriteFile(filepath.Join(root, "zenodo-state.json"), []byte(`{"families":{"fam1.git":12345},"meta":999}`), 0o644); err != nil {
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
		FetchedAt: "2026-01-02T00:00:00Z",
	}, "# Repo README\n")
	writeSidecar(core.SidecarMeta{
		RepoID: 2, Name: "Other/Repo", Family: "fam2", URL: "https://github.com/Other/Repo",
		LicenseSPDX: "NOASSERTION", Description: "Restricted", NoReadme: true, FetchedAt: "2026-01-02T00:00:00Z",
	}, "")
	return root
}

func TestPanelSearchAndDetail(t *testing.T) {
	root := setupPanelRoot(t)
	out := render(root, "", "killaura", "")
	if !strings.Contains(out, "Search results (1)") || !strings.Contains(out, "fam1") {
		t.Fatalf("search missing fam1: %s", out)
	}
	for _, q := range []string{"alice", "arraylist", "bind", "cool addon", "mit", "owner/repo"} {
		out := render(root, "", q, "")
		if !strings.Contains(out, "fam1") {
			t.Errorf("search %q did not find fam1", q)
		}
	}
	detail := renderDetail(root, "fam1", "")
	for _, want := range []string{"Owner/Repo", "KillAura", "ArrayList", "bind", "Zenodo eligible", "published", "Repo README", "https://zenodo.org/records/12345", "record 12345", "fetched 2026-01-02T00:00:00Z", "https://github.com/Owner/Repo"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail missing %q", want)
		}
	}
	held := renderDetail(root, "fam2", "")
	for _, want := range []string{"needs review / not published to Zenodo", "no README", "No README archived.", "NOASSERTION"} {
		if !strings.Contains(held, want) {
			t.Errorf("held detail missing %q", want)
		}
	}
	if strings.Contains(held, "Zenodo record:") {
		t.Error("held detail should not show a Zenodo record link")
	}
}

func TestPanelStatusFilters(t *testing.T) {
	root := setupPanelRoot(t)
	pub := render(root, "", "", "published")
	if !strings.Contains(pub, "Owner/Repo") || strings.Contains(pub, "Other/Repo") {
		t.Error("published filter should show only fam1")
	}
	held := render(root, "", "", "held")
	if !strings.Contains(held, "Other/Repo") || strings.Contains(held, "Owner/Repo") {
		t.Error("held filter should show only fam2")
	}
	none := render(root, "", "killaura", "held")
	if !strings.Contains(none, "Search results (0)") {
		t.Error("search combined with held filter should yield 0")
	}
}

func TestPanelEscapesAndFiltersUnsafeURLs(t *testing.T) {
	if got := safeURL("javascript:alert(1)"); got != "#" {
		t.Fatalf("expected # for unsafe url, got %q", got)
	}
	if got := safeURL("https://example.com/x"); got != "https://example.com/x" {
		t.Fatalf("expected https url kept, got %q", got)
	}
	if got := esc(`<script>`); strings.Contains(got, "<script>") {
		t.Fatalf("html not escaped: %q", got)
	}
	root := setupPanelRoot(t)
	db, err := sql.Open("sqlite", filepath.Join(root, "archive.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO repos(id,name,family,first_seen,last_ok,fails) VALUES(3,'Evil/<script>alert(1)</script>','fam3','2026-01-01','2026-01-02',0)`); err != nil {
		t.Fatal(err)
	}
	out := render(root, "", "evil", "")
	if strings.Contains(out, "<script>alert(1)</script>") {
		t.Fatal("repo name was not escaped in render")
	}
}

func TestPanelHandlerLocalOnly(t *testing.T) {
	root := setupPanelRoot(t)
	h := &handler{root: root}
	req := httptest.NewRequest("GET", "http://127.0.0.1:8787/", nil)
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Addon archive") {
		t.Fatalf("expected 200 page, got %d", rec.Code)
	}
	req = httptest.NewRequest("GET", "http://evil.example/", nil)
	req.Host = "evil.example"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("expected 403 for non-local host, got %d", rec.Code)
	}
	req = httptest.NewRequest("POST", "http://127.0.0.1:8787/run", nil)
	req.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("expected 403 for missing Origin, got %d", rec.Code)
	}
}
