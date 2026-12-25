// Scheduler tests against an httptest fake CDN with several hosts: a
// slow host, a failing host and bad chunks. Plus the multi-host vs
// single-host benchmark on throttled fake hosts.
package depot

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeHost struct {
	srv      *httptest.Server
	url      string
	requests *int64
	delay    time.Duration
	failAll  bool
	badChunk string // hex id served corruptly on this host only
	chunks   map[string][]byte
	manifest []byte
}

func (f *fakeHost) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(f.requests, 1)
		if f.delay > 0 {
			time.Sleep(f.delay)
		}
		if f.failAll {
			http.Error(w, "boom", 500)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/")
		parts := strings.Split(path, "/")
		if len(parts) >= 2 && parts[0] == "depot" && parts[2] == "manifest" {
			w.Write(f.manifest)
			return
		}
		if len(parts) == 4 && parts[0] == "depot" && parts[2] == "chunk" {
			hex := parts[3]
			enc, ok := f.chunks[hex]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if hex == f.badChunk {
				enc = append([]byte{}, enc...)
				enc[len(enc)-1] ^= 1 // corrupt: checksum fails, retries elsewhere
			}
			w.Write(enc)
			return
		}
		http.NotFound(w, r)
	})
}

func hexOf(id []byte) string { return fmt.Sprintf("%x", id) }

// buildFixtureDepot creates a small depot: files, encrypted chunks and the
// manifest bytes, all from a test key.
func buildFixtureDepot(t testing.TB, key []byte, nfiles, chunksPerFile int) (*Manifest, map[string][]byte) {
	t.Helper()
	var files []File
	encMap := map[string][]byte{}
	var total uint64
	for fi := 0; fi < nfiles; fi++ {
		name := fmt.Sprintf("dir/file%02d.dat", fi)
		var chunks []Chunk
		var content []byte
		var off uint64
		for ci := 0; ci < chunksPerFile; ci++ {
			plain := bytes.Repeat([]byte{byte(fi*16 + ci + 1)}, 4096)
			plain = append(plain, []byte(fmt.Sprintf("-%d-%d-", fi, ci))...)
			container := ZstdCompress(plain)
			iv := make([]byte, 16)
			rand.Read(iv)
			enc, err := EncryptChunk(key, iv, container)
			if err != nil {
				t.Fatal(err)
			}
			id := sha1.Sum(plain)
			c := Chunk{ID: id[:], Checksum: Adler0(plain), Offset: off,
				CompressedLength: uint32(len(enc)), UncompressedLength: uint32(len(plain))}
			chunks = append(chunks, c)
			encMap[hexOf(id[:])] = enc
			content = append(content, plain...)
			off += uint64(len(plain))
		}
		h := sha1.Sum(content)
		files = append(files, File{Name: name, Size: off, FileHash: h[:], Chunks: chunks})
		total += off
	}
	meta := Metadata{DepotID: 11, GID: 777, DiskOriginal: total, UniqueChunks: uint32(len(encMap))}
	raw, err := BuildManifest(meta, files, key, false)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return m, encMap
}

func startHosts(t testing.TB, m *Manifest, encMap map[string][]byte, delays []time.Duration, failIdx int, badIdx int, badChunk string) ([]Host, []*fakeHost) {
	t.Helper()
	var hosts []Host
	var fakes []*fakeHost
	manifestRaw := mustBuild(t, m)
	for i := range delays {
		fh := &fakeHost{requests: new(int64), delay: delays[i], chunks: encMap, manifest: manifestRaw}
		if i == failIdx {
			fh.failAll = true
		}
		if i == badIdx {
			fh.badChunk = badChunk
		}
		fh.srv = httptest.NewServer(fh.handler())
		t.Cleanup(fh.srv.Close)
		fh.url = fh.srv.URL
		fakes = append(fakes, fh)
		hosts = append(hosts, Host{Name: fmt.Sprintf("host%d", i), BaseURL: fh.url})
	}
	return hosts, fakes
}

func mustBuild(t testing.TB, m *Manifest) []byte {
	t.Helper()
	raw, err := BuildManifest(m.Meta, m.Files, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// fetchAll downloads the whole depot and returns its chunks by id.
func fetchAll(t testing.TB, s *Scheduler, m *Manifest, hosts []Host, key []byte) map[string][]byte {
	t.Helper()
	got := map[string][]byte{}
	if err := s.DownloadStream(context.Background(), m, 11, hosts, key, nil, func(id string, data []byte) error {
		got[id] = bytes.Clone(data)
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	if want := len(m.UniqueChunks()); len(got) != want {
		t.Fatalf("got %d chunks, want %d", len(got), want)
	}
	return got
}

func TestSchedulerSlowAndFailingHosts(t *testing.T) {
	key := testKey()
	m, encMap := buildFixtureDepot(t, key, 3, 3)
	var firstID string
	for id := range encMap {
		firstID = id
		break
	}
	hosts, _ := startHosts(t, m, encMap,
		[]time.Duration{80 * time.Millisecond, 0, 0}, 2, 1, firstID)
	s := NewScheduler(NewClient(), SchedulerConfig{InitialConns: 6, MaxConns: 6, MaxPerHost: 4})
	dir := t.TempDir()
	w, err := Preallocate(m, dir)
	if err != nil {
		t.Fatal(err)
	}
	for id, data := range fetchAll(t, s, m, hosts, key) {
		if err := w.Write(id, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if bad, _ := Verify(m, dir); len(bad) != 0 {
		t.Fatalf("verify failed: %v", bad)
	}
}

func TestSchedulerMultiBeatsSingle(t *testing.T) {
	key := testKey()
	m, encMap := buildFixtureDepot(t, key, 8, 8) // 64 chunks
	throttle := []time.Duration{15 * time.Millisecond, 15 * time.Millisecond, 15 * time.Millisecond, 15 * time.Millisecond}
	multiHosts, _ := startHosts(t, m, encMap, throttle, -1, -1, "")
	singleHosts, _ := startHosts(t, m, encMap, []time.Duration{15 * time.Millisecond}, -1, -1, "")
	cfg := SchedulerConfig{InitialConns: 8, MaxConns: 8, MaxPerHost: 4, GrowEvery: time.Hour}
	ms := NewScheduler(NewClient(), cfg)
	start := time.Now()
	fetchAll(t, ms, m, multiHosts, key)
	multi := time.Since(start)
	ss := NewScheduler(NewClient(), SchedulerConfig{InitialConns: 2, MaxConns: 2, MaxPerHost: 2, GrowEvery: time.Hour})
	start = time.Now()
	fetchAll(t, ss, m, singleHosts, key)
	single := time.Since(start)
	t.Logf("multi-host %v vs single-host %v", multi, single)
	if multi*2 >= single {
		t.Fatalf("multi-host should clearly beat single-host: %v vs %v", multi, single)
	}
}

func BenchmarkSingleHost(b *testing.B) {
	key := testKey()
	m, encMap := buildFixtureDepot(b, key, 8, 8)
	hosts, _ := startHosts(b, m, encMap, []time.Duration{5 * time.Millisecond}, -1, -1, "")
	s := NewScheduler(NewClient(), SchedulerConfig{InitialConns: 2, MaxConns: 2, MaxPerHost: 2, GrowEvery: time.Hour})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		fetchAll(b, s, m, hosts, key)
	}
}

func BenchmarkMultiHost(b *testing.B) {
	key := testKey()
	m, encMap := buildFixtureDepot(b, key, 8, 8)
	hosts, _ := startHosts(b, m, encMap, []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}, -1, -1, "")
	s := NewScheduler(NewClient(), SchedulerConfig{InitialConns: 8, MaxConns: 8, MaxPerHost: 4, GrowEvery: time.Hour})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		fetchAll(b, s, m, hosts, key)
	}
}
