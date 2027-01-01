package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchJSONRetryRetriesOn503(t *testing.T) {
	oldWait := retryWait
	retryWait = func(int) time.Duration { return 0 }
	defer func() { retryWait = oldWait }()

	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("busy"))
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	v, err := fetchJSONRetry(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if v["ok"] != true {
		t.Fatalf("unexpected response: %v", v)
	}
	if n.Load() != 3 {
		t.Fatalf("expected 3 attempts, got %d", n.Load())
	}
}

func TestFindMetaUsesPinnedID(t *testing.T) {
	old := zenodoBase
	defer func() { zenodoBase = old }()
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Write([]byte(`{"id":556,"files":[{"key":"archive.db","links":{"self":"` + "http://example/archive.db" + `"}}]}`))
	}))
	defer srv.Close()
	zenodoBase = srv.URL
	t.Setenv("META_RECORD_ID", "555")
	rec, err := findMeta()
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/records/555/versions/latest" {
		t.Fatalf("expected pinned latest path, got %q", gotPath)
	}
	files := recFiles(rec)
	if files["archive.db"] == "" {
		t.Fatalf("expected archive.db in files, got %v", files)
	}
}
