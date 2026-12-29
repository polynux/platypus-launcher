package main

import (
	"bytes"
	"encoding/json"
	"time"
)

// Bounds for the install/uninstall watch of the visible client (the plugin
// ends its own job from the client's on-disk state), in seconds. Overridden in
// tests.
const (
	watchTimeoutSeconds = 30 * 60.0
	watchPollSeconds    = 0.5

	hookWatchTimeout = "PLATYPUS_UBISOFT_WATCH_TIMEOUT"
	hookWatchPoll    = "PLATYPUS_UBISOFT_WATCH_POLL"
)

// watchStops are the stop channels of the running watches, by jobId (its
// JSON text).
var watchStops = map[string]chan struct{}{}

// snapshot is the client's on-disk install state for one game: the install
// dir it recorded and the cache stamp. The install watch ends on a change from
// it: the client writes the product's InstallDir, or rewrites the catalogue
// cache.
type snapshot struct {
	dir, stamp string
}

func installSnapshot(prefix, app string) snapshot {
	return snapshot{installDir(prefix, app), cacheStamp(prefix)}
}

func seconds(s float64) time.Duration {
	return time.Duration(s * float64(time.Second))
}

// watchJob ends the job from a change in the client's on-disk state,
// observed after the answer was sent: an install completes when the client
// records the game's InstallDir or rewrites the catalogue cache, an uninstall
// when the install key is gone (bounded wait; a readable
// failure on timeout). A canceled watch sends nothing, per the Jobs
// contract.
func watchJob(key string, jobID json.RawMessage, prefix, app, action string, before snapshot, stop chan struct{}) {
	defer func() {
		stateMu.Lock()
		if watchStops[key] == stop {
			delete(watchStops, key)
		}
		stateMu.Unlock()
	}()
	stopped := func() bool {
		select {
		case <-stop:
			return true
		default:
			return false
		}
	}
	deadline := time.Now().Add(seconds(envSeconds(hookWatchTimeout, watchTimeoutSeconds)))
	poll := seconds(envSeconds(hookWatchPoll, watchPollSeconds))
	for time.Now().Before(deadline) {
		if stopped() {
			return
		}
		current := installSnapshot(prefix, app)
		done := current != before
		if action == "uninstall" {
			done = current.dir == ""
		}
		if done {
			notify("job.done", map[string]json.RawMessage{"jobId": jobID})
			return
		}
		select {
		case <-stop:
		case <-time.After(poll):
		}
	}
	if stopped() {
		return
	}
	msg := "Ubisoft Connect didn't report the install of " + app + " in time"
	if action == "uninstall" {
		msg = "timed out waiting for Ubisoft Connect to uninstall " + app
	}
	errText, _ := json.Marshal(msg)
	notify("job.failed", map[string]json.RawMessage{"jobId": jobID, "error": errText})
}

// canonicalJSON is a JSON value in one spelling (the watch's map key).
func canonicalJSON(raw json.RawMessage) (json.RawMessage, bool) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return nil, false
	}
	switch v.(type) {
	case []any, map[string]any:
		return nil, false
	}
	out, err := json.Marshal(v)
	return out, err == nil
}

// startClientCommand answers a job on a game with the clientRun command the
// core runs (protocol 1.23; 1.29 for game.verify). Over an older protocol the
// capability is off: -32601, as if the method didn't exist. Over 1.26, every
// job runs stage 1 when it can: the hidden isolated upc.exe, whose run's
// driver (stage1.go) walks the client's own flow and ends the job. When it
// can't, an install or uninstall keeps the visible uplay:// command, and the
// job ends from a watch of the client's install state; an update, a check or a
// repair is refused with why.
func startClientCommand(p params, action string) (any, error) {
	since := "1.23"
	if action == "verify" {
		since = "1.29"
	}
	if !negotiatedSince(since) {
		return nil, errorf(-32601, "method not found: game."+action)
	}
	if !p.truthy("id") || !p.truthy("jobId") {
		return nil, errorf(-32602, "invalid params: id and jobId are required")
	}
	app, err := p.id("id")
	if err != nil {
		return nil, errorf(-32602, "invalid params: id and jobId are required")
	}
	jobID, ok := canonicalJSON(p["jobId"])
	if !ok {
		return nil, errorf(-32602, "invalid params: jobId must be a string")
	}
	prefix := rememberedPrefix()
	if prefix == "" {
		return nil, errorf(-32602, "invalid params: the client prefix is unknown "+
			"(run client.setup first)")
	}
	hiddenOnly := action == "update" || action == "verify"
	if hiddenOnly {
		if err := s1Refuse(-32000, action+" of "+app); err != nil {
			return nil, err
		}
	}
	if action == "uninstall" && installDir(prefix, app) == "" || hiddenOnly && clientInstallDir(prefix, app) == "" {
		return nil, errorf(-32000, app+" is not installed in Ubisoft Connect")
	}
	var stage1 bool
	if hiddenOnly {
		stage1, err = hiddenStart(prefix)
	} else {
		stage1, err = stage1Start(prefix, action+" of "+app)
	}
	if err != nil {
		return nil, err
	}
	if stage1 {
		if action == "verify" && p.truthy("repair") {
			action = "repair"
		}
		s1AddJob(string(jobID), p["jobId"], app, action, prefix)
		exe, args := stage1Command()
		return clientRunAnswer{
			ClientRun:          clientRun{Exe: exe, Args: args, Isolation: stage1Isolation()},
			ClientOwnsLocation: true,
		}, nil
	}
	// Snapshot the state and register the cancel before answering, so the
	// watch only ends on a change from this answer on and a cancel can
	// never slip in between.
	before := installSnapshot(prefix, app)
	stop := make(chan struct{})
	key := string(jobID)
	stateMu.Lock()
	watchStops[key] = stop
	stateMu.Unlock()
	go watchJob(key, jobID, prefix, app, action, before, stop)
	return answerClientRun(app, action), nil
}

func jobCancel(p params) (any, error) {
	if jobID, ok := canonicalJSON(p["jobId"]); ok {
		s1Cancel(string(jobID))
		stateMu.Lock()
		stop := watchStops[string(jobID)]
		if stop != nil {
			delete(watchStops, string(jobID))
		}
		stateMu.Unlock()
		if stop != nil {
			close(stop)
		}
	}
	return struct{}{}, nil
}
