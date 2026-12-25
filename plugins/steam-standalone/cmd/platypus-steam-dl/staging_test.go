package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"platypus/internal/depot"
)

// An install with several depots shares one staging folder: resuming one
// depot must keep the finished chunks of the others, and delete only its own
// damaged ones.
func TestRestoreStagingKeepsOtherDepotsChunks(t *testing.T) {
	dataDir := t.TempDir()
	plain := func(b byte) []byte { return bytes.Repeat([]byte{b}, 64) }
	chunk := func(b byte) depot.Chunk {
		return depot.Chunk{ID: bytes.Repeat([]byte{b}, 20), Checksum: depot.Adler0(plain(b)), UncompressedLength: 64}
	}
	good, damaged, other := chunk(1), chunk(2), chunk(3)
	saveStagedChunk(dataDir, "job", string(good.ID), plain(1))
	saveStagedChunk(dataDir, "job", string(damaged.ID), plain(9))
	saveStagedChunk(dataDir, "job", string(other.ID), plain(3))

	restore := func(name string, chunks ...depot.Chunk) map[string]bool {
		man := manifestOf(depot.File{Name: name, Size: 64, Chunks: chunks})
		w, err := depot.Preallocate(man, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		skip := map[string]bool{}
		if err := restoreStaging(dataDir, "job", chunkInfo(man), w, skip); err != nil {
			t.Fatal(err)
		}
		return skip
	}
	if skip := restore("first.pak", good, damaged); len(skip) != 1 || !skip[string(good.ID)] {
		t.Errorf("first depot resumed %d chunks, want only the good one", len(skip))
	}
	if _, err := os.Stat(filepath.Join(stagingDir(dataDir, "job"), hexChunk(damaged.ID))); !os.IsNotExist(err) {
		t.Errorf("the damaged chunk stays staged: %v", err)
	}
	if skip := restore("second.pak", other); !skip[string(other.ID)] {
		t.Error("the second depot's finished chunk is gone: it would download again")
	}
}
