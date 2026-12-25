package stores

import (
	"fmt"
	"net/url"
	"strings"

	"platypus/internal/clientns"
	"platypus/internal/plugins"
)

// Isolation is a validated isolation request (protocol 1.26): the client
// runs in a private user and network namespace, its pages driven over its
// DevTools when Bridge is set.
type Isolation struct {
	Bridge *clientns.Bridge
	// PlainWine runs the client with the runner's wine binary, without umu
	// or the Proton script (isolation.wine "plain").
	PlainWine bool
}

// Bounds on what a plugin may hand the bridge.
const (
	maxBridgeTarget   = 2048
	maxBridgeObserver = 256 << 10
	maxBridgePage     = 1 << 20
)

// validateIsolation checks a spec's isolation (protocol 1.26). The only
// network is "private" and the only wine "plain" (or none); the bridge's
// target and page are absolute http(s) URLs, the page under the target so
// calls reach it once swapped.
func validateIsolation(spec *plugins.ClientIsolation, man plugins.Manifest) (*Isolation, error) {
	if spec == nil {
		return nil, nil
	}
	if spec.Network != "private" {
		return nil, fmt.Errorf("%s: unknown isolation network %q (want \"private\")", man.ID, spec.Network)
	}
	if spec.Wine != "" && spec.Wine != "plain" {
		return nil, fmt.Errorf("%s: unknown isolation wine %q (want \"plain\" or none)", man.ID, spec.Wine)
	}
	plain := spec.Wine == "plain"
	b := spec.Bridge
	if b == nil {
		return &Isolation{PlainWine: plain}, nil
	}
	if b.Port < 1 || b.Port > 65535 {
		return nil, fmt.Errorf("%s: bridge port %d is out of range", man.ID, b.Port)
	}
	if !bridgeURL(b.Target) || len(b.Target) > maxBridgeTarget {
		return nil, fmt.Errorf("%s: bridge target %q is not an absolute http(s) URL", man.ID, b.Target)
	}
	if len(b.Observer) > maxBridgeObserver {
		return nil, fmt.Errorf("%s: bridge observer is %d bytes, over %d", man.ID, len(b.Observer), maxBridgeObserver)
	}
	out := &clientns.Bridge{Port: b.Port, Target: b.Target, Observer: b.Observer}
	if p := b.Page; p != nil {
		if !bridgeURL(p.URL) || len(p.URL) > maxBridgeTarget || !strings.HasPrefix(p.URL, b.Target) {
			return nil, fmt.Errorf("%s: bridge page %q is not an absolute URL under the target %q", man.ID, p.URL, b.Target)
		}
		if p.HTML == "" || len(p.HTML) > maxBridgePage {
			return nil, fmt.Errorf("%s: bridge page html is %d bytes (want 1 to %d)", man.ID, len(p.HTML), maxBridgePage)
		}
		out.Page = &clientns.Page{URL: p.URL, HTML: p.HTML}
	}
	return &Isolation{Bridge: out, PlainWine: plain}, nil
}

func bridgeURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
