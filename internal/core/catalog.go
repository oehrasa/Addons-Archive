package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

type CatalogFeature struct {
	Name string `json:"name"`
}

type CatalogFeatures struct {
	Modules     []CatalogFeature `json:"modules"`
	Commands    []CatalogFeature `json:"commands"`
	HudElements []CatalogFeature `json:"hud_elements"`
}

type CatalogRepo struct {
	ID    string `json:"id"`
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

type CatalogEntry struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	MCVersion   string          `json:"mc_version"`
	Authors     []string        `json:"authors"`
	Repo        CatalogRepo     `json:"repo"`
	Features    CatalogFeatures `json:"features"`
}

func (e CatalogEntry) RepoFullName() string {
	if e.Repo.ID != "" {
		return e.Repo.ID
	}
	if e.Repo.Owner != "" && e.Repo.Name != "" {
		return e.Repo.Owner + "/" + e.Repo.Name
	}
	return ""
}

func ReadCatalogEntries() ([]CatalogEntry, error) {
	req, _ := http.NewRequest("GET", CatalogURL, nil)
	resp, err := HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("catalog: http %d", resp.StatusCode)
	}
	var items []CatalogEntry
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		return nil, err
	}
	return items, nil
}

func ReadCatalog() ([]string, error) {
	items, err := ReadCatalogEntries()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if full := it.RepoFullName(); full != "" {
			out = append(out, full)
		}
	}
	return out, nil
}

func CatalogByRepo(entries []CatalogEntry) map[string][]CatalogEntry {
	out := map[string][]CatalogEntry{}
	for _, e := range entries {
		full := e.RepoFullName()
		if full == "" {
			continue
		}
		key := strings.ToLower(full)
		out[key] = append(out[key], e)
	}
	return out
}
