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

func TestMigrateAddsMetadataColumns(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "archive.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`PRAGMA table_info(repos)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		have[name] = true
	}
	for _, c := range []string{"license", "license_name", "description", "authors_json", "mc_version", "features_json", "readme_fetched_at"} {
		if !have[c] {
			t.Errorf("missing column %s", c)
		}
	}
	// idempotent
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
}

func TestFetchCreatesMissingFamilyRepo(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := core.Git(src, nil, "init", "--quiet"); err != nil {
		t.Fatal(err)
	}
	if _, err := core.Git(src, nil, "config", "user.email", "t@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := core.Git(src, nil, "config", "user.name", "t"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := core.Git(src, nil, "add", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := core.Git(src, nil, "commit", "--quiet", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	families := filepath.Join(dir, "families")
	if err := os.MkdirAll(families, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fetch(families, "famhash", src, 42); err != nil {
		t.Fatal(err)
	}
	refs, err := core.Git(filepath.Join(families, "famhash.git"), nil, "for-each-ref", "--format=%(refname)", "refs/live/42")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(refs, "refs/live/42/heads/") {
		t.Fatalf("expected live ref, got %q", refs)
	}
}

func TestSyncSidecarNoReadmeStable(t *testing.T) {
	root := t.TempDir()
	meta := core.SidecarMeta{
		RepoID:      1,
		Name:        "a/b",
		URL:         "https://github.com/a/b",
		LicenseSPDX: "MIT",
		NoReadme:    true,
		FetchedAt:   "2026-01-01T00:00:00Z",
	}
	if err := core.WriteSidecarMeta(core.SidecarMetaPath(root, "a/b"), meta); err != nil {
		t.Fatal(err)
	}
	// Repo metadata from GitHub has NoReadme=false (it is set by the readme fetch).
	fresh := meta
	fresh.NoReadme = false
	fresh.FetchedAt = ""
	ts, err := syncSidecar(root, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if ts != meta.FetchedAt {
		t.Fatalf("expected returned timestamp %q, got %q", meta.FetchedAt, ts)
	}
	after, err := core.ReadSidecarMeta(core.SidecarMetaPath(root, "a/b"))
	if err != nil {
		t.Fatal(err)
	}
	if !after.NoReadme {
		t.Fatal("NoReadme should be preserved")
	}
	if after.FetchedAt != meta.FetchedAt {
		t.Fatalf("expected fetched_at unchanged, got %q", after.FetchedAt)
	}
}
