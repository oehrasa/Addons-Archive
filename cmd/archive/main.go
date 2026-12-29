package main

import (
	"bytes"
	"database/sql"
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

	catalog, err := core.ReadCatalog()
	if err != nil {
		return err
	}
	if limit > 0 && limit < len(catalog) {
		catalog = catalog[:limit]
	}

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
	for _, n := range catalog {
		if !seen[n] {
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
		url := info["clone_url"].(string)
		jobs = append(jobs, job{rid: rid, full: full, url: url, family: family.String})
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
			mu.Lock()
			if ferr != nil {
				gitFailures = append(gitFailures, j.full)
				fmt.Printf("git failed %s: %s\n", j.full, ferr)
			} else if fam != "" {
				db.Exec(`UPDATE repos SET family=?, last_ok=? WHERE id=?`, fam, core.Today(), j.rid)
				fmt.Printf("ok %s\n", j.full)
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	report(db, filepath.Join(root, "missing.md"))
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

func fetch(families, family, url string, rid int64) error {
	repoDir := filepath.Join(families, family+".git")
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

func report(db *sql.DB, path string) {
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
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func saveRun(db *sql.DB, gitFailures []string) {
	finished := time.Now().UTC().Format(time.RFC3339)
	db.Exec(`DELETE FROM last_run`)
	db.Exec(`INSERT INTO last_run VALUES(?,?)`, finished, strings.Join(gitFailures, "\n"))
}
