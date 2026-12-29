//go:build !windows

// platypus-hide only works in the client's Wine prefix (main_windows.go).
// This stub lets `go build ./...` pass elsewhere.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "platypus-hide: build it with GOOS=windows GOARCH=386 (plugins/install.sh does)")
	os.Exit(2)
}
