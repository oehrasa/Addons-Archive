package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"addons-archive/internal/core"
)

func fastBackoff() func() {
	old := uploadBackoff
	uploadBackoff = func(int) time.Duration { return 0 }
	return func() { uploadBackoff = old }
}

func TestUploadFile_RetriesThenSucceeds(t *testing.T) {
	defer fastBackoff()()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= 2 {
			w.WriteHeader(503)
			w.Write([]byte("busy"))
			return
		}
		w.WriteHeader(201)
		w.Write([]byte("{}"))
	}))
	defer srv.Close()

	p := filepath.Join(t.TempDir(), "x.tar.gz")
	os.WriteFile(p, []byte("hello"), 0o644)
	if err := uploadFile("tok", srv.URL, "x.tar.gz", p); err != nil {
		t.Fatal(err)
	}
	if got := n.Load(); got != 3 {
		t.Fatalf("expected 3 attempts, got %d", got)
	}
}

func TestUploadFile_NoRetryOn400(t *testing.T) {
	defer fastBackoff()()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(400)
		w.Write([]byte("bad"))
	}))
	defer srv.Close()

	p := filepath.Join(t.TempDir(), "x.tar.gz")
	os.WriteFile(p, []byte("hello"), 0o644)
	err := uploadFile("tok", srv.URL, "x.tar.gz", p)
	if err == nil {
		t.Fatal("expected error")
	}
	if n.Load() != 1 {
		t.Fatalf("expected 1 attempt, got %d", n.Load())
	}
	if !strings.Contains(err.Error(), "http 400") {
		t.Fatalf("expected status in error, got: %v", err)
	}
}

func TestUploadFile_FailsAfterRetries(t *testing.T) {
	defer fastBackoff()()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(503)
		w.Write([]byte("down"))
	}))
	defer srv.Close()

	p := filepath.Join(t.TempDir(), "x.tar.gz")
	os.WriteFile(p, []byte("hello"), 0o644)
	err := uploadFile("tok", srv.URL, "x.tar.gz", p)
	if err == nil {
		t.Fatal("expected error")
	}
	if n.Load() != 5 {
		t.Fatalf("expected 5 attempts, got %d", n.Load())
	}
	if !strings.Contains(err.Error(), "after 5 attempts") || !strings.Contains(err.Error(), "http 503") {
		t.Fatalf("expected attempt count and cause, got: %v", err)
	}
}

func TestFamilySignatureIncludesSidecars(t *testing.T) {
	root := t.TempDir()
	fam := "abc.git"
	dir := filepath.Join(root, "families", fam)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := core.Git("", nil, "init", "--quiet", "--bare", dir); err != nil {
		t.Fatal(err)
	}
	sc := core.SidecarMeta{RepoID: 1, Name: "a/b", Family: "abc", LicenseSPDX: "MIT", FetchedAt: "t"}
	if err := core.WriteSidecarMeta(core.SidecarMetaPath(root, "a/b"), sc); err != nil {
		t.Fatal(err)
	}
	readme := core.SidecarReadmePath(root, "a/b")
	if err := os.MkdirAll(filepath.Dir(readme), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readme, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	sig1, err := familySignature(root, dir, []core.SidecarMeta{sc})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readme, []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	sig2, err := familySignature(root, dir, []core.SidecarMeta{sc})
	if err != nil {
		t.Fatal(err)
	}
	if sig1 == sig2 {
		t.Fatal("expected signature to change with sidecar README")
	}
}

func TestPublishFamilyRefusesHeldWithoutNetwork(t *testing.T) {
	state := &State{Families: map[string]int64{}, FamilySigs: map[string]string{}}
	err := publishFamily(t.TempDir(), "tok", state, "fam", "title", "sig", []core.SidecarMeta{
		{Name: "a/b", LicenseSPDX: "NOASSERTION"},
	})
	if err == nil || !strings.Contains(err.Error(), "refusing to publish held family") {
		t.Fatalf("expected held refusal, got %v", err)
	}
}

func TestFamilyDescriptionSummary(t *testing.T) {
	desc := familyDescription("fam", []core.SidecarMeta{
		{Name: "a/b", URL: "https://github.com/a/b", LicenseSPDX: "MIT"},
	})
	for _, want := range []string{"fam", "a/b", "https://github.com/a/b", "MIT", "preservation"} {
		if !strings.Contains(desc, want) {
			t.Errorf("description missing %q: %s", want, desc)
		}
	}
}

func TestUploadFile_SendsContentLength(t *testing.T) {
	defer fastBackoff()()
	var gotLen int64 = -1
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotLen = r.ContentLength
		w.WriteHeader(201)
		w.Write([]byte("{}"))
	}))
	defer srv.Close()

	p := filepath.Join(t.TempDir(), "f.tar.gz")
	os.WriteFile(p, []byte("hello"), 0o644)
	if err := uploadFile("tok", srv.URL, "f.tar.gz", p); err != nil {
		t.Fatal(err)
	}
	if gotLen != 5 {
		t.Fatalf("expected content length 5, got %d", gotLen)
	}
	if gotMethod != "PUT" || gotPath != "/f.tar.gz" {
		t.Fatalf("expected PUT /f.tar.gz, got %s %s", gotMethod, gotPath)
	}
}

func TestShardIndexForStablePartition(t *testing.T) {
	fams := []string{"a.git", "b.git", "c.git", "d.git", "e.git", "f.git", "g.git", "h.git"}
	seen := map[string]int{}
	for _, f := range fams {
		i := shardIndexFor(f, 8)
		if i < 0 || i >= 8 {
			t.Fatalf("bad index %d", i)
		}
		seen[f] = i
	}
	// stable regardless of insertion/list order and independent
	for _, f := range fams {
		if shardIndexFor(f, 8) != seen[f] {
			t.Fatalf("unstable shard for %s", f)
		}
	}
	all := map[int]bool{}
	for _, f := range fams {
		all[shardIndexFor(f, 8)] = true
	}
	if len(all) == 0 {
		t.Fatal("no shards assigned")
	}
}

func TestPruneHeldFamiliesDeletesRecord(t *testing.T) {
	var fileDelete, recordDelete bool
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mux.HandleFunc("/deposit/depositions/42", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		w.Write([]byte(`{"links":{"bucket":"` + srv.URL + `/bucket"},"files":[{"key":"fam.tar.gz"}]}`))
	})
	mux.HandleFunc("/bucket/fam.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		fileDelete = true
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/records/42", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		recordDelete = true
		w.WriteHeader(http.StatusNoContent)
	})
	old := zenodoBaseURL
	zenodoBaseURL = srv.URL
	defer func() { zenodoBaseURL = old }()

	state := State{
		Families:   map[string]int64{"held.git": 42, "ok.git": 7},
		FamilySigs: map[string]string{"held.git": "h", "ok.git": "o"},
	}
	allSidecars := map[string][]core.SidecarMeta{
		// "held.git" has sidecars but non-allowlisted license -> not publish eligible
		"held": {{RepoID: 2, Name: "x/y", Family: "held", LicenseSPDX: "ALL-RIGHTS-RESERVED"}},
		"ok":   {{RepoID: 1, Name: "a/b", Family: "ok", LicenseSPDX: "MIT"}},
	}
	if err := pruneHeldFamilies("tok", &state, allSidecars); err != nil {
		t.Fatal(err)
	}
	if _, ok := state.Families["held.git"]; ok {
		t.Error("held.git should be pruned from state")
	}
	if _, ok := state.FamilySigs["held.git"]; ok {
		t.Error("held.git sig should be pruned")
	}
	if _, ok := state.Families["ok.git"]; !ok {
		t.Error("ok.git should remain in state")
	}
	if !fileDelete || !recordDelete {
		t.Error("expected file and record deletion calls")
	}
}

func TestPruneHeldFamiliesSkipsWhenNoSidecars(t *testing.T) {
	// No sidecar metadata restored locally: do not delete (can't classify).
	state := State{
		Families:   map[string]int64{"mystery.git": 42},
		FamilySigs: map[string]string{"mystery.git": "h"},
	}
	allSidecars := map[string][]core.SidecarMeta{}
	if err := pruneHeldFamilies("tok", &state, allSidecars); err != nil {
		t.Fatal(err)
	}
	if state.Families["mystery.git"] != 42 {
		t.Fatalf("mystery.git should remain when sidecars missing, got %v", state.Families)
	}
}

func TestPruneHeldFamiliesKeepsEligible(t *testing.T) {
	state := State{
		Families:   map[string]int64{"ok.git": 7},
		FamilySigs: map[string]string{"ok.git": "o"},
	}
	allSidecars := map[string][]core.SidecarMeta{
		"ok": {{RepoID: 1, Name: "a/b", Family: "ok", LicenseSPDX: "MIT"}},
	}
	if err := pruneHeldFamilies("tok", &state, allSidecars); err != nil {
		t.Fatal(err)
	}
	if len(state.Families) != 1 || state.Families["ok.git"] != 7 {
		t.Fatalf("ok.git should remain, got %v", state.Families)
	}
	if len(state.FamilySigs) != 1 {
		t.Fatalf("ok.git sig should remain, got %v", state.FamilySigs)
	}
}

func TestLatestRecordID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/records/100/versions/latest" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"id":200}`))
	}))
	defer srv.Close()
	old := zenodoBaseURL
	zenodoBaseURL = srv.URL
	defer func() { zenodoBaseURL = old }()
	id, err := latestRecordID(100)
	if err != nil {
		t.Fatal(err)
	}
	if id != 200 {
		t.Fatalf("expected latest id 200, got %d", id)
	}
}

func TestPruneHeldFamiliesDeleteFailureStillPrunes(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mux.HandleFunc("/deposit/depositions/42", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"links":{"bucket":"` + srv.URL + `/bucket"},"files":[]}`))
	})
	mux.HandleFunc("/records/42", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"status":403,"message":"Permission denied."}`))
	})
	old := zenodoBaseURL
	zenodoBaseURL = srv.URL
	defer func() { zenodoBaseURL = old }()

	state := State{
		Families:   map[string]int64{"held.git": 42, "ok.git": 7},
		FamilySigs: map[string]string{"held.git": "h", "ok.git": "o"},
	}
	allSidecars := map[string][]core.SidecarMeta{
		"held": {{RepoID: 2, Name: "x/y", Family: "held", LicenseSPDX: "ALL-RIGHTS-RESERVED"}},
		"ok":   {{RepoID: 1, Name: "a/b", Family: "ok", LicenseSPDX: "MIT"}},
	}
	if err := pruneHeldFamilies("tok", &state, allSidecars); err != nil {
		t.Fatalf("prune should not fail on delete 403: %v", err)
	}
	if _, ok := state.Families["held.git"]; ok {
		t.Error("held.git should still be pruned from state")
	}
	if _, ok := state.Families["ok.git"]; !ok {
		t.Error("ok.git should remain in state")
	}
}
