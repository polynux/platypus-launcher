//go:build !linux

package main

func usernsProbe([]string) int { return 1 }
