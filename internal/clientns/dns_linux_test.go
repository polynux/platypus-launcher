package clientns

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// noTmpfsEnv has the helper fail to cover the resolver's folder.
const noTmpfsEnv = "PLATYPUS_TEST_NO_TMPFS"

func init() {
	if os.Getenv(noTmpfsEnv) != "" {
		mountTmpfs = func(string) error { return syscall.EPERM }
	}
}

func TestStubResolvConf(t *testing.T) {
	for _, tc := range []struct {
		name, in, out string
		ok            bool
	}{
		{"systemd-resolved", "# stub\nnameserver 127.0.0.53\noptions edns0 trust-ad\nsearch lan\n",
			"# stub\nnameserver 169.254.1.1\noptions edns0 trust-ad\nsearch lan\n", true},
		{"two stubs", "nameserver 127.0.0.53\nnameserver 127.0.1.1\nnameserver 9.9.9.9\n",
			"nameserver 169.254.1.1\nnameserver 9.9.9.9\n", true},
		{"IPv6 first", "nameserver fd00::1\nnameserver 127.0.0.53\n",
			"nameserver fd00::1\nnameserver 169.254.1.1\n", true},
		{"reachable", "nameserver 192.168.1.1\nnameserver 127.0.0.53\n", "", false},
		{"127.0.0.1", "nameserver 127.0.0.1\n", "", false},
		{"none", "search lan\n", "", false},
	} {
		out, ok := stubResolvConf(tc.in)
		if ok != tc.ok || (ok && out != tc.out) {
			t.Errorf("%s: %q, %v; want %q, %v", tc.name, out, ok, tc.out, tc.ok)
		}
	}
}

// The host's resolver is a stub on its loopback (systemd-resolved, the
// Ubuntu default): the isolated client still resolves through it, even once
// the host replaced its resolv.conf by rename, and neither it nor its helper
// keeps a capability needed to get there. Nothing shows on the host. It needs
// a sandbox where the stub's port and the resolver's folder are the test's
// (docs/testing.md).
func TestIsolatedClientReachesAStubResolver(t *testing.T) {
	t.Run("folder covered", func(t *testing.T) { testStubResolver(t, true) })
	// The folder can't be covered: the file is, until the host replaces it.
	t.Run("file covered", func(t *testing.T) {
		t.Setenv(noTmpfsEnv, "1")
		testStubResolver(t, false)
	})
}

func testStubResolver(t *testing.T, covered bool) {
	requireIsolation(t)
	raw, _ := os.ReadFile(hostResolvConf)
	if _, ok := stubResolvConf(string(raw)); !ok {
		t.Skip("the host's resolver isn't a loopback stub")
	}
	target, err := filepath.EvalSymlinks(hostResolvConf)
	if err != nil {
		t.Fatal(err)
	}
	next := target + ".platypus-test"
	if err := os.WriteFile(next, raw, 0o644); err != nil {
		t.Skipf("the host's resolver isn't the test's to change: %v", err)
	}
	defer os.Remove(next)
	addr := ""
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "nameserver" && strings.HasPrefix(f[1], "127.") {
			addr = net.JoinHostPort(f[1], "53")
			break
		}
	}
	stub, err := net.ListenPacket("udp4", addr)
	if err != nil {
		t.Skipf("can't stand in for the host's resolver: %v", err)
	}
	defer stub.Close()
	go func() {
		b := make([]byte, 512)
		for {
			n, from, err := stub.ReadFrom(b)
			if err != nil {
				return
			}
			_, _ = stub.WriteTo(append([]byte("answer to "), b[:n]...), from)
		}
	}()

	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	mounts, _ := os.ReadFile("/proc/self/mountinfo")
	r := startFakeClient(t, freePort(t), nil, false)
	if left, _ := filepath.Glob(filepath.Join(tmp, "platypus-resolv-*")); len(left) != 0 {
		t.Errorf("Start left %v behind", left)
	}
	if now, _ := os.ReadFile("/proc/self/mountinfo"); string(now) != string(mounts) {
		t.Errorf("the run's mounts reached the host:\n%s", now)
	}
	if left, _ := os.ReadFile(hostResolvConf); string(left) != string(raw) {
		t.Error("the host's resolv.conf changed")
	}
	ask := func() (got struct {
		Answer string
		Caps   map[string]string
	}) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		v, err := r.b.Call(ctx, "dns", nil, 10*time.Second)
		if err != nil {
			t.Fatalf("dns: %v\nlog:\n%s", err, r.log)
		}
		if err := json.Unmarshal(v, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := ask()
	if got.Answer != "answer to q" {
		t.Errorf("the client's DNS query: %q, want the host resolver's answer\nlog:\n%s", got.Answer, r.log)
	}

	if err := os.Rename(next, target); err != nil {
		t.Fatal(err)
	}
	if covered && slices.Contains(resolverDirs, filepath.Dir(target)) {
		if again := ask(); again.Answer != "answer to q" {
			t.Errorf("once the host replaced its resolv.conf: %q, want the resolver's answer still", again.Answer)
		}
	} else {
		deadline := time.Now().Add(15 * time.Second)
		for !strings.Contains(r.log.String(), "no DNS any more") {
			if time.Now().After(deadline) {
				t.Fatalf("the log doesn't say the client lost its DNS:\n%s", r.log)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	if os.Getuid() == 0 {
		t.Skip("root keeps its capabilities: run as another uid to check they are dropped (docs/testing.md)")
	}
	if len(got.Caps) != 6 {
		t.Fatalf("capabilities read: %v, want the client's and its helper's", got.Caps)
	}
	for name, set := range got.Caps {
		if strings.Trim(set, "0") != "" {
			t.Errorf("%s = %s, want none", name, set)
		}
	}
}

// askDNS sends one datagram to the first resolver of this mount
// namespace's resolv.conf, and reads the capabilities of the process and of
// the helper, the namespace's PID 1.
func askDNS() map[string]any {
	out := map[string]any{}
	raw, _ := os.ReadFile(hostResolvConf)
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		c, err := net.DialTimeout("udp", net.JoinHostPort(f[1], "53"), time.Second)
		if err != nil {
			out["answer"] = err.Error()
			break
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = c.Write([]byte("q"))
		b := make([]byte, 512)
		n, err := c.Read(b)
		out["answer"] = string(b[:n])
		if err != nil {
			out["answer"] = err.Error()
		}
		break
	}
	caps := map[string]string{}
	for who, pid := range map[string]string{"client": "self", "helper": "1"} {
		status, _ := os.ReadFile("/proc/" + pid + "/status")
		for _, line := range strings.Split(string(status), "\n") {
			if name, v, ok := strings.Cut(line, ":"); ok && (name == "CapPrm" || name == "CapEff" || name == "CapAmb") {
				caps[who+" "+name] = strings.TrimSpace(v)
			}
		}
	}
	out["caps"] = caps
	return out
}
