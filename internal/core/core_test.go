package core

import "testing"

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
