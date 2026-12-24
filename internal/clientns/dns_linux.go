package clientns

import (
	"fmt"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"syscall"
)

// A resolver on the host's loopback, like systemd-resolved's 127.0.0.53, is
// out of the namespace's reach: pasta forwards port 53 of the namespace's
// 127.0.0.1 only, to the host's 127.0.0.1. pasta then answers DNS on
// dnsForward for the host's first IPv4 resolver, and the run gets a
// resolv.conf naming dnsForward, mounted over the host's in its own mount
// namespace. Older pasta versions (Ubuntu 24.04's) map UDP only there.
const (
	hostResolvConf = "/etc/resolv.conf"
	dnsForward     = "169.254.1.1"
	// resolvConfArg gives the helper the resolv.conf to mount.
	resolvConfArg = "--resolv-conf"
)

// stubResolvConf rewrites a resolv.conf for the namespace. ok is false when
// its first IPv4 resolver is reachable from there as it is.
func stubResolvConf(conf string) (out string, ok bool) {
	var lines []string
	seen := false // an IPv4 resolver
	for _, line := range strings.Split(conf, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "nameserver" {
			if ip, err := netip.ParseAddr(f[1]); err == nil && ip.Is4() {
				stub := ip.IsLoopback() && ip != netip.AddrFrom4([4]byte{127, 0, 0, 1})
				switch {
				case !seen && !stub:
					return "", false
				case !seen:
					line = "nameserver " + dnsForward
				case stub:
					continue
				}
				seen = true
			}
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n"), seen
}

// writeStubResolvConf writes the namespace's resolv.conf to a temporary
// file, or returns "" when the host's works there. The caller removes it
// once the helper mounted it.
func writeStubResolvConf() (string, error) {
	raw, err := os.ReadFile(hostResolvConf)
	if err != nil {
		return "", nil // no resolv.conf: 127.0.0.1, which pasta forwards
	}
	conf, ok := stubResolvConf(string(raw))
	if !ok {
		return "", nil
	}
	f, err := os.CreateTemp("", "platypus-resolv-*.conf")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(conf)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// mountResolvConf mounts file over /etc/resolv.conf in the helper's mount
// namespace, then runs the helper again without the capabilities unshare
// kept for this (--keep-caps): neither it nor the client has any after. It
// only returns when something failed.
func mountResolvConf(file string) error {
	// The capabilities a new program gets are the calling thread's.
	runtime.LockOSThread()
	if err := syscall.Mount(file, hostResolvConf, "", syscall.MS_BIND, ""); err != nil {
		return fmt.Errorf("mount %s: %w", hostResolvConf, err)
	}
	const prCapAmbient, prCapAmbientClearAll = 47, 4
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientClearAll, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("drop capabilities: %w", errno)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(exe, []string{os.Args[0], HelperArg}, os.Environ())
}
