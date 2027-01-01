package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"addons-archive/internal/core"
)

const restoreWorkers = 4

// retryWait is the sleep function used between retries; overridden in tests.
var retryWait = func(attempt int) time.Duration { return time.Duration(min(5*attempt, 30)) * time.Second }

// zenodoBase is the Zenodo API base; a variable so tests can point it at a
// test server.
var zenodoBase = core.ZenodoBase

func main() {
	root := os.Getenv("DATA_ROOT")
	if root == "" {
		root = "data"
	}
	root, _ = filepath.Abs(root)
	if err := run(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func isTransient(err error) bool {
	if err == nil {
		return false
	}
	var hs *core.HTTPStatus
	if errors.As(err, &hs) {
		return hs.Code == 429 || hs.Code >= 500
	}
	msg := err.Error()
	if strings.Contains(msg, "http 404") || strings.Contains(msg, "http 410") {
		return false
	}
	return true
}

func fetchJSONRetry(u string) (map[string]any, error) {
	var last error
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 {
			time.Sleep(retryWait(attempt))
		}
		req, _ := http.NewRequest("GET", u, nil)
		req.Header.Set("User-Agent", core.UserAgent)
		var v map[string]any
		err := core.DoJSON(req, &v)
		if err == nil {
			return v, nil
		}
		last = err
		if !isTransient(err) {
			return nil, err
		}
	}
	return nil, last
}

func download(u, dest string) error {
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*5) * time.Second)
		}
		last = downloadOnce(u, dest)
		if last == nil {
			return nil
		}
		if !isTransient(last) {
			return last
		}
	}
	return last
}

func downloadOnce(u, dest string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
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
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("http %d: %s", resp.StatusCode, string(b))
	}
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		os.Remove(dest)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(dest)
		return err
	}
	return nil
}

func findRecord(title string) (map[string]any, error) {
	q := url.QueryEscape(fmt.Sprintf(`title:"%s"`, title))
	return fetchJSONRetry(zenodoBase + "/records?q=" + q + "&size=1&sort=mostrecent")
}

func findMeta() (map[string]any, error) {
	if id := strings.TrimSpace(os.Getenv("META_RECORD_ID")); id != "" {
		rec, err := fetchJSONRetry(zenodoBase + "/records/" + url.PathEscape(id) + "/versions/latest")
		if err != nil {
			return nil, fmt.Errorf("meta record %s: %w", id, err)
		}
		return rec, nil
	}
	return findRecord("addon-archive-meta")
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

func restoreFamily(root, family string, recID int64) error {
	rec, err := fetchJSONRetry(fmt.Sprintf("%s/records/%d", zenodoBase, recID))
	if err != nil {
		return err
	}
	var rf map[string]string
	if files, ok := rec["files"].([]any); ok {
		rf = map[string]string{}
		for _, f := range files {
			m, _ := f.(map[string]any)
			key, _ := m["key"].(string)
			links, _ := m["links"].(map[string]any)
			self, _ := links["self"].(string)
			if key != "" {
				rf[key] = self
			}
		}
	} else {
		rf = recFiles(rec)
	}
	tarName := family + ".tar.gz"
	u := rf[tarName]
	if u == "" {
		u = rf[family]
	}
	if u == "" {
		return fmt.Errorf("no tarball in record %d", recID)
	}
	tmp, err := os.CreateTemp("", "fam-*.tar.gz")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpName)
	if err := download(u, tmpName); err != nil {
		return err
	}
	if err := core.SafeExtract(tmpName, filepath.Join(root, "families")); err != nil {
		return err
	}
	if err := core.RestoreSidecarsFromRecord(root, family, rf, download); err != nil {
		return fmt.Errorf("sidecar restore: %w", err)
	}
	return nil
}

func run(root string) error {
	os.MkdirAll(filepath.Join(root, "families"), 0o755)
	meta, err := findMeta()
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
				return fmt.Errorf("restore %s: %w", name, err)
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
	type job struct {
		family string
		recID  int64
	}
	var jobs []job
	for family, recID := range state.Families {
		target := filepath.Join(root, "families", family)
		if _, err := os.Stat(target); err == nil {
			continue
		}
		jobs = append(jobs, job{family, recID})
	}
	if len(jobs) == 0 {
		return nil
	}
	sem := make(chan struct{}, restoreWorkers)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []string
	for _, j := range jobs {
		j := j
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := restoreFamily(root, j.family, j.recID); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Sprintf("%s: %v", j.family, err))
				mu.Unlock()
				return
			}
			fmt.Println("restored " + j.family)
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		return fmt.Errorf("restore failed for %d/%d families: %s", len(errs), len(jobs), errs[0])
	}
	return nil
}
