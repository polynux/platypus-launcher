package depot

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"
)

// STEAM-10: a stalled body must not leak a reader goroutine, and an
// over-long body must error instead of truncating silently at 64 MiB.
func TestCDNBodyTimeoutNoLeak(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(2 * time.Second) // stall past the test's body timeout
	}))
	defer srv.Close()
	c := NewClient()
	h := Host{Name: "stall", BaseURL: srv.URL}
	time.Sleep(50 * time.Millisecond) // let test servers settle
	before := runtime.NumGoroutine()
	for i := 0; i < 3; i++ {
		_, _ = c.getWithTimeouts(nil, c.url(h, "x"), 5*time.Second, 100*time.Millisecond)
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before+2 {
		t.Fatalf("goroutines leaked: before %d, after %d", before, got)
	}
}

func TestCDNOversizedBodyErrors(t *testing.T) {
	big := make([]byte, (64<<20)+10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(big)
	}))
	defer srv.Close()
	c := NewClient()
	h := Host{Name: "big", BaseURL: srv.URL}
	if _, err := c.getWithTimeouts(nil, c.url(h, "x"), 5*time.Second, 5*time.Second); err == nil {
		t.Fatal("oversized body should error, not truncate")
	}
}

// The short limit is for the server's answer, not for the download: a chunk
// that takes longer to arrive on a slow line still arrives.
func TestSlowBodyOutlivesTheHeaderTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/silent" {
			<-r.Context().Done()
			return
		}
		for range 5 {
			_, _ = w.Write([]byte("chunk"))
			w.(http.Flusher).Flush()
			time.Sleep(60 * time.Millisecond)
		}
	}))
	defer srv.Close()
	c := NewClient()
	data, err := c.getWithTimeouts(context.Background(), srv.URL+"/slow", 100*time.Millisecond, 5*time.Second)
	if err != nil || len(data) != 25 {
		t.Fatalf("slow body: %d bytes, %v", len(data), err)
	}
	_, err = c.getWithTimeouts(context.Background(), srv.URL+"/silent", 100*time.Millisecond, 5*time.Second)
	var he *HostError
	if !errors.As(err, &he) || !he.Timeout {
		t.Fatalf("silent host: %v, want a host timeout", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err = c.getWithTimeouts(ctx, srv.URL+"/silent", 5*time.Second, 5*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled by the caller: %v", err)
	}
}
