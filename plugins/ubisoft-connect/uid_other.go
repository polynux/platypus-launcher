//go:build !unix

package main

import "os"

// ownedByMe: there is no /proc to scan outside Unix.
func ownedByMe(os.FileInfo) bool { return false }
