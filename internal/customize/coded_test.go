package customize

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"platypus/internal/apperr"
)

// What an image or a title is refused for is said in the UI's language.
func TestRefusalsAreCoded(t *testing.T) {
	dir := t.TempDir()
	file := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var wide bytes.Buffer
	if err := png.Encode(&wide, image.NewGray(image.Rect(0, 0, MaxImageSide+1, 1))); err != nil {
		t.Fatal(err)
	}
	big := file("big.png", nil)
	if err := os.Truncate(big, MaxImageBytes+1); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(dir, "missing.png"):  "customize.image.unreadable",
		dir:                                "customize.image.notFile",
		file("empty.png", nil):             "customize.image.empty",
		file("text.png", []byte("hello")):  "customize.image.badType",
		file("cut.png", wide.Bytes()[:12]): "customize.image.damaged",
		file("wide.png", wide.Bytes()):     "customize.image.tooLarge",
		big:                                "customize.image.tooBig",
	} {
		if _, err := CheckImage(path); apperr.CodeOf(err) != want {
			t.Errorf("%s: %v, want %s", filepath.Base(path), err, want)
		}
	}
	for title, want := range map[string]string{
		strings.Repeat("x", MaxTitleLen+1): "customize.title.tooLong",
		"a\x07b":                           "customize.title.badCharacter",
	} {
		if _, err := cleanTitle("title", title); apperr.CodeOf(err) != want {
			t.Errorf("%q: %v, want %s", title, err, want)
		}
	}
}
