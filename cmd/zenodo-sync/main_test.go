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
