package core

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStrOr(t *testing.T) {
	if strOr(nil, "x") != "x" {
		t.Fatal("nil")
	}
	if strOr("", "x") != "x" {
		t.Fatal("empty")
	}
	if strOr("y", "x") != "y" {
		t.Fatal("value")
	}
}

func TestForkHasUniqueCommits_NoParent(t *testing.T) {
	info := map[string]any{"fork": true, "full_name": "u/repo", "default_branch": "main"}
	if !ForkHasUniqueCommits(info, 2) {
		t.Fatal("no parent info should keep fork")
	}
}

func TestSafeExtract(t *testing.T) {
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "t.tar.gz")
	f, _ := os.Create(tarPath)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	body := []byte("hello")
	tw.WriteHeader(&tar.Header{Name: "a/b.txt", Mode: 0644, Size: int64(len(body))})
	tw.Write(body)
	tw.Close()
	gz.Close()
	f.Close()

	dest := filepath.Join(dir, "out")
	if err := SafeExtract(tarPath, dest); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dest, "a/b.txt"))
	if err != nil || string(b) != "hello" {
		t.Fatalf("got %q %v", b, err)
	}
}

func TestSafeExtract_RejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "bad.tar.gz")
	f, _ := os.Create(tarPath)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	body := []byte("x")
	tw.WriteHeader(&tar.Header{Name: "../evil.txt", Mode: 0644, Size: int64(len(body))})
	tw.Write(body)
	tw.Close()
	gz.Close()
	f.Close()
	if err := SafeExtract(tarPath, filepath.Join(dir, "out")); err == nil {
		t.Fatal("expected error")
	}
}

func TestFamilyLocker_SameNameSerializes(t *testing.T) {
	var l FamilyLocker
	var n int
	done := make(chan struct{})
	go func() {
		unlock := l.Lock("a")
		n++
		time.Sleep(20 * time.Millisecond)
		n++
		unlock()
		close(done)
	}()
	time.Sleep(5 * time.Millisecond)
	unlock := l.Lock("a")
	if n != 2 {
		t.Fatalf("expected 2, got %d", n)
	}
	unlock()
	<-done
}
