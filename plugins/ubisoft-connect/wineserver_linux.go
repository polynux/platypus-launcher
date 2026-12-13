//go:build linux

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// hookWineTmp overrides the folder Wine keeps its server sockets in (tests
// only; Wine always uses /tmp).
const hookWineTmp = "PLATYPUS_UBISOFT_WINE_TMP"

// wineserverRunning reports whether a wineserver serves this Wine prefix.
// Wine's server folder is /tmp/.wine-<uid>/server-<dev>-<inode> of the
// prefix directory, and a live wineserver holds a write lock on byte 0 of
// its `lock` file there; a stale folder holds no lock. The check sees
// wineservers started in Platypus's isolated client runs too: they share
// /tmp and the uid.
func wineserverRunning(winePrefix string) (bool, error) {
	fi, err := os.Stat(winePrefix)
	if err != nil {
		return false, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return true, errors.New("can't read the prefix's device and inode")
	}
	root := os.Getenv(hookWineTmp)
	if root == "" {
		root = "/tmp"
	}
	lock := fmt.Sprintf("%s/.wine-%d/server-%x-%x/lock", root, os.Getuid(), uint64(st.Dev), uint64(st.Ino))
	f, err := os.Open(lock)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	defer f.Close()
	fl := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: 0, Len: 1}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &fl); err != nil {
		return true, err
	}
	return fl.Type != syscall.F_UNLCK, nil
}
