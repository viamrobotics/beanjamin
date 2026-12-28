package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// An order directory from fetch-order yields its recording and none of its
// plan files.
func TestFindRecordingsInAnOrderDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"001-20261128_101500.000-grinding-move-success.json",
		"070-20261128_102000.000-order_recording.json",
		"replays/latte_abc.json.gz",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := findRecordings([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(dir, "070-20261128_102000.000-order_recording.json"),
		filepath.Join(dir, "replays/latte_abc.json.gz"),
	}
	if !slices.Equal(got, want) {
		t.Errorf("found %v, want %v", got, want)
	}

	if _, err := findRecordings([]string{t.TempDir()}); err == nil {
		t.Error("an empty directory yielded no error")
	}
}

func TestCorpusName(t *testing.T) {
	if got := corpusName("Iced Latte", "5fb95a4c-83f8-4e66"); got != "iced_latte_5fb95a4c" {
		t.Errorf("corpusName = %q", got)
	}
}
