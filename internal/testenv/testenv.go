// Package testenv labels the test suites (issue #40): slow integration
// tests and network tests are opt-in, and the default run touches neither.
//
// Slow tests (real plugin processes, Python plugins, full protocol
// conformance suites, download pacing, long polling timeouts) call
// RequireSlow: they skip unless PLATYPUS_TEST_SLOW=1.
//
// Network tests (dialing non-loopback hosts) call RequireNetwork: they
// skip unless PLATYPUS_TEST_NETWORK=1.
//
// The default run is guarded: importing this package makes
// http.DefaultTransport refuse non-loopback addresses, so a test that sneaks
// in a real network call fails fast with a clear message instead of hanging
// on the network. Every Go test binary in this repo imports this package from
// a testenv_guard_test.go file, so the guard holds suite-wide.
//
// Build compiles the programs tests run, such as the echo plugin.
package testenv

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
)

// Slow reports whether slow integration tests are enabled.
func Slow() bool { return os.Getenv("PLATYPUS_TEST_SLOW") == "1" }

// Network reports whether network tests are enabled.
func Network() bool { return os.Getenv("PLATYPUS_TEST_NETWORK") == "1" }

// RequireSlow skips the test unless PLATYPUS_TEST_SLOW=1. Slow tests run
// real plugin processes (Python plugins, full conformance suites,
// download pacing) and don't belong in the default run.
func RequireSlow(t *testing.T) {
	t.Helper()
	if !Slow() {
		t.Skip("slow test: rerun with PLATYPUS_TEST_SLOW=1")
	}
}

// RequireNetwork skips the test unless PLATYPUS_TEST_NETWORK=1, the run
// without the guard below.
func RequireNetwork(t *testing.T) {
	t.Helper()
	if !Network() {
		t.Skip("network test: rerun with PLATYPUS_TEST_NETWORK=1")
	}
}

func init() {
	if !Network() {
		http.DefaultTransport = guardTransport{http.DefaultTransport}
	}
}

// guardTransport refuses anything that isn't loopback, so the default suite
// can never touch the real network: a violation fails fast instead of hanging
// on a dial timeout.
type guardTransport struct{ base http.RoundTripper }

func (g guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !isLoopbackHost(req.URL.Hostname()) {
		return nil, fmt.Errorf("testenv: non-loopback HTTP %s %s refused in the default run "+
			"(gate the test behind testenv.RequireNetwork or point it at a localhost fake)",
			req.Method, req.URL.Redacted())
	}
	return g.base.RoundTrip(req)
}

func isLoopbackHost(host string) bool {
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		return ip.IsLoopback()
	}
	return false
}
