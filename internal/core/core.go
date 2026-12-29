package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	CatalogURL   = "https://raw.githubusercontent.com/cqb13/meteor-addon-scanner/refs/heads/addons/addons.json"
	MissingAfter = 3
	Reused       = "name reused by a different repo"
	ForkAheadMin = 2
	ZenodoBase   = "https://zenodo.org/api"
	UserAgent    = "addon-archive/1.0"
)

var HTTPClient = &http.Client{Timeout: 60 * time.Second}
var UploadHTTPClient = &http.Client{} // no client timeout; uploads use request context

func Token() string { return os.Getenv("GITHUB_TOKEN") }

func Git(dir string, stdin []byte, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %v: %s", args, msg)
	}
	return out.String(), nil
}

func DoJSON(req *http.Request, v any) error {
	resp, err := HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &HTTPStatus{Code: resp.StatusCode, Body: string(b), Header: resp.Header}
	}
	if v == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

type HTTPStatus struct {
	Code   int
	Body   string
	Header http.Header
}

func (e *HTTPStatus) Error() string { return fmt.Sprintf("http %d: %s", e.Code, e.Body) }

func GHGet(url string) (map[string]any, string, error) {
	for {
		req, _ := http.NewRequest("GET", url, nil)
		req.Header.Set("User-Agent", "addon-archive")
		if t := Token(); t != "" {
			req.Header.Set("Authorization", "Bearer "+t)
		}
		resp, err := HTTPClient.Do(req)
		if err != nil {
			return nil, "", nil
		} // network unknown
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 401 {
			return nil, "", errors.New("GITHUB_TOKEN rejected")
		}
		if resp.StatusCode == 403 || resp.StatusCode == 429 {
			if resp.Header.Get("x-ratelimit-remaining") == "0" {
				reset, _ := strconv.ParseInt(resp.Header.Get("x-ratelimit-reset"), 10, 64)
				wait := time.Until(time.Unix(reset, 0)) + 5*time.Second
				if wait < 5*time.Second {
					wait = 5 * time.Second
				}
				fmt.Printf("rate limited, sleeping %.0fs\n", wait.Seconds())
				time.Sleep(wait)
				continue
			}
			if strings.Contains(strings.ToLower(string(body)), "access blocked") {
				return nil, "access blocked by GitHub", nil
			}
			return nil, "", nil
		}
		if resp.StatusCode == 404 {
			return nil, "deleted or private", nil
		}
		if resp.StatusCode == 451 {
			return nil, "legal takedown", nil
		}
		if resp.StatusCode >= 400 {
			return nil, "", nil
		}
		var v map[string]any
		if err := json.Unmarshal(body, &v); err != nil {
			return nil, "", nil
		}
		return v, "", nil
	}
}

func Lookup(name string) (map[string]any, string, error) {
	return GHGet("https://api.github.com/repos/" + name)
}

func ForkHasUniqueCommits(info map[string]any, minAhead int) bool {
	parent, _ := info["parent"].(map[string]any)
	parentFull, _ := parent["full_name"].(string)
	if parentFull == "" {
		return true
	}
	base := strOr(parent["default_branch"], "master")
	full := strOr(info["full_name"], "")
	parts := strings.SplitN(full, "/", 2)
	owner := parts[0]
	ref := strOr(info["default_branch"], "master")
	u := fmt.Sprintf("https://api.github.com/repos/%s/compare/%s...%s",
		parentFull, url.PathEscape(base), url.PathEscape(owner+":"+ref))
	data, _, err := GHGet(u)
	if err != nil || data == nil {
		return true
	}
	// ahead_by can be float64 from json
	switch v := data["ahead_by"].(type) {
	case float64:
		return int(v) >= minAhead
	default:
		return true
	}
}

func strOr(v any, def string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}

func Today() string { return time.Now().UTC().Format("2006-01-02") }

func ReadCatalog() ([]string, error) {
	req, _ := http.NewRequest("GET", CatalogURL, nil)
	resp, err := HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var items []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		repo, _ := it["repo"].(map[string]any)
		id, _ := repo["id"].(string)
		if id != "" {
			out = append(out, id)
		}
	}
	return out, nil
}

func SortedLines(s string) []string {
	var out []string
	for _, l := range strings.Fields(s) {
		if l != "" {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return out
}

func EnsureDir(p string) error { return os.MkdirAll(p, 0o755) }

func FileSHA256(p string) (string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return fmt.Sprintf("%x", h[:]), nil
}

func SafeExtract(tarPath, dest string) error {
	destAbs, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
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
		target := filepath.Join(destAbs, h.Name)
		clean := filepath.Clean(target)
		if clean != destAbs && !strings.HasPrefix(clean, destAbs+string(os.PathSeparator)) {
			return fmt.Errorf("unsafe path in tar: %s", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(clean, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
				return err
			}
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

type FamilyLocker struct {
	mu sync.Mutex
	m  map[string]*sync.Mutex
}

func (l *FamilyLocker) Lock(name string) func() {
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]*sync.Mutex{}
	}
	m := l.m[name]
	if m == nil {
		m = &sync.Mutex{}
		l.m[name] = m
	}
	l.mu.Unlock()
	m.Lock()
	return m.Unlock
}
