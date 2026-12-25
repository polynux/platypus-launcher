package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Library refreshes (protocol 1.27): with ECHO_REFRESH_FILE set, echo's
// library is one only its fake client reads. The file holds when it last did
// (Unix seconds); without it library.list answers -32002. A second file,
// <file>.end, says how the next refresh run ends:
//
//	(none)  the client reads the library: the time is written, then job.done
//	same    job.done, with the library as it was
//	login   job.failed with code -32001: the user has to sign in again
//	crash   like login, from a client that exited with an error
//	fail    job.failed with "the fake client stalled", the client still up
//	silent  the client exits and echo never ends the run
//	hold    the client runs for 30 s and echo never ends the run
//	escape  the spec names a program outside the prefix, and nothing runs
//	wait    the client runs until the file says something else, then that
//
// Echo ends the run after half a second, a moment after the client exited.

func refreshFile() string { return os.Getenv("ECHO_REFRESH_FILE") }

func refreshEnd() string {
	data, _ := os.ReadFile(refreshFile() + ".end")
	return strings.TrimSpace(string(data))
}

// refreshedAt is when the fake client last read the library, or -32002.
func refreshedAt() (int64, error) {
	data, _ := os.ReadFile(refreshFile())
	at, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, &rpcError{Code: codeUnavailable, Message: "Start the Echo client once so Platypus can read your games"}
	}
	return at, nil
}

// clientRefreshSpec answers client.refreshSpec with a stand-in for the hidden
// client, and ends the run as <file>.end says.
func clientRefreshSpec(p params) (any, error) {
	if p.Prefix == "" || p.JobID == "" {
		return nil, &rpcError{Code: -32602, Message: "invalid params: prefix and jobId are required"}
	}
	dir := filepath.Join(p.Prefix, "drive_c", "echo-client")
	if _, err := os.Stat(dir); err != nil {
		return nil, &rpcError{Code: codeUnavailable, Message: "the Echo client isn't set up yet"}
	}
	end := refreshEnd()
	if end == "escape" {
		return map[string]any{"exe": "/bin/sh"}, nil
	}
	client := map[string]string{
		"hold": "exec sleep 30", "fail": "exec sleep 1.5", "crash": "exit 1",
		"wait": "while [ \"$(cat '" + refreshFile() + ".end')\" = wait ]; do sleep 0.05; done",
	}[end]
	if client == "" {
		client = "exec sleep 0.2"
	}
	exe := filepath.Join(dir, "client-refresh-"+p.JobID+".sh")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"+client+"\n"), 0o755); err != nil {
		return nil, err
	}
	go func() {
		for end == "wait" {
			time.Sleep(20 * time.Millisecond)
			end = refreshEnd()
		}
		job := map[string]any{"jobId": p.JobID}
		time.Sleep(500 * time.Millisecond)
		switch end {
		case "", "same":
			if end == "" {
				_ = os.WriteFile(refreshFile(), []byte(fmt.Sprint(time.Now().Unix())), 0o644)
			}
			notify("job.done", job)
		case "login", "crash":
			job["code"], job["error"] = codeAuthRequired, "sign in to Echo again"
			notify("job.failed", job)
		case "fail":
			job["error"] = "the fake client stalled"
			notify("job.failed", job)
		}
	}()
	return withIsolation(map[string]any{"exe": exe}), nil
}
