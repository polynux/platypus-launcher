package clientns

import (
	"os"
	"testing"
)

// The teardown signals every process in the helper's namespaces, so it
// must refuse anything that isn't a private pair. These checks only read
// /proc: they never send a signal.
func TestTeardownOnlyInsideAPrivateNamespace(t *testing.T) {
	for _, c := range []struct {
		name                         string
		net, user, coreNet, coreUser string
		want                         bool
	}{
		{"private pair", "net:[2]", "user:[2]", "net:[1]", "user:[1]", true},
		{"host network", "net:[1]", "user:[2]", "net:[1]", "user:[1]", false},
		{"host users", "net:[2]", "user:[1]", "net:[1]", "user:[1]", false},
		{"no namespace at all", "net:[1]", "user:[1]", "net:[1]", "user:[1]", false},
		{"core ids missing", "net:[2]", "user:[2]", "", "", false},
		{"self unreadable", "", "", "net:[1]", "user:[1]", false},
	} {
		if got := decidePrivate(c.net, c.user, c.coreNet, c.coreUser); got.ok != c.want {
			t.Errorf("%s: ok = %v, want %v", c.name, got.ok, c.want)
		}
	}
	// A helper run without unshare shares the core's namespaces (here,
	// this test process's), or got no ids: there is nothing it may stop.
	net, _ := os.Readlink("/proc/self/ns/net")
	user, _ := os.Readlink("/proc/self/ns/user")
	for _, args := range [][]string{{net, user}, nil, {"", ""}} {
		ns := readPrivateNS(args)
		if ns.ok {
			t.Fatalf("core ids %q: the host reads as private: %+v", args, ns)
		}
		if got := namespaceMembers(ns); got != nil {
			t.Fatalf("would stop %v outside a private namespace", got)
		}
	}
}
