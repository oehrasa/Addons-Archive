package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"addons-archive/internal/core"
)

func main() {
	root := os.Getenv("DATA_ROOT")
	if root == "" {
		root = "data"
	}
	if err := run(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func fetchJSON(u string) (map[string]any, error) {
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("User-Agent", core.UserAgent)
	var v map[string]any
	return v, core.DoJSON(req, &v)
}
func download(u, dest string) error {
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("User-Agent", core.UserAgent)
	resp, err := core.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("http %d", resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return os.WriteFile(dest, b, 0o644)
}
func findRecord(title string) (map[string]any, error) {
	q := url.QueryEscape(fmt.Sprintf(`title:"%s"`, title))
	return fetchJSON(core.ZenodoBase + "/records?q=" + q + "&size=1&sort=mostrecent")
}
func recFiles(rec map[string]any) map[string]string {
	out := map[string]string{}
	hits, _ := rec["hits"].(map[string]any)
	items, _ := hits["hits"].([]any)
	var files []any
	if len(items) > 0 {
		r, _ := items[0].(map[string]any)
		files, _ = r["files"].([]any)
	} else {
		files, _ = rec["files"].([]any)
	}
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
func safeExtract(tarPath, dest string) error {
	dest, _ = filepath.Abs(dest)
	f, err := os.Open(tarPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dest, h.Name)
		clean := filepath.Clean(target)
		if clean != dest && !strings.HasPrefix(clean, dest+string(os.PathSeparator)) {
			return fmt.Errorf("unsafe path in tar: %s", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(clean, 0o755)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(clean), 0o755)
			out, err := os.OpenFile(clean, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode))
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
		}
	}
	return nil
}
func run(root string) error {
	os.MkdirAll(filepath.Join(root, "families"), 0o755)
	meta, err := findRecord("addon-archive-meta")
	if err != nil {
		return err
	}
	files := recFiles(meta)
	if len(files) == 0 {
		fmt.Println("no meta record found; starting fresh")
		return nil
	}
	for _, name := range []string{"archive.db", "zenodo-state.json", "missing.md", "catalog.json"} {
		if u, ok := files[name]; ok {
			if err := download(u, filepath.Join(root, name)); err != nil {
				return err
			}
			fmt.Println("restored " + name)
		}
	}
	statePath := filepath.Join(root, "zenodo-state.json")
	b, err := os.ReadFile(statePath)
	if err != nil {
		fmt.Println("no state file; nothing to restore")
		return nil
	}
	var state struct {
		Families map[string]int64 `json:"families"`
	}
	if err := json.Unmarshal(b, &state); err != nil {
		return err
	}
	for family, recID := range state.Families {
		target := filepath.Join(root, "families", family)
		if _, err := os.Stat(target); err == nil {
			continue
		}
		rec, err := fetchJSON(fmt.Sprintf("%s/records/%d", core.ZenodoBase, recID))
		if err != nil {
			fmt.Println("skip " + family + ": " + err.Error())
			continue
		}
		// recFiles expects either top-level files or hits; handle top-level
		rf := map[string]string{}
		for _, f := range rec["files"].([]any) {
			m := f.(map[string]any)
			rf[m["key"].(string)] = m["links"].(map[string]any)["self"].(string)
		}
		tarName := family + ".tar.gz"
		u := rf[tarName]
		if u == "" {
			u = rf[family]
		}
		if u == "" {
			fmt.Println("skip " + family + ": no tarball in record")
			continue
		}
		tmp, err := os.CreateTemp("", "fam-*.tar.gz")
		if err != nil {
			return err
		}
		tmp.Close()
		if err := download(u, tmp.Name()); err != nil {
			os.Remove(tmp.Name())
			return err
		}
		if err := safeExtract(tmp.Name(), filepath.Join(root, "families")); err != nil {
			os.Remove(tmp.Name())
			return err
		}
		os.Remove(tmp.Name())
		fmt.Println("restored " + family)
	}
	return nil
}
