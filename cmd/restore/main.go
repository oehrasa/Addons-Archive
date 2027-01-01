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
func downloadFile(u, dest string) error {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*5) * time.Second)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			cancel()
			return err
		}
		req.Header.Set("User-Agent", core.UserAgent)
		resp, err := core.UploadHTTPClient.Do(req)
		if err != nil {
			cancel()
			last = err
			continue
		}
		if resp.StatusCode >= 400 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			cancel()
			last = fmt.Errorf("http %d: %s", resp.StatusCode, string(b))
			if resp.StatusCode == 404 {
				return last
			}
			continue
		}
		f, err := os.Create(dest)
		if err != nil {
			resp.Body.Close()
			cancel()
			return err
		}
		_, copyErr := io.Copy(f, resp.Body)
		resp.Body.Close()
		cancel()
		if copyErr != nil {
			f.Close()
			os.Remove(dest)
			last = copyErr
			continue
		}
		if err := f.Close(); err != nil {
			os.Remove(dest)
			last = err
			continue
		}
		return nil
	}
	return last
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
	tmp, err := os.CreateTemp("", "restore-*.tar.gz")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpName)
	if err := downloadFile(url, tmpName); err != nil {
		return err
	}
	if err := core.RestoreSidecarsFromRecord(root, family, files, downloadFile); err != nil {
		fmt.Fprintf(os.Stderr, "sidecar restore failed %s: %v\n", family, err)
	}
	return core.SafeExtract(tmpName, destDir)
}
func findRecord(title string) (map[string]any, error) {
	q := url.QueryEscape(fmt.Sprintf(`title:"%s"`, title))
	var data map[string]any
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(5*attempt) * time.Second)
		}
		req, _ := http.NewRequest("GET", core.ZenodoBase+"/records?q="+q+"&size=1&sort=mostrecent", nil)
		req.Header.Set("User-Agent", core.UserAgent)
		err := core.DoJSON(req, &data)
		if err == nil {
			last = nil
			break
		}
		last = err
		if hs, ok := err.(*core.HTTPStatus); ok && hs.Code != 429 && hs.Code < 500 {
			return nil, err
		}
	}
	if last != nil {
		return nil, last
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
