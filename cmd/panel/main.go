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
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const port = "127.0.0.1:8787"
const missingAfter = 3

func main() {
	root := "data"
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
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
		fmt.Fprint(w, render(h.root, r.URL.Query().Get("msg")))
	case r.Method == "POST" && r.URL.Path == "/run":
		if !sameOrigin(r) {
			http.Error(w, "forbidden", 403)
			return
		}
		startRun()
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

func startRun() {
	here, _ := os.Executable()
	_ = here
	// prefer run.sh if present, else archive go binary; simple: run archive binary
	logf, _ := os.OpenFile("archive.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if logf == nil {
		return
	}
	cmd := exec.Command("bash", "-c", "./run.sh")
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.Start()
}
func startRestore(root, family string) {
	logf, _ := os.OpenFile("archive.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if logf == nil {
		return
	}
	self, _ := os.Executable()
	cmd := exec.Command(self, "-restore", family) // not used; fall back to restore binary
	_ = cmd
	// use restore binary next to panel or in PATH
	c := exec.Command("sh", "-c", "DATA_ROOT="+shellQuote(root)+" ./restore-go "+shellQuote(family)+" || DATA_ROOT="+shellQuote(root)+" python3 restore_family.py "+shellQuote(family))
	c.Stdout = logf
	c.Stderr = logf
	c.Start()
}
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

type row struct{ a, b, c, d, e string }

func render(root, msg string) string {
	db, err := sql.Open("sqlite", filepath.Join(root, "archive.db"))
	var lastRun, lastFail string
	var total int
	var missing []row
	var families []row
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
		rf, e := db.Query(`SELECT COALESCE(family,''), name FROM repos WHERE family IS NOT NULL AND family!='' ORDER BY family`)
		if e == nil {
			for rf.Next() {
				var r row
				rf.Scan(&r.a, &r.b)
				families = append(families, r)
			}
			rf.Close()
		}
	}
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
			status = "Last finished run: " + html.EscapeString(lastRun)
		}
	}
	_ = status
	failCount := 0
	for _, l := range strings.Split(strings.TrimSpace(lastFail), "\n") {
		if strings.TrimSpace(l) != "" {
			failCount++
		}
	}
	notice := ""
	if msg != "" {
		notice = `<p class="notice">` + html.EscapeString(msg) + `</p>`
	}

	var b strings.Builder
	b.WriteString(`<!doctype html><meta charset=utf-8><meta name=viewport content='width=device-width'>`)
	b.WriteString(`<title>Addon archive</title><style>
body{font:16px system-ui;max-width:72rem;margin:auto;padding:1rem;color-scheme:light dark}
table{border-collapse:collapse;width:100%}td,th{border-bottom:1px solid #8884;padding:.4rem;text-align:left;overflow-wrap:anywhere}
.cards{display:flex;gap:.75rem;flex-wrap:wrap;margin:.75rem 0}.card{border:1px solid #8884;border-radius:8px;padding:.6rem .9rem;min-width:8rem}
.card b{display:block;font-size:1.3rem}
.pill{display:inline-block;padding:.15rem .55rem;border-radius:999px;font-size:.85rem}
.green{background:#1a73;}.red{background:#c333;}.gray{background:#8883}
.notice{padding:.5rem .75rem;border:1px solid #8884;border-radius:6px}
button{cursor:pointer}
</style>`)
	b.WriteString(`<h1>Addon archive</h1>`)
	b.WriteString(`<p><span class="pill green">Online</span> ` + badge + ` <span style="color:#888">` + html.EscapeString(status) + `</span></p>`)
	b.WriteString(notice)
	fmt.Fprintf(&b, `<div class="cards"><div class="card"><b>%d</b>Tracked</div><div class="card"><b>%d</b>Missing</div><div class="card"><b>%d</b>Git failures (last run)</div><div class="card"><b>%d</b>Families</div></div>`, total, len(missing), failCount, len(families))
	b.WriteString(`<form method=post action=/run><button>Run now</button></form>`)
	fmt.Fprintf(&b, `<h2>Missing (%d)</h2>`, len(missing))
	b.WriteString(table([]string{"Repo", "Reason", "Last saved", "Family", "ID"}, missing))
	fmt.Fprintf(&b, `<h2>Git failures, last run (%d)</h2>`, failCount)
	// failures
	failRows := []row{}
	for _, l := range strings.Split(lastFail, "\n") {
		l = strings.TrimSpace(l)
		if l != "" {
			failRows = append(failRows, row{a: l})
		}
	}
	b.WriteString(table([]string{"Repo"}, failRows))
	fmt.Fprintf(&b, `<h2>Families (%d)</h2>`, len(families))
	if len(families) == 0 {
		b.WriteString("<p>None.</p>")
	} else {
		b.WriteString("<table><tr><th>Family</th><th>Repo</th><th>Local</th><th>Action</th></tr>")
		for _, fr := range families {
			localExists := "no"
			if _, err := os.Stat(filepath.Join(root, "families", fr.a+".git")); err == nil {
				localExists = "yes"
			}
			if _, err := os.Stat(filepath.Join(root, "families", fr.a)); err == nil {
				localExists = "yes"
			}
			b.WriteString("<tr><td>" + html.EscapeString(fr.a) + "</td><td>" + html.EscapeString(fr.b) + "</td><td>" + localExists + "</td><td>")
			b.WriteString(`<form method=post action=/restore style="margin:0"><input type=hidden name=family value="` + html.EscapeString(fr.a) + `"><button>Restore</button></form>`)
			b.WriteString("</td></tr>")
		}
		b.WriteString("</table>")
	}
	b.WriteString(`<p style="color:#888">Restore downloads the family tarball from Zenodo. Next scheduled run: 04:00 UTC (cron).</p>`)
	return b.String()
}

func table(heads []string, rows []row) string {
	if len(rows) == 0 {
		return "<p>None.</p>"
	}
	var b strings.Builder
	b.WriteString("<table><tr>")
	for _, h := range heads {
		b.WriteString("<th>" + html.EscapeString(h) + "</th>")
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
			b.WriteString("<td>" + html.EscapeString(v) + "</td>")
		}
		b.WriteString("</tr>")
	}
	b.WriteString("</table>")
	return b.String()
}
