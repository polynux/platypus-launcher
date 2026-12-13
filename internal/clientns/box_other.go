//go:build !linux

package clientns

import "os/exec"

// Check reports that isolated runs need Linux namespaces.
func Check() error { return &Unavailable{Detail: "isolated clients need Linux"} }

// Start refuses: isolated runs need Linux namespaces.
func Start(*exec.Cmd, Options) (*Box, error) { return nil, Check() }

// HelperMain has nothing to run outside Linux.
func HelperMain([]string) int { return 1 }
