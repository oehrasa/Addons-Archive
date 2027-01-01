package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

var ErrNoReadme = errors.New("no readme")

type FeatureNames struct {
	Modules     []string `json:"modules,omitempty"`
	Commands    []string `json:"commands,omitempty"`
	HudElements []string `json:"hud_elements,omitempty"`
}

type SidecarMeta struct {
	RepoID      int64        `json:"repo_id"`
	Name        string       `json:"name"`
	Family      string       `json:"family"`
	URL         string       `json:"url"`
	LicenseSPDX string       `json:"license_spdx"`
	LicenseName string       `json:"license_name,omitempty"`
	Description string       `json:"description,omitempty"`
	Authors     []string     `json:"authors,omitempty"`
	MCVersion   string       `json:"mc_version,omitempty"`
	Features    FeatureNames `json:"features"`
	AddonNames  []string     `json:"addon_names,omitempty"`
	NoReadme    bool         `json:"no_readme,omitempty"`
	FetchedAt   string       `json:"fetched_at"`
}

func FamilyKey(family string) string {
	return strings.TrimSuffix(strings.TrimSpace(family), ".git")
}

func safeComponent(s string) (string, error) {
	if s == "" || s == "." || s == ".." {
		return "", fmt.Errorf("invalid sidecar component %q", s)
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "", fmt.Errorf("invalid sidecar component %q", s)
	}
	return b.String(), nil
}

// SidecarKey returns <owner>__<repo> for a GitHub "owner/repo" full name.
func SidecarKey(full string) (string, error) {
	parts := strings.Split(full, "/")
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid repo name %q", full)
	}
	owner, err := safeComponent(parts[0])
	if err != nil {
		return "", err
	}
	repo, err := safeComponent(parts[1])
	if err != nil {
		return "", err
	}
	key := owner + "__" + repo
	if key == "." || key == ".." || strings.ContainsAny(key, `/\`) {
		return "", fmt.Errorf("invalid sidecar key %q", key)
	}
	return key, nil
}

func validSidecarKey(key string) bool {
	if key == "" || key == "." || key == ".." || strings.ContainsAny(key, `/\`) {
		return false
	}
	for _, r := range key {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func SidecarDir(root, full string) (string, error) {
	key, err := SidecarKey(full)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "sidecars", key), nil
}

func SidecarMetaPath(root, full string) string {
	dir, err := SidecarDir(root, full)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "meta.json")
}

func SidecarReadmePath(root, full string) string {
	dir, err := SidecarDir(root, full)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "README.md")
}

func ReadSidecarMeta(path string) (SidecarMeta, error) {
	var m SidecarMeta
	b, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, err
	}
	return m, nil
}

func WriteSidecarMeta(path string, meta SidecarMeta) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".meta-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

func SidecarMetaEqual(a, b SidecarMeta) bool {
	a.FetchedAt, b.FetchedAt = "", ""
	a.Authors = normalizeStrings(a.Authors)
	b.Authors = normalizeStrings(b.Authors)
	a.AddonNames = normalizeStrings(a.AddonNames)
	b.AddonNames = normalizeStrings(b.AddonNames)
	a.Features.Modules = normalizeStrings(a.Features.Modules)
	b.Features.Modules = normalizeStrings(b.Features.Modules)
	a.Features.Commands = normalizeStrings(a.Features.Commands)
	b.Features.Commands = normalizeStrings(b.Features.Commands)
	a.Features.HudElements = normalizeStrings(a.Features.HudElements)
	b.Features.HudElements = normalizeStrings(b.Features.HudElements)
	return reflect.DeepEqual(a, b)
}

func normalizeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// LoadSidecars scans root/sidecars and groups metadata by normalized family key.
func LoadSidecars(root string) (map[string][]SidecarMeta, error) {
	out := map[string][]SidecarMeta{}
	dir := filepath.Join(root, "sidecars")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		m, err := ReadSidecarMeta(filepath.Join(dir, e.Name(), "meta.json"))
		if err != nil {
			continue
		}
		if m.Name == "" {
			continue
		}
		key := FamilyKey(m.Family)
		out[key] = append(out[key], m)
	}
	for k := range out {
		sort.Slice(out[k], func(i, j int) bool { return out[k][i].Name < out[k][j].Name })
	}
	return out, nil
}

func FamilySidecars(root, family string) ([]SidecarMeta, error) {
	all, err := LoadSidecars(root)
	if err != nil {
		return nil, err
	}
	return all[FamilyKey(family)], nil
}

func FetchReadme(full string) ([]byte, error) {
	req, err := http.NewRequest("GET", "https://api.github.com/repos/"+full+"/readme", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/vnd.github.raw+json")
	if t := Token(); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	resp, err := HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return nil, ErrNoReadme
	}
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("readme http %d: %s", resp.StatusCode, string(b))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 5<<20))
}

func uniqueAppend(dst []string, seen map[string]bool, values ...string) []string {
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[strings.ToLower(v)] {
			continue
		}
		seen[strings.ToLower(v)] = true
		dst = append(dst, v)
	}
	return dst
}

// MergeCatalogMeta merges repository metadata from GitHub with catalog entries
// for the same repository (features, authors, addon names).
func MergeCatalogMeta(base SidecarMeta, entries []CatalogEntry) SidecarMeta {
	if base.URL == "" && base.Name != "" {
		base.URL = "https://github.com/" + base.Name
	}
	authorSeen := map[string]bool{}
	base.Authors = uniqueAppend(nil, authorSeen, base.Authors...)
	addonSeen := map[string]bool{}
	base.AddonNames = uniqueAppend(nil, addonSeen, base.AddonNames...)
	modSeen := map[string]bool{}
	base.Features.Modules = uniqueAppend(nil, modSeen, base.Features.Modules...)
	cmdSeen := map[string]bool{}
	base.Features.Commands = uniqueAppend(nil, cmdSeen, base.Features.Commands...)
	hudSeen := map[string]bool{}
	base.Features.HudElements = uniqueAppend(nil, hudSeen, base.Features.HudElements...)
	for _, e := range entries {
		base.Authors = uniqueAppend(base.Authors, authorSeen, e.Authors...)
		base.AddonNames = uniqueAppend(base.AddonNames, addonSeen, e.Name)
		if base.MCVersion == "" {
			base.MCVersion = e.MCVersion
		}
		if base.Description == "" && e.Description != "" {
			base.Description = e.Description
		}
		for _, f := range e.Features.Modules {
			base.Features.Modules = uniqueAppend(base.Features.Modules, modSeen, f.Name)
		}
		for _, f := range e.Features.Commands {
			base.Features.Commands = uniqueAppend(base.Features.Commands, cmdSeen, f.Name)
		}
		for _, f := range e.Features.HudElements {
			base.Features.HudElements = uniqueAppend(base.Features.HudElements, hudSeen, f.Name)
		}
	}
	return base
}

type ManifestRepo struct {
	SidecarKey  string       `json:"sidecar_key"`
	RepoID      int64        `json:"repo_id"`
	Name        string       `json:"name"`
	Family      string       `json:"family,omitempty"`
	URL         string       `json:"url"`
	LicenseSPDX string       `json:"license_spdx"`
	LicenseName string       `json:"license_name,omitempty"`
	Description string       `json:"description,omitempty"`
	Authors     []string     `json:"authors,omitempty"`
	MCVersion   string       `json:"mc_version,omitempty"`
	Features    FeatureNames `json:"features"`
	AddonNames  []string     `json:"addon_names,omitempty"`
	NoReadme    bool         `json:"no_readme,omitempty"`
	FetchedAt   string       `json:"fetched_at,omitempty"`
}

type FamilyManifest struct {
	Family      string         `json:"family"`
	Repos       []ManifestRepo `json:"repos"`
	GeneratedAt string         `json:"generated_at"`
	Signature   string         `json:"signature,omitempty"`
}

func BuildManifest(family string, sidecars []SidecarMeta, generatedAt time.Time) FamilyManifest {
	m := FamilyManifest{
		Family:      FamilyKey(family),
		GeneratedAt: generatedAt.UTC().Format(time.RFC3339),
	}
	sorted := append([]SidecarMeta(nil), sidecars...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, sc := range sorted {
		key, err := SidecarKey(sc.Name)
		if err != nil {
			continue
		}
		m.Repos = append(m.Repos, ManifestRepo{
			SidecarKey:  key,
			RepoID:      sc.RepoID,
			Name:        sc.Name,
			Family:      sc.Family,
			URL:         sc.URL,
			LicenseSPDX: sc.LicenseSPDX,
			LicenseName: sc.LicenseName,
			Description: sc.Description,
			Authors:     sc.Authors,
			MCVersion:   sc.MCVersion,
			Features:    sc.Features,
			AddonNames:  sc.AddonNames,
			NoReadme:    sc.NoReadme,
			FetchedAt:   sc.FetchedAt,
		})
	}
	return m
}

// RestoreSidecarsFromRecord downloads repos.json and README.<key>.md files from
// a family record's file map and writes local sidecars.
func RestoreSidecarsFromRecord(root, family string, files map[string]string, download func(url, dest string) error) error {
	u := files["repos.json"]
	if u == "" {
		return nil
	}
	tmp, err := os.CreateTemp("", "manifest-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpName)
	if err := download(u, tmpName); err != nil {
		return err
	}
	b, err := os.ReadFile(tmpName)
	if err != nil {
		return err
	}
	var m FamilyManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	fam := FamilyKey(m.Family)
	if fam == "" {
		fam = FamilyKey(family)
	}
	for _, r := range m.Repos {
		key := r.SidecarKey
		if key == "" {
			key, err = SidecarKey(r.Name)
			if err != nil {
				continue
			}
		}
		if !validSidecarKey(key) {
			continue
		}
		dir := filepath.Join(root, "sidecars", key)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		mf := r.Family
		if mf == "" {
			mf = fam
		}
		meta := SidecarMeta{
			RepoID:      r.RepoID,
			Name:        r.Name,
			Family:      FamilyKey(mf),
			URL:         r.URL,
			LicenseSPDX: r.LicenseSPDX,
			LicenseName: r.LicenseName,
			Description: r.Description,
			Authors:     r.Authors,
			MCVersion:   r.MCVersion,
			Features:    r.Features,
			AddonNames:  r.AddonNames,
			NoReadme:    r.NoReadme,
			FetchedAt:   r.FetchedAt,
		}
		if err := WriteSidecarMeta(filepath.Join(dir, "meta.json"), meta); err != nil {
			return err
		}
		if ru := files["README."+key+".md"]; ru != "" {
			if err := download(ru, filepath.Join(dir, "README.md")); err != nil {
				return err
			}
		}
	}
	return nil
}
