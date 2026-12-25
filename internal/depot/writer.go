// Checking an installed depot against its manifest, and two manifests against
// each other.
package depot

import (
	"crypto/sha1"
	"io"
	"os"
	"path/filepath"
	"sort"
)

// Verify checks every file's SHA-1 against FileHash and returns the names
// that mismatch (missing files count as mismatched). Files with no chunks
// (zero-size Steam placeholders, e.g. runtime temp files) carry a hash but
// nothing to check it against, so they are created empty and skipped.
func Verify(m *Manifest, dir string) ([]string, error) {
	var bad []string
	for _, f := range m.Files {
		if f.IsDir() || f.IsSymlink() {
			continue
		}
		if len(f.FileHash) == 0 || len(f.Chunks) == 0 {
			continue
		}
		path := filepath.Join(dir, filepath.FromSlash(f.Name))
		fh, err := os.Open(path)
		if err != nil {
			bad = append(bad, f.Name)
			continue
		}
		// Stream the hash: verify is user-facing now and a big .pak must
		// not sit in RAM whole.
		h := sha1.New()
		_, err = io.Copy(h, fh)
		fh.Close()
		if err != nil {
			bad = append(bad, f.Name)
			continue
		}
		if string(h.Sum(nil)) != string(f.FileHash) {
			bad = append(bad, f.Name)
		}
	}
	return bad, nil
}

// Diff compares old and new manifests for updates: the names in the old one
// that the new one no longer has.
func Diff(oldM, newM *Manifest) []string {
	newFiles := map[string]bool{}
	for _, f := range newM.Files {
		newFiles[f.Name] = true
	}
	oldFiles := map[string]bool{}
	for _, f := range oldM.Files {
		oldFiles[f.Name] = true
	}
	var gone []string
	for name := range oldFiles {
		if !newFiles[name] {
			gone = append(gone, name)
		}
	}
	sort.Strings(gone)
	return gone
}
