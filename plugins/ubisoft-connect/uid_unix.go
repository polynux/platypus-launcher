//go:build unix

package main

import (
	"os"
	"syscall"
)

// ownedByMe reports whether a /proc entry belongs to this user.
func ownedByMe(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
