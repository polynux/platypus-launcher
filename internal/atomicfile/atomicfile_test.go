package atomicfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteReplacesTheWholeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "file.json")
	for _, step := range []struct {
		write func(string, any) error
		v     any
		want  string
	}{
		{WriteJSON, map[string]int{"a": 1}, "{\n  \"a\": 1\n}\n"},
		{WriteCache, []int{1}, "[1]\n"},
	} {
		if err := step.write(path, step.v); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != step.want {
			t.Fatalf("file = %q, %v; want %q", got, err, step.want)
		}
	}
	onlyFile(t, path)
}

// What can't be written leaves the old file, and no temp file behind.
func TestAFailedWriteKeepsTheOldFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file.json")
	if err := WriteJSON(path, 1); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSON(path, func() {}); err == nil {
		t.Fatal("a value JSON can't hold was written")
	}
	if got, _ := os.ReadFile(path); string(got) != "1\n" {
		t.Fatalf("file = %q, want the old one", got)
	}
	onlyFile(t, path)
	// A folder in the way: the rename fails.
	busy := filepath.Join(t.TempDir(), "busy")
	if err := os.MkdirAll(filepath.Join(busy, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSON(busy, 1); err == nil {
		t.Fatal("a folder was replaced")
	}
	onlyFile(t, busy)
}

func onlyFile(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Fatalf("folder holds %v (%v), want %s alone", entries, err, filepath.Base(path))
	}
}
