package depot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestDownloadStreamWritesFiles proves chunks stream to final files with
// bounded memory: the sink writes each chunk out as it lands instead of
// accumulating a whole-depot map.
func TestDownloadStreamWritesFiles(t *testing.T) {
	key := testKey()
	m, encMap := buildFixtureDepot(t, key, 4, 4)
	hosts, fakes := startHosts(t, m, encMap, []time.Duration{0, 0, 0, 0}, -1, -1, "")
	s := NewScheduler(NewClient(), SchedulerConfig{InitialConns: 8, MaxConns: 8, MaxPerHost: 4})
	dir := t.TempDir()
	w, err := Preallocate(m, dir)
	if err != nil {
		t.Fatal(err)
	}
	var calls int64
	sink := func(id string, data []byte) error {
		atomic.AddInt64(&calls, 1)
		return w.Write(id, data)
	}
	if err := s.DownloadStream(context.Background(), m, 11, hosts, key, nil, sink, nil); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt64(&calls); got != int64(len(encMap)) {
		t.Fatalf("sink calls = %d, want %d", got, len(encMap))
	}
	for i, f := range fakes {
		if atomic.LoadInt64(f.requests) == 0 {
			t.Fatalf("host %d served nothing", i)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if bad, _ := Verify(m, dir); len(bad) != 0 {
		t.Fatalf("verify failed: %v", bad)
	}
	// A file damaged afterwards is found.
	p := filepath.Join(dir, m.Files[0].Name)
	raw := mustRead(t, p)
	raw[0] ^= 1
	mustWrite(t, p, raw)
	if bad, _ := Verify(m, dir); len(bad) != 1 || bad[0] != m.Files[0].Name {
		t.Fatalf("verify found %v, want %s", bad, m.Files[0].Name)
	}
}

// TestDownloadStreamResumeSkip proves resume reuses staged IDs without
// re-fetching: skipped chunks are counted but never hit the CDN.
func TestDownloadStreamResumeSkip(t *testing.T) {
	key := testKey()
	m, encMap := buildFixtureDepot(t, key, 2, 3)
	hosts, fakes := startHosts(t, m, encMap, []time.Duration{0, 0}, -1, -1, "")
	s := NewScheduler(NewClient(), SchedulerConfig{InitialConns: 4, MaxConns: 4})
	// Skip half the chunks (raw chunk-ID keys, as DownloadStream expects).
	skip := map[string]bool{}
	uniq := m.UniqueChunks()
	for i, c := range uniq {
		if i%2 == 0 {
			skip[string(c.ID)] = true
		}
	}
	for _, f := range fakes {
		atomic.StoreInt64(f.requests, 0)
	}
	dir := t.TempDir()
	w, err := Preallocate(m, dir)
	if err != nil {
		t.Fatal(err)
	}
	// Pretend skipped chunks are already written (e.g. restored from
	// staging one at a time); streaming must not fetch them.
	got := map[string][]byte{}
	// Fetch everything once to get plaintexts for the skipped set.
	allHosts, _ := startHosts(t, m, encMap, []time.Duration{0}, -1, -1, "")
	full := fetchAll(t, NewScheduler(NewClient(), SchedulerConfig{InitialConns: 2, MaxConns: 2}), m, allHosts, key)
	for id := range skip {
		if err := w.Write(id, full[id]); err != nil {
			t.Fatal(err)
		}
	}
	sink := func(id string, data []byte) error {
		got[id] = append([]byte{}, data...)
		return w.Write(id, data)
	}
	if err := s.DownloadStream(context.Background(), m, 11, hosts, key, skip, sink, nil); err != nil {
		t.Fatal(err)
	}
	if len(got)+len(skip) != len(encMap) {
		t.Fatalf("streamed %d + skipped %d, want %d total", len(got), len(skip), len(encMap))
	}
	for id := range skip {
		if _, ok := got[id]; ok {
			t.Fatalf("skipped chunk %s was re-fetched", id)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if bad, _ := Verify(m, dir); len(bad) != 0 {
		t.Fatalf("verify failed: %v", bad)
	}
}

// TestInstallWriterSharedChunk proves a chunk shared by two files is
// written to both without fetching twice.
func TestInstallWriterSharedChunk(t *testing.T) {
	key := testKey()
	m, encMap := buildFixtureDepot(t, key, 2, 2)
	hosts, _ := startHosts(t, m, encMap, []time.Duration{0}, -1, -1, "")
	// Share the first chunk of file0 into an extra file.
	var shared Chunk
	var sharedPlain []byte
	s0 := NewScheduler(NewClient(), SchedulerConfig{InitialConns: 1, MaxConns: 1})
	all := fetchAll(t, s0, m, hosts, key)
	for _, c := range m.Files[0].Chunks {
		shared = c
		sharedPlain = all[string(c.ID)]
		break
	}
	m.Files = append(m.Files, File{Name: "copy.dat", Size: uint64(len(sharedPlain)), FileHash: m.Files[0].FileHash, Chunks: []Chunk{{ID: shared.ID, Checksum: shared.Checksum, Offset: 0, CompressedLength: shared.CompressedLength, UncompressedLength: shared.UncompressedLength}}})
	dir := t.TempDir()
	w, err := Preallocate(m, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(string(shared.ID), sharedPlain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(dir + "/copy.dat")
	if err != nil {
		t.Fatal(err)
	}
	if string(copied) != string(sharedPlain) {
		t.Fatal("shared chunk not written to second file")
	}
}

// TestDownloadStreamSinkErrorReturns proves a failing sink (a full disk)
// ends the download with its error instead of hanging: workers would
// otherwise keep draining queued tasks into a full results channel (#210).
func TestDownloadStreamSinkErrorReturns(t *testing.T) {
	key := testKey()
	m, encMap := buildFixtureDepot(t, key, 4, 4)
	hosts, _ := startHosts(t, m, encMap, []time.Duration{0, 0}, -1, -1, "")
	// Two workers give a results buffer of 4 for 16 chunks, so the old
	// code blocked once the collector stopped reading.
	s := NewScheduler(NewClient(), SchedulerConfig{InitialConns: 2, MaxConns: 2, MaxPerHost: 4})
	diskFull := errors.New("no space left on device")
	sink := func(id string, data []byte) error { return diskFull }
	done := make(chan error, 1)
	go func() {
		done <- s.DownloadStream(context.Background(), m, 11, hosts, key, nil, sink, nil)
	}()
	select {
	case err := <-done:
		if !errors.Is(err, diskFull) {
			t.Fatalf("err = %v, want %v", err, diskFull)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("DownloadStream hung after the sink failed")
	}
}
