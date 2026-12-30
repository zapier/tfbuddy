package vcs

import (
	"slices"
	"testing"
)

// Paths names the files a merge request changes the way its file list does:
// a renamed file at its new path and its old path.
func TestMRChangesPaths(t *testing.T) {
	changes := &MRChanges{Files: []ChangedFile{
		{OldPath: "a/main.tf", NewPath: "a/main.tf"},
		{OldPath: ".gitlab/review.yml", NewPath: "b/review.yml", Renamed: true},
		{OldPath: "c/old.tf", NewPath: "c/old.tf", Deleted: true},
		{OldPath: "d/new.tf", NewPath: "d/new.tf", New: true},
	}}
	want := []string{"a/main.tf", "b/review.yml", ".gitlab/review.yml", "c/old.tf", "d/new.tf"}
	if got := changes.Paths(); !slices.Equal(got, want) {
		t.Errorf("Paths() = %q, want %q", got, want)
	}
}
