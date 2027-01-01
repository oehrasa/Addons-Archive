package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"addons-archive/internal/core"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS repos(
  id INTEGER PRIMARY KEY, name TEXT, family TEXT, first_seen TEXT, last_ok TEXT,
  last_fail TEXT, fails INTEGER DEFAULT 0, reason TEXT);
CREATE TABLE IF NOT EXISTS roots(root TEXT PRIMARY KEY, family TEXT);
CREATE TABLE IF NOT EXISTS last_run(finished TEXT, git_failures TEXT);
`

func main() {
	limit := 0
	var root string
	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		if args[i] == "--limit" && i+1 < len(args) {
			i++
			fmt.Sscanf(args[i], "%d", &limit)
		} else if strings.HasPrefix(args[i], "--limit=") {
			fmt.Sscanf(strings.TrimPrefix(args[i], "--limit="), "%d", &limit)
		} else if !strings.HasPrefix(args[i], "-") && root == "" {
			root = args[i]
		}
	}
	if root == "" {
		fmt.Fprintln(os.Stderr, "usage: archive <root> [--limit N]")
		os.Exit(1)
	}
	if core.Token() == "" && limit == 0 {
		fmt.Fprintln(os.Stderr, "Set GITHUB_TOKEN (without it GitHub allows 60 requests per hour)")
		os.Exit(1)
	}
	if err := run(root, limit); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type job struct {
	rid    int64
	full   string
	url    string
	family string // empty means addNew
	meta   core.SidecarMeta
}

func migrate(db *sql.DB) error {
	cols := []struct{ name, def string }{
		{"license", "TEXT"},
		{"license_name", "TEXT"},
		{"description", "TEXT"},
		{"authors_json", "TEXT"},
		{"mc_version", "TEXT"},
		{"features_json", "TEXT"},
		{"readme_fetched_at", "TEXT"},
	}
	have := map[string]bool{}
	rows, err := db.Query(`PRAGMA table_info(repos)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		have[name] = true
	}
	rows.Close()
	for _, c := range cols {
		if !have[c.name] {
			if _, err := db.Exec(`ALTER TABLE repos ADD COLUMN ` + c.name + ` ` + c.def); err != nil {
				return err
			}
		}
	}
	return nil
}

func metaFromInfo(name string, info map[string]any) core.SidecarMeta {
	full, _ := info["full_name"].(string)
	if full == "" {
		full = name
	}
	rid, _ := info["id"].(float64)
	desc, _ := info["description"].(string)
	url, _ := info["html_url"].(string)
	if url == "" {
		url = "https://github.com/" + full
	}
	spdx, licName := "", ""
	if lic, ok := info["license"].(map[string]any); ok && lic != nil {
		spdx, _ = lic["spdx_id"].(string)
		licName, _ = lic["name"].(string)
	}
	return core.SidecarMeta{
		RepoID:      int64(rid),
		Name:        full,
		URL:         url,
		LicenseSPDX: spdx,
		LicenseName: licName,
		Description: desc,
	}
}

// syncSidecar updates the repo sidecar (meta.json + README.md) when needed and
// returns the sidecar's fetched_at timestamp to store in the DB.
func syncSidecar(root string, meta core.SidecarMeta) (string, error) {
	dir, err := core.SidecarDir(root, meta.Name)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	metaPath := core.SidecarMetaPath(root, meta.Name)
	readmePath := core.SidecarReadmePath(root, meta.Name)
	old, oldErr := core.ReadSidecarMeta(metaPath)
	if oldErr == nil {
		// NoReadme is derived from the readme fetch below, not from repo
		// metadata; preserve it so no-readme repos do not look changed forever.
		meta.NoReadme = old.NoReadme
	}
	metaChanged := oldErr != nil || !core.SidecarMetaEqual(old, meta)
	readmeExists := false
	if st, err := os.Stat(readmePath); err == nil && st.Size() > 0 {
		readmeExists = true
	}
	if !metaChanged && (readmeExists || (oldErr == nil && old.NoReadme)) {
		if oldErr == nil {
			return old.FetchedAt, nil
		}
		return "", nil
	}
	fetched := false
	if !readmeExists || metaChanged {
		data, rerr := core.FetchReadme(meta.Name)
		if rerr == nil && len(data) > 0 {
			if err := os.WriteFile(readmePath, data, 0o644); err != nil {
				return "", err
			}
			meta.NoReadme = false
			fetched = true
		} else if errors.Is(rerr, core.ErrNoReadme) || (rerr == nil && len(data) == 0) {
			os.Remove(readmePath)
			meta.NoReadme = true
			fetched = true
		} else {
			fmt.Printf("readme failed %s: %v\n", meta.Name, rerr)
		}
	}
	if metaChanged || fetched {
		meta.FetchedAt = time.Now().UTC().Format(time.RFC3339)
		if err := core.WriteSidecarMeta(metaPath, meta); err != nil {
			return "", err
		}
	}
	return meta.FetchedAt, nil
}

func run(root string, limit int) error {
	root, _ = filepath.Abs(root)
	families := filepath.Join(root, "families")
	if err := os.MkdirAll(families, 0o755); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "archive.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	if err := migrate(db); err != nil {
		return err
	}

	catalog, err := core.ReadCatalogEntries()
	if err != nil {
		return err
	}
	if limit > 0 && limit < len(catalog) {
		catalog = catalog[:limit]
	}
	catalogByRepo := core.CatalogByRepo(catalog)

	known := map[string]int64{}
	rows, err := db.Query(`SELECT name, id FROM repos WHERE reason IS NOT ?`, core.Reused)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		var id int64
		rows.Scan(&n, &id)
		known[n] = id
	}
	rows.Close()

	names := make([]string, 0, len(known)+len(catalog))
	seen := map[string]bool{}
	for n := range known {
		if !seen[n] {
			names = append(names, n)
			seen[n] = true
		}
	}
	for _, e := range catalog {
		n := e.RepoFullName()
		if n != "" && !seen[n] {
			names = append(names, n)
			seen[n] = true
		}
	}

	done := map[int64]bool{}
	var jobs []job

	// phase 1: lookups/decisions sequential (rate-limit safe)
	for _, name := range names {
		info, gone, err := core.Lookup(name)
		if err != nil {
			return err
		} // 401
		oldID, hasOld := known[name]
		if info == nil {
			if gone != "" && hasOld && !done[oldID] {
				fail(db, oldID, gone)
			} else if !hasOld {
				fmt.Printf("skip %s: %s\n", name, or(gone, "lookup failed"))
			}
			continue
		}
		if fork, _ := info["fork"].(bool); fork {
			if !core.ForkHasUniqueCommits(info, core.ForkAheadMin) {
				fmt.Printf("skip fork (no unique commits): %v\n", info["full_name"])
				continue
			}
		}
		rid := int64(info["id"].(float64))
		full := info["full_name"].(string)
		if hasOld && oldID != rid {
			markReused(db, oldID)
		}
		if done[rid] {
			continue
		}
		done[rid] = true
		db.Exec(`INSERT OR IGNORE INTO repos(id, name, first_seen) VALUES(?,?,?)`, rid, full, core.Today())
		db.Exec(`UPDATE repos SET name=?, fails=0, last_fail=NULL, reason=NULL WHERE id=?`, full, rid)
		var family sql.NullString
		db.QueryRow(`SELECT family FROM repos WHERE id=?`, rid).Scan(&family)
		url, _ := info["clone_url"].(string)
		if url == "" {
			url = "https://github.com/" + full + ".git"
		}
		meta := metaFromInfo(full, info)
		entries := catalogByRepo[strings.ToLower(full)]
		if strings.ToLower(name) != strings.ToLower(full) {
			entries = append(entries, catalogByRepo[strings.ToLower(name)]...)
		}
		meta = core.MergeCatalogMeta(meta, entries)
		jobs = append(jobs, job{rid: rid, full: full, url: url, family: family.String, meta: meta})
	}

	// phase 2: fetch/clone in parallel (bounded)
	var mu sync.Mutex
	var fl core.FamilyLocker
	var gitFailures []string
	workers := 4
	if len(jobs) < workers {
		workers = len(jobs)
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for _, j := range jobs {
		j := j
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			var ferr error
			fam := j.family
			if fam != "" {
				unlock := fl.Lock(fam)
				ferr = fetch(families, fam, j.url, j.rid)
				unlock()
			} else {
				fam, ferr = addNew(db, families, j.url, j.rid, &mu, &fl)
			}
			meta := j.meta
			if fam != "" {
				meta.Family = core.FamilyKey(fam)
			}
			authorsJSON, _ := json.Marshal(meta.Authors)
			featuresJSON, _ := json.Marshal(meta.Features)
			sidecarTS := ""
			if fam != "" {
				if ts, serr := syncSidecar(root, meta); serr != nil {
					fmt.Printf("sidecar failed %s: %v\n", j.full, serr)
				} else {
					sidecarTS = ts
				}
			}
			var tsArg any
			if sidecarTS != "" {
				tsArg = sidecarTS
			}
			mu.Lock()
			if ferr != nil {
				gitFailures = append(gitFailures, j.full)
				fmt.Printf("git failed %s: %s\n", j.full, ferr)
			} else if fam != "" {
				db.Exec(`UPDATE repos SET family=?, last_ok=?, fails=0, last_fail=NULL, reason=NULL WHERE id=?`, fam, core.Today(), j.rid)
				fmt.Printf("ok %s\n", j.full)
			}
			if fam != "" {
				db.Exec(`UPDATE repos SET license=?, license_name=?, description=?, authors_json=?, mc_version=?, features_json=?, readme_fetched_at=COALESCE(?, readme_fetched_at) WHERE id=?`,
					meta.LicenseSPDX, meta.LicenseName, meta.Description, string(authorsJSON), meta.MCVersion, string(featuresJSON), tsArg, j.rid)
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	report(db, filepath.Join(root, "missing.md"), gitFailures)
	saveRun(db, gitFailures)
	return nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func pin(repoDir string, rid int64) error {
	out, err := core.Git(repoDir, nil, "for-each-ref", "--format=%(objectname)", fmt.Sprintf("refs/live/%d", rid))
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	seen := map[string]bool{}
	for _, sha := range strings.Fields(out) {
		if sha == "" || seen[sha] {
			continue
		}
		seen[sha] = true
		fmt.Fprintf(&buf, "update refs/keep/%s %s\n", sha, sha)
	}
	if buf.Len() > 0 {
		_, err = core.Git(repoDir, buf.Bytes(), "update-ref", "--stdin")
	}
	return err
}

func ensureBareRepo(repoDir string) error {
	if st, err := os.Stat(repoDir); err == nil && st.IsDir() {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(repoDir), 0o755); err != nil {
		return err
	}
	_, err := core.Git("", nil, "init", "--quiet", "--bare", repoDir)
	return err
}

func fetch(families, family, url string, rid int64) error {
	repoDir := filepath.Join(families, family+".git")
	if err := ensureBareRepo(repoDir); err != nil {
		return err
	}
	if err := pin(repoDir, rid); err != nil {
		return err
	}
	_, err := core.Git(repoDir, nil, "fetch", "--quiet", "--prune", "--no-tags", url,
		fmt.Sprintf("+refs/heads/*:refs/live/%d/heads/*", rid),
		fmt.Sprintf("+refs/tags/*:refs/live/%d/tags/*", rid))
	if err != nil {
		return err
	}
	return pin(repoDir, rid)
}

func addNew(db *sql.DB, families, url string, rid int64, mu *sync.Mutex, fl *core.FamilyLocker) (string, error) {
	tmp, err := os.MkdirTemp(filepath.Dir(families), "clone-")
	if err != nil {
		return "", err
	}
	tmp, _ = filepath.Abs(tmp)
	defer os.RemoveAll(tmp)
	if _, err := core.Git("", nil, "clone", "--quiet", "--bare", url, tmp); err != nil {
		return "", err
	}
	out, err := core.Git(tmp, nil, "rev-list", "--max-parents=0", "--all")
	if err != nil {
		return "", err
	}
	roots := core.SortedLines(out)
	if len(roots) == 0 {
		return "", nil
	}
	family := roots[0]
	mu.Lock()
	for _, r := range roots {
		var f string
		if err := db.QueryRow(`SELECT family FROM roots WHERE root=?`, r).Scan(&f); err == nil {
			family = f
			break
		}
	}
	mu.Unlock()

	unlock := fl.Lock(family)
	defer unlock()
	repoDir := filepath.Join(families, family+".git")
	if _, err := os.Stat(repoDir); os.IsNotExist(err) {
		if _, err := core.Git("", nil, "init", "--quiet", "--bare", repoDir); err != nil {
			return "", err
		}
	}
	if err := fetch(families, family, tmp, rid); err != nil {
		return "", err
	}
	mu.Lock()
	for _, r := range roots {
		db.Exec(`INSERT OR IGNORE INTO roots VALUES(?,?)`, r, family)
	}
	mu.Unlock()
	return family, nil
}

func markReused(db *sql.DB, rid int64) {
	db.Exec(`UPDATE repos SET fails=?, reason=? WHERE id=?`, core.MissingAfter, core.Reused, rid)
}

func fail(db *sql.DB, rid int64, reason string) {
	today := core.Today()
	db.Exec(`UPDATE repos SET fails=fails+1, last_fail=?, reason=? WHERE id=? AND last_fail IS NOT ?`, today, reason, rid, today)
}

func report(db *sql.DB, path string, gitFailures []string) {
	rows, err := db.Query(`SELECT name, reason, last_ok, family, id FROM repos WHERE fails>=? ORDER BY name`, core.MissingAfter)
	if err != nil {
		return
	}
	defer rows.Close()
	lines := []string{"# Missing repositories", "", "| Repo | Reason | Last seen | Family | ID |", "|---|---|---|---|---|"}
	for rows.Next() {
		var name, reason string
		var lastOK, family sql.NullString
		var id int64
		rows.Scan(&name, &reason, &lastOK, &family, &id)
		lo := lastOK.String
		if lo == "" {
			lo = "never"
		}
		f := family.String
		if f == "" {
			f = "-"
		}
		if len(f) > 12 {
			f = f[:12]
		}
		lines = append(lines, fmt.Sprintf("| %s | %s | %s | %s | %d |", name, reason, lo, f, id))
	}
	if len(gitFailures) > 0 {
		lines = append(lines, "", fmt.Sprintf("## Git failures (last run: %d)", len(gitFailures)), "", "| Repo |", "|---|")
		for _, name := range gitFailures {
			name = strings.ReplaceAll(strings.ReplaceAll(name, "|", "/"), "\n", " ")
			lines = append(lines, "| "+name+" |")
		}
	}
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func saveRun(db *sql.DB, gitFailures []string) {
	finished := time.Now().UTC().Format(time.RFC3339)
	db.Exec(`DELETE FROM last_run`)
	db.Exec(`INSERT INTO last_run VALUES(?,?)`, finished, strings.Join(gitFailures, "\n"))
}
