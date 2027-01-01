package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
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

// zenodoBaseURL is the Zenodo API base; a variable so tests can point it at
// a test server.
var zenodoBaseURL = core.ZenodoBase

type State struct {
	Families   map[string]int64  `json:"families"`
	FamilySigs map[string]string `json:"family_sigs"`
	Meta       *int64            `json:"meta"`
	MetaFiles  map[string]string `json:"meta_files"`
}

func main() {
	root := os.Getenv("DATA_ROOT")
	if root == "" {
		root = "data"
	}
	root, _ = filepath.Abs(root)
	token := os.Getenv("ZENODO_TOKEN")
	if token == "" {
		fmt.Fprintln(os.Stderr, "ZENODO_TOKEN required")
		os.Exit(1)
	}
	if err := run(root, token); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(root, token string) error {
	statePath := filepath.Join(root, "zenodo-state.json")
	state := loadState(statePath)
	if state.Families == nil {
		state.Families = map[string]int64{}
	}
	if state.FamilySigs == nil {
		state.FamilySigs = map[string]string{}
	}
	if state.MetaFiles == nil {
		state.MetaFiles = map[string]string{}
	}
	names := loadFamilyNames(filepath.Join(root, "archive.db"))
	allSidecars, err := core.LoadSidecars(root)
	if err != nil {
		return err
	}
	if err := pruneHeldFamilies(&state, allSidecars); err != nil {
		return err
	}
	saveState(statePath, state)
	familiesDir := filepath.Join(root, "families")
	entries, err := os.ReadDir(familiesDir)
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	shardTotal := 1
	shardIndex := 0
	if v := os.Getenv("SHARD_TOTAL"); v != "" {
		fmt.Sscanf(v, "%d", &shardTotal)
	}
	if v := os.Getenv("SHARD_INDEX"); v != "" {
		fmt.Sscanf(v, "%d", &shardIndex)
	}
	if shardTotal < 1 {
		shardTotal = 1
	}
	if shardIndex < 0 || shardIndex >= shardTotal {
		return fmt.Errorf("invalid shard %d/%d", shardIndex, shardTotal)
	}

	// build work list
	type work struct {
		fam      string
		title    string
		sig      string
		sidecars []core.SidecarMeta
	}
	var todo []work
	heldCount := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		fam := e.Name()
		title := names[fam]
		if title == "" {
			title = fam
		}
		sidecars := allSidecars[core.FamilyKey(fam)]
		if eligible, reason := core.FamilyPublishEligible(sidecars); !eligible {
			heldCount++
			if heldCount <= 10 {
				fmt.Printf("held %s: %s\n", title, reason)
			}
			continue
		}
		sig, err := familySignature(root, filepath.Join(familiesDir, fam), sidecars)
		if err != nil {
			return err
		}
		if id, ok := state.Families[fam]; ok && state.FamilySigs[fam] == sig && id != 0 {
			continue
		}
		todo = append(todo, work{fam: fam, title: title, sig: sig, sidecars: sidecars})
	}
	if heldCount > 0 {
		fmt.Printf("%d families held (not published to Zenodo)\n", heldCount)
	}
	if shardTotal > 1 {
		var filtered []work
		for _, w := range todo {
			if shardIndexFor(w.fam, shardTotal) == shardIndex {
				filtered = append(filtered, w)
			}
		}
		fmt.Printf("shard %d/%d: %d families to publish (%d total pending, %d total)\n", shardIndex, shardTotal, len(filtered), len(todo), len(entries))
		todo = filtered
	} else {
		fmt.Printf("%d families to publish (%d total)\n", len(todo), len(entries))
	}

	done := 0
	for _, w := range todo {
		fmt.Printf("[%d/%d] %s\n", done+1, len(todo), w.title)
		if err := publishFamily(root, token, &state, w.fam, w.title, w.sig, w.sidecars); err != nil {
			return err
		}
		saveState(statePath, state)
		done++
		// checkpoint state to Zenodo so a timeout doesn't lose progress
		if done%10 == 0 {
			if err := syncMeta(root, token, &state); err != nil {
				return err
			}
			saveState(statePath, state)
		}
	}
	if err := syncMeta(root, token, &state); err != nil {
		return err
	}
	saveState(statePath, state)
	return nil
}

func loadState(path string) State {
	b, err := os.ReadFile(path)
	if err != nil {
		return State{Families: map[string]int64{}, FamilySigs: map[string]string{}, MetaFiles: map[string]string{}}
	}
	var s State
	if json.Unmarshal(b, &s) != nil {
		return State{Families: map[string]int64{}, FamilySigs: map[string]string{}, MetaFiles: map[string]string{}}
	}
	if s.Families == nil {
		s.Families = map[string]int64{}
	}
	if s.FamilySigs == nil {
		s.FamilySigs = map[string]string{}
	}
	if s.MetaFiles == nil {
		s.MetaFiles = map[string]string{}
	}
	return s
}
func saveState(path string, s State) {
	b, _ := json.MarshalIndent(s, "", " ")
	os.WriteFile(path, b, 0o644)
}

func shardIndexFor(family string, total int) int {
	if total <= 1 {
		return 0
	}
	h := fnv.New32a()
	h.Write([]byte(family))
	return int(h.Sum32() % uint32(total))
}

func familySignature(root, dir string, sidecars []core.SidecarMeta) (string, error) {
	out, err := core.Git(dir, nil, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write([]byte(out))
	sorted := append([]core.SidecarMeta(nil), sidecars...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, sc := range sorted {
		fmt.Fprintf(h, "\nsidecar:%s\n", sc.Name)
		if b, err := os.ReadFile(core.SidecarMetaPath(root, sc.Name)); err == nil {
			h.Write(b)
		}
		if b, err := os.ReadFile(core.SidecarReadmePath(root, sc.Name)); err == nil {
			h.Write(b)
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
func fileSHA(p string) (string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return fmt.Sprintf("%x", h[:]), nil
}

func loadFamilyNames(dbPath string) map[string]string {
	res := map[string]string{}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return res
	}
	defer db.Close()
	rows, err := db.Query(`SELECT family, name FROM repos WHERE family IS NOT NULL`)
	if err != nil {
		return res
	}
	defer rows.Close()
	for rows.Next() {
		var fam, name string
		if rows.Scan(&fam, &name) == nil {
			if !strings.HasSuffix(fam, ".git") {
				fam = fam + ".git"
			}
			res[fam] = name
		}
	}
	return res
}

func api(token, method, url string, body any) (map[string]any, error) {
	var last error
	for attempt := 0; attempt < 6; attempt++ {
		v, status, err := apiOnce(token, method, url, body)
		if err == nil {
			return v, nil
		}
		if status == 429 {
			// Rate limited: back off and retry.
			last = err
			time.Sleep(time.Duration(15*(attempt+1)) * time.Second)
			continue
		}
		if status >= 400 && status < 500 {
			return nil, err
		}
		last = err
		time.Sleep(time.Duration(2*(attempt+1)) * time.Second)
	}
	return nil, last
}
func apiOnce(token, method, url string, body any) (map[string]any, int, error) {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "addon/1.0")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := core.UploadHTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, fmt.Errorf("http %d: %s", resp.StatusCode, string(b))
	}
	if len(b) == 0 {
		return nil, resp.StatusCode, nil
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, resp.StatusCode, err
	}
	return v, resp.StatusCode, nil
}

func createDeposition(token string) (map[string]any, error) {
	return api(token, "POST", core.ZenodoBase+"/deposit/depositions", map[string]any{})
}
func getDeposition(token string, id int64) (map[string]any, error) {
	return api(token, "GET", fmt.Sprintf("%s/deposit/depositions/%d", zenodoBaseURL, id), nil)
}
func newVersion(token string, id int64) (map[string]any, error) {
	resp, err := api(token, "POST", fmt.Sprintf("%s/deposit/depositions/%d/actions/newversion", core.ZenodoBase, id), map[string]any{})
	if err != nil {
		// try resume draft
		dep, e2 := getDeposition(token, id)
		if e2 != nil {
			return nil, err
		}
		return resolveDraft(token, dep)
	}
	return resolveDraft(token, resp)
}

func resolveDraft(token string, dep map[string]any) (map[string]any, error) {
	links, _ := dep["links"].(map[string]any)
	if links == nil {
		return dep, nil
	}
	draftURL, _ := links["latest_draft"].(string)
	if draftURL == "" {
		return dep, nil
	}
	// Prefer deposit API draft URL. InvenioRDM /api/records/.../draft lacks bucket.
	if strings.Contains(draftURL, "/api/records/") {
		// Try to resolve via deposit API using draft id from response.
		if id := idFromURL(draftURL); id != 0 && !strings.HasSuffix(strings.TrimRight(draftURL, "/"), "draft") {
			if d2, e2 := getDeposition(token, id); e2 == nil {
				if st, _ := d2["state"].(string); st != "done" {
					if dlinks, _ := d2["links"].(map[string]any); dlinks != nil {
						if b, _ := dlinks["bucket"].(string); b != "" {
							return d2, nil
						}
					}
				}
			}
		}
		// Fall back to following the draft URL but don't accept a done deposition.
		draft, err := fetchJSON(token, draftURL)
		if err != nil {
			return nil, err
		}
		if st, _ := draft["state"].(string); st == "done" {
			// stale/wrong draft object; can't use published bucket
			return nil, fmt.Errorf("latest_draft resolved to published deposition")
		}
		if dlinks, _ := draft["links"].(map[string]any); dlinks != nil {
			if b, _ := dlinks["bucket"].(string); b != "" {
				return draft, nil
			}
		}
		if idf, ok := draft["id"].(float64); ok && idf != 0 {
			if d2, e2 := getDeposition(token, int64(idf)); e2 == nil {
				if st, _ := d2["state"].(string); st != "done" {
					return d2, nil
				}
			}
		}
		return nil, fmt.Errorf("draft missing bucket: %s", draftURL)
	}

	// Deposit API draft URL.
	draft, err := fetchJSON(token, draftURL)
	if err != nil {
		if id := idFromURL(draftURL); id != 0 {
			if d2, e2 := getDeposition(token, id); e2 == nil {
				return d2, nil
			}
		}
		return nil, err
	}
	if st, _ := draft["state"].(string); st == "done" {
		return nil, fmt.Errorf("latest_draft resolved to published deposition")
	}
	return draft, nil
}

func idFromURL(u string) int64 {
	// extract numeric id from URL; handles /deposit/depositions/123 and /records/123/draft
	u = strings.TrimRight(u, "/")
	parts := strings.Split(u, "/")
	// prefer the segment before "draft"
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] == "draft" && i > 0 {
			var id int64
			if _, err := fmt.Sscanf(parts[i-1], "%d", &id); err == nil && id != 0 {
				return id
			}
		}
	}
	// fallback: last numeric segment
	for i := len(parts) - 1; i >= 0; i-- {
		var id int64
		if _, err := fmt.Sscanf(parts[i], "%d", &id); err == nil && id != 0 {
			return id
		}
	}
	return 0
}
func findRecordByTitle(title string) (int64, bool) {
	q := url.QueryEscape(fmt.Sprintf(`title:"%s"`, title))
	req, err := http.NewRequest("GET", core.ZenodoBase+"/records?q="+q+"&size=1&sort=mostrecent&all_versions=1", nil)
	if err != nil {
		return 0, false
	}
	req.Header.Set("User-Agent", core.UserAgent)
	var data map[string]any
	if err := core.DoJSON(req, &data); err != nil {
		return 0, false
	}
	hits, _ := data["hits"].(map[string]any)
	items, _ := hits["hits"].([]any)
	if len(items) == 0 {
		return 0, false
	}
	rec, _ := items[0].(map[string]any)
	md, _ := rec["metadata"].(map[string]any)
	if t, _ := md["title"].(string); t != title {
		return 0, false
	}
	idf, _ := rec["id"].(float64)
	if idf == 0 {
		return 0, false
	}
	return int64(idf), true
}

func fetchJSON(token, url string) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "addon/1.0")
	resp, err := core.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var v map[string]any
	return v, json.NewDecoder(resp.Body).Decode(&v)
}
func setMetadata(token string, id int64, meta map[string]any) error {
	_, err := api(token, "PUT", fmt.Sprintf("%s/deposit/depositions/%d", core.ZenodoBase, id), map[string]any{"metadata": meta})
	return err
}
func publish(token string, id int64) error {
	_, err := api(token, "POST", fmt.Sprintf("%s/deposit/depositions/%d/actions/publish", core.ZenodoBase, id), map[string]any{})
	return err
}

var uploadBackoff = func(attempt int) time.Duration { return time.Duration(5*(1<<attempt)) * time.Second }

func uploadFile(token, bucket, name, path string) error {
	st, _ := os.Stat(path)
	size := int64(0)
	if st != nil {
		size = st.Size()
	}
	fmt.Printf("uploading %s (%d bytes)\n", name, size)
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		err := uploadOnce(token, bucket, name, path)
		if err == nil {
			return nil
		}
		last = err
		fmt.Fprintf(os.Stderr, "upload attempt %d/5 %s: %v\n", attempt+1, name, err)
		// server may have accepted file even if client timed out
		if isAlreadyExists(err) {
			deleteFile(token, bucket, name)
			time.Sleep(uploadBackoff(attempt))
			continue
		}
		if !shouldRetryUpload(err) {
			return fmt.Errorf("upload %s: %w", name, err)
		}
		time.Sleep(uploadBackoff(attempt))
	}
	return fmt.Errorf("upload %s failed after 5 attempts: %w", name, last)
}

func isAlreadyExists(err error) bool {
	return err != nil && strings.Contains(err.Error(), "already exists")
}

func shouldRetryUpload(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if strings.Contains(msg, "http 429") || strings.Contains(msg, "http 5") {
		return true
	}
	if !strings.Contains(msg, "http ") {
		return true
	}
	return false
}

func uploadOnce(token, bucket, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "PUT", bucket+"/"+name, f)
	if err != nil {
		return err
	}
	req.ContentLength = stat.Size()
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := core.UploadHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("http %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

func deleteFile(token, bucket, name string) {
	req, _ := http.NewRequest("DELETE", bucket+"/"+name, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := core.HTTPClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func tarFamily(familiesDir, family string) (string, error) {
	tmp, err := os.CreateTemp("", "fam-*.tar.gz")
	if err != nil {
		return "", err
	}
	tmp.Close()
	cmd := exec.Command("tar", "-czf", tmp.Name(), "-C", familiesDir, family)
	out, err := cmd.CombinedOutput()
	if err != nil {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("tar: %v: %s", err, out)
	}
	return tmp.Name(), nil
}

func familyDescription(family string, sidecars []core.SidecarMeta) string {
	lines := []string{
		"Family bare repo for addon family " + family,
		"",
		fmt.Sprintf("Repositories archived: %d", len(sidecars)),
	}
	for _, sc := range sidecars {
		lic := strings.TrimSpace(sc.LicenseSPDX)
		if lic == "" {
			lic = "unknown"
		}
		u := sc.URL
		if u == "" {
			u = "https://github.com/" + sc.Name
		}
		lines = append(lines, fmt.Sprintf("- %s (%s) — license: %s", sc.Name, u, lic))
	}
	lines = append(lines, "", "Third-party upstream repositories archived for preservation. See README/LICENSE files in the tarball/sidecars and repos.json manifest.")
	return strings.Join(lines, "\n")
}

func uploadBytes(token, bucket, name string, data []byte) error {
	tmp, err := os.CreateTemp("", "upload-*")
	if err != nil {
		return err
	}
	nameTmp := tmp.Name()
	defer os.Remove(nameTmp)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return uploadFile(token, bucket, name, nameTmp)
}

func deleteExistingFiles(token, bucket string, info map[string]any) {
	files, _ := info["files"].([]any)
	for _, f := range files {
		m, _ := f.(map[string]any)
		key, _ := m["key"].(string)
		if key != "" {
			deleteFile(token, bucket, key)
		}
	}
}

// pruneHeldFamilies drops state entries for families that are no longer
// publish-eligible (for example because a repo's license is no longer
// allowlisted) and deletes their Zenodo records and files.
func pruneHeldFamilies(state *State, allSidecars map[string][]core.SidecarMeta) error {
	var stale []string
	for fam := range state.Families {
		if state.Families[fam] == 0 {
			continue
		}
		scs := allSidecars[core.FamilyKey(fam)]
		if len(scs) == 0 {
			// No sidecar metadata restored locally; skip to avoid deleting a
			// record we cannot classify.
			continue
		}
		if eligible, _ := core.FamilyPublishEligible(scs); eligible {
			continue
		}
		stale = append(stale, fam)
	}
	sort.Strings(stale)
	for _, fam := range stale {
		id := state.Families[fam]
		// Zenodo only allows deleting published records via its web UI (within
		// 30 days of publication); the REST API rejects it with 403. Prune the
		// state and log the record URL for manual removal.
		fmt.Printf("pruned stale family %s (record %d): delete manually at https://zenodo.org/records/%d\n", fam, id, id)
		delete(state.Families, fam)
		delete(state.FamilySigs, fam)
	}
	return nil
}

// latestRecordID resolves the latest published version of a Zenodo record,
// retrying transient rate-limit/server errors.
func latestRecordID(id int64) (int64, error) {
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		req, err := http.NewRequest("GET", fmt.Sprintf("%s/records/%d/versions/latest", zenodoBaseURL, id), nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("User-Agent", core.UserAgent)
		var v map[string]any
		err = core.DoJSON(req, &v)
		if err == nil {
			idf, _ := v["id"].(float64)
			if idf == 0 {
				return 0, fmt.Errorf("record %d: no latest id", id)
			}
			return int64(idf), nil
		}
		last = err
		var hs *core.HTTPStatus
		if errors.As(err, &hs) && hs.Code != 429 && hs.Code < 500 {
			return 0, err
		}
		time.Sleep(time.Duration(10*(attempt+1)) * time.Second)
	}
	return 0, last
}

// isTransientError reports whether an API error is worth retrying.
func isTransientError(err error) bool {
	if err == nil {
		return false
	}
	var hs *core.HTTPStatus
	if errors.As(err, &hs) {
		return hs.Code == 429 || hs.Code >= 500
	}
	msg := err.Error()
	if strings.Contains(msg, "http 429") || strings.Contains(msg, "http 5") {
		return true
	}
	if strings.HasPrefix(msg, "http ") {
		return false
	}
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "bucket") || strings.Contains(lower, "published deposition") {
		return false
	}
	return true
}

// publishedFamilySignature returns the family signature recorded in the
// manifest (repos.json) of a published record. Older records without a
// signature return "".
func publishedFamilySignature(id int64) (string, error) {
	url := fmt.Sprintf("%s/records/%d/files/repos.json/content", zenodoBaseURL, id)
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", core.UserAgent)
		var m struct {
			Signature string `json:"signature"`
		}
		err = core.DoJSON(req, &m)
		if err == nil {
			return m.Signature, nil
		}
		last = err
		var hs *core.HTTPStatus
		if errors.As(err, &hs) && hs.Code != 429 && hs.Code < 500 {
			return "", err
		}
		time.Sleep(time.Duration(5*(attempt+1)) * time.Second)
	}
	return "", last
}

// newVersionOrFresh retries newVersion on transient failures and only creates a
// fresh deposition when the source record is permanently unusable and
// allowFresh is set. This prevents duplicate record chains on transient errors.
func newVersionOrFresh(token string, id int64, allowFresh bool) (map[string]any, error) {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(3*attempt) * time.Second)
		}
		info, err := newVersion(token, id)
		if err == nil {
			return info, nil
		}
		last = err
		if isTransientError(err) {
			continue
		}
		if allowFresh {
			fmt.Fprintf(os.Stderr, "newVersion failed (%v), creating fresh deposition\n", err)
			return createDeposition(token)
		}
		return nil, err
	}
	return nil, last
}

func stateContentHash(s State) string {
	b, _ := json.Marshal(struct {
		Families   map[string]int64  `json:"families"`
		FamilySigs map[string]string `json:"family_sigs"`
	}{s.Families, s.FamilySigs})
	h := sha256.Sum256(b)
	return fmt.Sprintf("%x", h[:])
}

func publishFamily(root, token string, state *State, family, title, sig string, sidecars []core.SidecarMeta) error {
	if eligible, reason := core.FamilyPublishEligible(sidecars); !eligible {
		return fmt.Errorf("refusing to publish held family %s: %s", family, reason)
	}
	meta := map[string]any{
		"upload_type": "dataset", "title": title, "version": core.Today(),
		"access_right": "open", "creators": []map[string]any{{"name": "addon-archive"}},
		"description": familyDescription(family, sidecars),
	}
	var info map[string]any
	var err error
	id, hasID := state.Families[family]
	if !hasID || id == 0 {
		// resume after lost state: reuse existing record instead of creating duplicate
		if found, ok := findRecordByTitle(title); ok {
			id = found
			hasID = true
			fmt.Printf("resume: found existing record for %s (%d)\n", title, id)
		}
	}
	if hasID && id != 0 {
		// The saved state may point at an older version if a previous run
		// published a newer version but failed before persisting state.
		// Resolve to the latest published version so we extend the same chain.
		if latest, lerr := latestRecordID(id); lerr == nil && latest != 0 {
			id = latest
		}
		// Idempotency: if the latest published version already has this exact
		// family signature, just adopt it in state instead of publishing a
		// duplicate version.
		if sig != "" {
			if pubSig, serr := publishedFamilySignature(id); serr == nil && pubSig == sig {
				state.Families[family] = id
				state.FamilySigs[family] = sig
				fmt.Printf("up-to-date %s (record %d)\n", title, id)
				return nil
			}
		}
		dep, e := getDeposition(token, id)
		if e != nil {
			return e
		}
		if dep["state"] == "done" {
			info, err = newVersionOrFresh(token, id, true)
		} else {
			info = dep
		}
	} else {
		info, err = createDeposition(token)
	}
	if err != nil {
		return err
	}
	id = int64(info["id"].(float64))
	links := info["links"].(map[string]any)
	bucket, _ := links["bucket"].(string)
	if bucket == "" {
		return fmt.Errorf("deposition %d has no bucket", id)
	}
	deleteExistingFiles(token, bucket, info)

	tmp, err := tarFamily(filepath.Join(root, "families"), family)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	deleteFile(token, bucket, family+".tar.gz")
	if err := uploadFile(token, bucket, family+".tar.gz", tmp); err != nil {
		return err
	}

	manifest := core.BuildManifest(family, sidecars, time.Now().UTC())
	manifest.Signature = sig
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	manifestBytes = append(manifestBytes, '\n')
	deleteFile(token, bucket, "repos.json")
	if err := uploadBytes(token, bucket, "repos.json", manifestBytes); err != nil {
		return err
	}
	for _, sc := range sidecars {
		key, err := core.SidecarKey(sc.Name)
		if err != nil {
			continue
		}
		readmePath := core.SidecarReadmePath(root, sc.Name)
		if st, err := os.Stat(readmePath); err != nil || st.Size() == 0 {
			continue
		}
		fileName := "README." + key + ".md"
		deleteFile(token, bucket, fileName)
		if err := uploadFile(token, bucket, fileName, readmePath); err != nil {
			return err
		}
	}
	if err := setMetadata(token, id, meta); err != nil {
		return err
	}
	if err := publish(token, id); err != nil {
		return err
	}
	state.Families[family] = id
	state.FamilySigs[family] = sig
	return nil
}

func syncMeta(root, token string, state *State) error {
	base := []string{"archive.db", "missing.md", "catalog.json"}
	var files []string
	for _, n := range base {
		if _, err := os.Stat(filepath.Join(root, n)); err == nil {
			files = append(files, n)
		}
	}
	if len(files) == 0 {
		return nil
	}
	changed := state.Meta == nil
	for _, n := range files {
		h, _ := fileSHA(filepath.Join(root, n))
		if state.MetaFiles[n] != h {
			changed = true
		}
	}
	if stateContentHash(*state) != state.MetaFiles["state-content"] {
		changed = true
	}
	if !changed {
		return nil
	}
	meta := map[string]any{
		"upload_type": "dataset", "title": "addon-archive-meta", "version": core.Today(),
		"access_right": "open", "creators": []map[string]any{{"name": "addon-archive"}},
		"description": "Archive database, missing report, catalog snapshot, and sync state.",
	}
	// Pin the meta record chain via META_RECORD_ID when starting without state.
	if state.Meta == nil {
		if v := strings.TrimSpace(os.Getenv("META_RECORD_ID")); v != "" {
			var baseID int64
			if _, err := fmt.Sscanf(v, "%d", &baseID); err == nil && baseID != 0 {
				if latest, lerr := latestRecordID(baseID); lerr == nil && latest != 0 {
					baseID = latest
				}
				state.Meta = &baseID
			}
		}
	}
	var info map[string]any
	var err error
	if state.Meta == nil {
		info, err = createDeposition(token)
	} else {
		dep, e := getDeposition(token, *state.Meta)
		if e != nil {
			return e
		}
		if dep["state"] == "done" {
			// When the meta record is pinned, never fork a duplicate concept on
			// failure; return the error so the workflow can retry.
			info, err = newVersionOrFresh(token, *state.Meta, os.Getenv("META_RECORD_ID") == "")
		} else {
			info = dep
		}
	}
	if err != nil {
		return err
	}
	id := int64(info["id"].(float64))
	links := info["links"].(map[string]any)
	bucket, _ := links["bucket"].(string)
	// save state with meta id before uploading
	state.Meta = &id
	state.MetaFiles["state-content"] = stateContentHash(*state)
	state.MetaFiles["zenodo-state.json"] = "pending"
	saveState(filepath.Join(root, "zenodo-state.json"), *state)
	files = append(files, "zenodo-state.json")
	for _, n := range files {
		deleteFile(token, bucket, n)
		if err := uploadFile(token, bucket, n, filepath.Join(root, n)); err != nil {
			return err
		}
		h, _ := fileSHA(filepath.Join(root, n))
		state.MetaFiles[n] = h
	}
	if err := setMetadata(token, id, meta); err != nil {
		return err
	}
	if err := publish(token, id); err != nil {
		return err
	}
	return nil
}
