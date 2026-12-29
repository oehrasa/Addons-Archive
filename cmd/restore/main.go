package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"addons-archive/internal/core"
	_ "modernc.org/sqlite"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: restore <family>")
		os.Exit(1)
	}
	family := os.Args[1]
	root := os.Getenv("DATA_ROOT")
	if root == "" {
		root = "data"
	}
	root, _ = filepath.Abs(root)
	if err := run(root, family); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(root, family string) error {
	if strings.Contains(family, "/") || strings.Contains(family, "\\") || family == "." || family == ".." {
		return fmt.Errorf("invalid family name")
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "archive.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	var name string
	// DB stores family without .git
	famDB := strings.TrimSuffix(family, ".git")
	if err := db.QueryRow(`SELECT name FROM repos WHERE family=?`, famDB).Scan(&name); err != nil {
		name = family
	}
	rec, err := findRecord(name)
	if err != nil {
		return err
	}
	files := recFiles(rec)
	tarName := family
	if !strings.HasSuffix(tarName, ".tar.gz") {
		tarName = family + ".tar.gz"
	}
	url := files[tarName]
	if url == "" {
		url = files[family]
	}
	if url == "" {
		return fmt.Errorf("file %s not found in record", tarName)
	}
	destDir := filepath.Join(root, "families")
	os.MkdirAll(destDir, 0o755)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", core.UserAgent)
	resp, err := core.UploadHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("http %d", resp.StatusCode)
	}
	tmp, err := os.CreateTemp("", "restore-*.tar.gz")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, resp.Body); err != nil {
		tmp.Close()
		return err
	}
	tmp.Close()
	return core.SafeExtract(tmp.Name(), destDir)
}
func findRecord(title string) (map[string]any, error) {
	q := url.QueryEscape(fmt.Sprintf(`title:"%s"`, title))
	req, _ := http.NewRequest("GET", core.ZenodoBase+"/records?q="+q+"&size=1&sort=mostrecent", nil)
	req.Header.Set("User-Agent", core.UserAgent)
	var data map[string]any
	if err := core.DoJSON(req, &data); err != nil {
		return nil, err
	}
	hits, _ := data["hits"].(map[string]any)
	items, _ := hits["hits"].([]any)
	if len(items) == 0 {
		return nil, fmt.Errorf("no Zenodo record found for title %q", title)
	}
	return items[0].(map[string]any), nil
}
func recFiles(rec map[string]any) map[string]string {
	out := map[string]string{}
	files, _ := rec["files"].([]any)
	for _, f := range files {
		m, _ := f.(map[string]any)
		key, _ := m["key"].(string)
		links, _ := m["links"].(map[string]any)
		self, _ := links["self"].(string)
		if key != "" {
			out[key] = self
		}
	}
	return out
}
