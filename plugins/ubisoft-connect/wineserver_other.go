//go:build !linux

package main

import "errors"

// wineserverRunning: the lock check needs Linux; elsewhere the prefix is
// never edited.
func wineserverRunning(string) (bool, error) {
	return true, errors.New("the wineserver check needs Linux")
}
