// Package clientns runs a store's client isolated (protocol 1.26, issue
// #217): in private user, network and PID namespaces (unshare, the current
// uid mapped to itself) whose only network is pasta's outbound path, with
// no inbound port forwards and only DNS reaching the host's loopback. Its
// DevTools stay inside: a helper (PID 1 of the namespace, the platypus-core
// binary run with HelperArg) starts the client, attaches to the DevTools on
// the namespace's own loopback, and talks to the core over its stdin and
// stdout pipe only. No TCP listener and no filesystem socket exist outside
// the namespace. The namespace dies with the client: the helper exits once
// the client exited and what it left is done (bounded), when it's stopped
// and when the core goes away, and the kernel then kills whatever is left
// in the PID namespace. Nothing here
// signals a process the helper didn't start.
package clientns

import (
	"encoding/json"
	"fmt"
	"time"
)

// HelperArg is the argument that turns platypus-core (or a test binary
// that dispatches it) into the namespace helper.
const HelperArg = "__platypus-client-ns"

// Unavailable says why an isolated run can't start on this system: a tool
// missing from PATH, or user namespaces blocked.
type Unavailable struct {
	// Tool is the missing command ("unshare", "pasta"); empty when the
	// tools are there but unprivileged user namespaces are blocked.
	Tool string
	// Detail is the system's own words (unshare's error), for the log.
	Detail string
}

func (u *Unavailable) Error() string {
	if u.Tool != "" {
		return fmt.Sprintf("isolation needs %s, which isn't installed", u.Tool)
	}
	if u.Detail != "" {
		return "isolation needs unprivileged user namespaces, which this system blocks (on Ubuntu, AppArmor does): " + u.Detail
	}
	return "isolation needs unprivileged user namespaces, which this system blocks (on Ubuntu, AppArmor does)"
}

// Options configures one isolated run.
type Options struct {
	// Bridge drives the client's pages over its DevTools; nil runs the
	// client isolated with no bridge.
	Bridge *Bridge
	// OnEvent gets every page event in order, on one goroutine.
	OnEvent func(data string)
	// OnAttached runs each time the helper (re)attaches to the DevTools.
	OnAttached func()
	// OnExited runs once when the client exited by itself, not on a stop:
	// what it left still runs, until OnClosed.
	OnExited func()
	// OnClosed runs once, after the helper exited and pasta stopped.
	OnClosed func()
	// Stop is a command the helper runs inside on a stop, right after it
	// signaled the client, for what the client left to save and quit (Wine's
	// "wineserver -k": a killed server loses the registry's last changes).
	// Without one, that only gets the stop's grace to end by itself.
	Stop []string

	// helper overrides the helper executable (tests); the default is this
	// binary. noNamespace runs the helper without unshare and pasta
	// (driver tests that only exercise the pipe protocol). leftovers
	// overrides leftoverGrace.
	helper      string
	noNamespace bool
	leftovers   time.Duration
}

// CallResult is a bridge call's answer: the page function's JSON value.
type CallResult struct {
	Value json.RawMessage `json:"value"`
}

// The core ⇄ helper pipe speaks JSON-RPC, one object per line: the helper
// says hello once inside its namespaces; the core asks it to start the
// client, then to call and swap; the helper notifies attached, event and
// exited.

// startParams is the core's start request: the client command (its env and
// working dir are the helper's own) and the bridge to drive, if any.
type startParams struct {
	Path   string   `json:"path"`
	Args   []string `json:"args"`
	Bridge *Bridge  `json:"bridge,omitempty"`
	// Stop is Options.Stop.
	Stop []string `json:"stop,omitempty"`
	// NoNetworkWait skips waiting for pasta's route (tests that run the
	// helper outside a namespace).
	NoNetworkWait bool `json:"noNetworkWait,omitempty"`
	// LeftoverMs overrides leftoverGrace (tests).
	LeftoverMs int64 `json:"leftoverMs,omitempty"`
}

// callParams is a call or swap request.
type callParams struct {
	Function  string            `json:"function,omitempty"`
	Args      []json.RawMessage `json:"args,omitempty"`
	TimeoutMs int               `json:"timeoutMs,omitempty"`
}
