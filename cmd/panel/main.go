package main

import (
	"database/sql"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"addons-archive/internal/core"
	_ "modernc.org/sqlite"
)

const port = "127.0.0.1:8787"
const missingAfter = 3

func main() {
	root := "data"
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	root, _ = filepath.Abs(root)
	h := &handler{root: root}
	fmt.Println("panel listening on http://" + port)
	if err := http.ListenAndServe(port, h); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type handler struct{ root string }

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !local(r) {
		http.Error(w, "forbidden", 403)
		return
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		q := r.URL.Query().Get("q")
		family := r.URL.Query().Get("family")
		msg := r.URL.Query().Get("msg")
		if family != "" {
			fmt.Fprint(w, renderDetail(h.root, family, msg))
		} else {
			fmt.Fprint(w, render(h.root, msg, q))
		}
	case r.Method == "POST" && r.URL.Path == "/run":
		if !sameOrigin(r) {
			http.Error(w, "forbidden", 403)
			return
		}
		startRun(h.root)
		http.Redirect(w, r, "/?msg="+url.QueryEscape("Run started"), 303)
	case r.Method == "POST" && r.URL.Path == "/restore":
		if !sameOrigin(r) {
			http.Error(w, "forbidden", 403)
			return
		}
		r.ParseForm()
		fam := r.Form.Get("family")
		if validFamily(fam) {
			startRestore(h.root, fam)
		}
		http.Redirect(w, r, "/?msg="+url.QueryEscape("Restore started for "+fam), 303)
	default:
		http.NotFound(w, r)
	}
}

func local(r *http.Request) bool {
	host := r.Host
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	return host == "127.0.0.1" || host == "localhost"
}
func sameOrigin(r *http.Request) bool {
	return local(r) && r.Header.Get("Origin") == "http://"+r.Host
}
func validFamily(f string) bool {
	if f == "" || strings.Contains(f, "/") || strings.Contains(f, "\\") || f == "." || f == ".." {
		return false
	}
	return true
}

func exePath(name string) string {
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return name
}
func startRun(root string) {
	logf, _ := os.OpenFile("archive.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if logf == nil {
		return
	}
	cmd := exec.Command(exePath("archive"), root)
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.Start()
}
func startRestore(root, family string) {
	logf, _ := os.OpenFile("archive.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if logf == nil {
		return
	}
	cmd := exec.Command(exePath("restore"), family)
	cmd.Env = append(os.Environ(), "DATA_ROOT="+root)
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.Start()
}

type row struct{ a, b, c, d, e string }

type repoRow struct {
	name   string
	family string
	lastOK string
	reason string
	fails  int
	id     int64
}

func loadRepos(root string) []repoRow {
	db, err := sql.Open("sqlite", filepath.Join(root, "archive.db"))
	if err != nil {
		return nil
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name, COALESCE(family,''), COALESCE(last_ok,''), COALESCE(fails,0), COALESCE(reason,''), id FROM repos ORDER BY name`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []repoRow
	for rows.Next() {
		var r repoRow
		if rows.Scan(&r.name, &r.family, &r.lastOK, &r.fails, &r.reason, &r.id) == nil {
			out = append(out, r)
		}
	}
	return out
}

func esc(s string) string { return html.EscapeString(s) }

func safeURL(u string) string {
	u = strings.TrimSpace(u)
	if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
		return u
	}
	return "#"
}

func familyHref(family string) string {
	return "/?family=" + url.QueryEscape(family)
}

func familyBadge(sidecars []core.SidecarMeta) string {
	if len(sidecars) == 0 {
		return `<span class="pill gray">no metadata</span>`
	}
	if ok, _ := core.FamilyPublishEligible(sidecars); ok {
		return `<span class="pill green">Zenodo eligible</span>`
	}
	return `<span class="pill red">needs review / not published to Zenodo</span>`
}

func licenseBadge(spdx string) string {
	if ok, _ := core.ClassifyLicense(spdx); ok {
		return `<span class="pill green">` + esc(spdx) + `</span>`
	}
	label := strings.TrimSpace(spdx)
	if label == "" {
		label = "unknown"
	}
	return `<span class="pill red">` + esc(label) + `</span>`
}

func sidecarMatches(sc core.SidecarMeta, q string) bool {
	if q == "" {
		return false
	}
	fields := []string{sc.Name, sc.URL, sc.LicenseSPDX, sc.LicenseName, sc.Description, sc.MCVersion}
	fields = append(fields, sc.Authors...)
	fields = append(fields, sc.AddonNames...)
	fields = append(fields, sc.Features.Modules...)
	fields = append(fields, sc.Features.Commands...)
	fields = append(fields, sc.Features.HudElements...)
	for _, f := range fields {
		if f != "" && strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

func familyMatches(fam string, repos []repoRow, sidecars []core.SidecarMeta, q string) bool {
	if q == "" {
		return true
	}
	if strings.Contains(strings.ToLower(fam), q) {
		return true
	}
	for _, r := range repos {
		if strings.Contains(strings.ToLower(r.name), q) || strings.Contains(strings.ToLower(r.family), q) {
			return true
		}
	}
	for _, sc := range sidecars {
		if sidecarMatches(sc, q) {
			return true
		}
	}
	return false
}

const style = `<style>
body{font:16px system-ui;max-width:72rem;margin:auto;padding:1rem;color-scheme:light dark}
table{border-collapse:collapse;width:100%}td,th{border-bottom:1px solid #8884;padding:.4rem;text-align:left;overflow-wrap:anywhere;vertical-align:top}
.cards{display:flex;gap:.75rem;flex-wrap:wrap;margin:.75rem 0}.card{border:1px solid #8884;border-radius:8px;padding:.6rem .9rem;min-width:8rem}
.card b{display:block;font-size:1.3rem}
.pill{display:inline-block;padding:.15rem .55rem;border-radius:999px;font-size:.85rem}
.green{background:#1a73;}.red{background:#c333;}.gray{background:#8883}
.notice{padding:.5rem .75rem;border:1px solid #8884;border-radius:6px}
button{cursor:pointer}
input[type=search]{min-width:24rem;padding:.35rem .5rem}
pre.readme{white-space:pre-wrap;word-break:break-word;max-height:45rem;overflow:auto;border:1px solid #8884;border-radius:6px;padding:.75rem}
.iso{font-family:ui-monospace,monospace;font-size:.9rem}
.muted{color:#888}
</style>`

func pageHead(b *strings.Builder, title string) {
	b.WriteString(`<!doctype html><meta charset=utf-8><meta name=viewport content='width=device-width'>`)
	b.WriteString(`<title>` + esc(title) + `</title>`)
	b.WriteString(style)
}

func render(root, msg, q string) string {
	repos := loadRepos(root)
	allSidecars, _ := core.LoadSidecars(root)
	qLower := strings.ToLower(strings.TrimSpace(q))

	db, err := sql.Open("sqlite", filepath.Join(root, "archive.db"))
	var lastRun, lastFail string
	var total int
	var missing []row
	if err == nil {
		defer db.Close()
		db.QueryRow(`SELECT finished, git_failures FROM last_run`).Scan(&lastRun, &lastFail)
		db.QueryRow(`SELECT COUNT(*) FROM repos`).Scan(&total)
		rs, e := db.Query(`SELECT name, reason, COALESCE(last_ok,'never'), COALESCE(family,''), id FROM repos WHERE fails>=? ORDER BY name`, missingAfter)
		if e == nil {
			for rs.Next() {
				var r row
				var id int64
				rs.Scan(&r.a, &r.b, &r.c, &r.d, &id)
				r.e = fmt.Sprint(id)
				missing = append(missing, r)
			}
			rs.Close()
		}
	}

	familyRepos := map[string][]repoRow{}
	for _, r := range repos {
		if r.family == "" {
			continue
		}
		k := core.FamilyKey(r.family)
		familyRepos[k] = append(familyRepos[k], r)
	}
	familyKeys := make([]string, 0, len(familyRepos))
	for k := range familyRepos {
		familyKeys = append(familyKeys, k)
	}
	sort.Strings(familyKeys)

	status := "No run yet"
	badge := `<span class="pill gray">No run yet</span>`
	if lastRun != "" {
		t, e := time.Parse(time.RFC3339, lastRun)
		if e == nil {
			status = "Last finished run: " + t.Format("2006-01-02 15:04") + " UTC"
			if time.Since(t) > 36*time.Hour {
				badge = `<span class="pill red">Overdue &gt;36h</span>`
			} else {
				badge = `<span class="pill green">OK</span>`
			}
		} else {
			status = "Last finished run: " + esc(lastRun)
		}
	}
	failCount := 0
	var failLines []string
	for _, l := range strings.Split(strings.TrimSpace(lastFail), "\n") {
		if strings.TrimSpace(l) != "" {
			failCount++
			failLines = append(failLines, strings.TrimSpace(l))
		}
	}

	var b strings.Builder
	pageHead(&b, "Addon archive")
	b.WriteString(`<h1>Addon archive</h1>`)
	b.WriteString(`<p><span class="pill green">Online</span> ` + badge + ` <span class="muted">` + esc(status) + `</span></p>`)
	if msg != "" {
		b.WriteString(`<p class="notice">` + esc(msg) + `</p>`)
	}
	fmt.Fprintf(&b, `<div class="cards"><div class="card"><b>%d</b>Tracked</div><div class="card"><b>%d</b>Missing</div><div class="card"><b>%d</b>Git failures (last run)</div><div class="card"><b>%d</b>Families</div></div>`, total, len(missing), failCount, len(familyKeys))
	b.WriteString(`<form method=post action=/run><button>Run now</button></form>`)
	b.WriteString(`<h2>Search</h2><form method=get action=/><input type=search name=q placeholder="family, repo, license, author, module, command, HUD…" value="` + esc(q) + `"><button>Search</button>`)
	if q != "" {
		b.WriteString(` <a href="/">clear</a>`)
	}
	b.WriteString(`</form>`)

	if qLower != "" {
		var matches []string
		for _, k := range familyKeys {
			if familyMatches(k, familyRepos[k], allSidecars[k], qLower) {
				matches = append(matches, k)
			}
		}
		fmt.Fprintf(&b, `<h2>Search results (%d)</h2>`, len(matches))
		if len(matches) == 0 {
			b.WriteString("<p>None.</p>")
		} else {
			b.WriteString(`<table><tr><th>Family</th><th>Repos</th><th>License / Zenodo</th></tr>`)
			for _, k := range matches {
				var names []string
				for _, r := range familyRepos[k] {
					names = append(names, r.name)
				}
				b.WriteString(`<tr><td class="iso"><a href="` + esc(familyHref(k)) + `">` + esc(k) + `</a></td><td>` + esc(strings.Join(names, ", ")) + `</td><td>` + familyBadge(allSidecars[k]) + `</td></tr>`)
			}
			b.WriteString(`</table>`)
		}
	}

	fmt.Fprintf(&b, `<h2>Missing (%d)</h2>`, len(missing))
	b.WriteString(table([]string{"Repo", "Reason", "Last saved", "Family", "ID"}, missing))
	fmt.Fprintf(&b, `<h2>Git failures, last run (%d)</h2>`, failCount)
	failRows := make([]row, 0, len(failLines))
	for _, l := range failLines {
		failRows = append(failRows, row{a: l})
	}
	b.WriteString(table([]string{"Repo"}, failRows))
	fmt.Fprintf(&b, `<h2>Families (%d)</h2>`, len(familyKeys))
	if len(familyKeys) == 0 {
		b.WriteString("<p>None.</p>")
	} else {
		b.WriteString("<table><tr><th>Family</th><th>Repos</th><th>License / Zenodo</th><th>Local</th><th>Action</th></tr>")
		for _, k := range familyKeys {
			localExists := "no"
			if _, err := os.Stat(filepath.Join(root, "families", k+".git")); err == nil {
				localExists = "yes"
			}
			if _, err := os.Stat(filepath.Join(root, "families", k)); err == nil {
				localExists = "yes"
			}
			var names []string
			for _, r := range familyRepos[k] {
				names = append(names, r.name)
			}
			b.WriteString(`<tr><td class="iso"><a href="` + esc(familyHref(k)) + `">` + esc(k) + `</a></td><td>` + esc(strings.Join(names, ", ")) + `</td><td>` + familyBadge(allSidecars[k]) + `</td><td>` + localExists + `</td><td>`)
			b.WriteString(`<form method=post action=/restore style="margin:0"><input type=hidden name=family value="` + esc(k) + `"><button>Restore</button></form>`)
			b.WriteString(`</td></tr>`)
		}
		b.WriteString("</table>")
	}
	b.WriteString(`<p class="muted">Restore downloads the family tarball from Zenodo. Next scheduled run: 04:00 UTC (cron).</p>`)
	return b.String()
}

func renderDetail(root, family, msg string) string {
	fam := core.FamilyKey(family)
	reposAll := loadRepos(root)
	var repos []repoRow
	for _, r := range reposAll {
		if core.FamilyKey(r.family) == fam {
			repos = append(repos, r)
		}
	}
	allSidecars, _ := core.LoadSidecars(root)
	sidecars := allSidecars[fam]

	var b strings.Builder
	pageHead(&b, "Family "+fam)
	b.WriteString(`<p><a href="/">← back</a></p>`)
	b.WriteString(`<h1>Family <span class="iso">` + esc(fam) + `</span></h1>`)
	if msg != "" {
		b.WriteString(`<p class="notice">` + esc(msg) + `</p>`)
	}
	b.WriteString(`<p>` + familyBadge(sidecars))
	if ok, reason := core.FamilyPublishEligible(sidecars); ok {
		b.WriteString(` <span class="muted">` + esc(reason) + `</span>`)
	} else {
		b.WriteString(` <span class="muted">` + esc(reason) + `</span>`)
	}
	b.WriteString(`</p>`)
	b.WriteString(`<form method=post action=/restore style="margin:.5rem 0"><input type=hidden name=family value="` + esc(fam) + `"><button>Restore</button></form>`)

	if len(repos) > 0 {
		b.WriteString(`<h2>Repos (DB)</h2><table><tr><th>Repo</th><th>Last OK</th><th>Fails</th><th>Reason</th><th>ID</th></tr>`)
		for _, r := range repos {
			lastOK := r.lastOK
			if lastOK == "" {
				lastOK = "never"
			}
			b.WriteString(`<tr><td>` + esc(r.name) + `</td><td>` + esc(lastOK) + `</td><td>` + fmt.Sprint(r.fails) + `</td><td>` + esc(r.reason) + `</td><td>` + fmt.Sprint(r.id) + `</td></tr>`)
		}
		b.WriteString(`</table>`)
	}

	b.WriteString(`<h2>Archived sidecars (` + fmt.Sprint(len(sidecars)) + `)</h2>`)
	if len(sidecars) == 0 {
		b.WriteString(`<p class="muted">No sidecar metadata for this family.</p>`)
	}
	for _, sc := range sidecars {
		b.WriteString(`<h3><a href="` + esc(safeURL(sc.URL)) + `">` + esc(sc.Name) + `</a></h3>`)
		b.WriteString(`<p>` + licenseBadge(sc.LicenseSPDX))
		if sc.LicenseName != "" && !strings.EqualFold(sc.LicenseName, sc.LicenseSPDX) {
			b.WriteString(` <span class="muted">` + esc(sc.LicenseName) + `</span>`)
		}
		if sc.MCVersion != "" {
			b.WriteString(` <span class="muted">· MC ` + esc(sc.MCVersion) + `</span>`)
		}
		b.WriteString(`</p>`)
		if len(sc.Authors) > 0 {
			b.WriteString(`<p><b>Authors:</b> ` + esc(strings.Join(sc.Authors, ", ")) + `</p>`)
		}
		if sc.Description != "" {
			b.WriteString(`<p>` + esc(sc.Description) + `</p>`)
		}
		if len(sc.AddonNames) > 0 {
			b.WriteString(`<p><b>Addons:</b> ` + esc(strings.Join(sc.AddonNames, ", ")) + `</p>`)
		}
		writeFeatureList := func(label string, vals []string) {
			if len(vals) == 0 {
				return
			}
			b.WriteString(`<p><b>` + label + `:</b> ` + esc(strings.Join(vals, ", ")) + `</p>`)
		}
		writeFeatureList("Modules", sc.Features.Modules)
		writeFeatureList("HUD", sc.Features.HudElements)
		writeFeatureList("Commands", sc.Features.Commands)
		readmePath := core.SidecarReadmePath(root, sc.Name)
		if bts, err := os.ReadFile(readmePath); err == nil {
			if len(bts) > 256<<10 {
				bts = bts[:256<<10]
			}
			b.WriteString(`<details><summary>README.md</summary><pre class="readme">` + esc(string(bts)) + `</pre></details>`)
		} else {
			b.WriteString(`<p class="muted">README not archived.</p>`)
		}
	}
	return b.String()
}

func table(heads []string, rows []row) string {
	if len(rows) == 0 {
		return "<p>None.</p>"
	}
	var b strings.Builder
	b.WriteString("<table><tr>")
	for _, h := range heads {
		b.WriteString("<th>" + esc(h) + "</th>")
	}
	b.WriteString("</tr>")
	for _, r := range rows {
		b.WriteString("<tr>")
		vals := []string{r.a, r.b, r.c, r.d, r.e}
		for i := 0; i < len(heads); i++ {
			v := "-"
			if i < len(vals) && vals[i] != "" {
				v = vals[i]
			}
			b.WriteString("<td>" + esc(v) + "</td>")
		}
		b.WriteString("</tr>")
	}
	b.WriteString("</table>")
	return b.String()
}
