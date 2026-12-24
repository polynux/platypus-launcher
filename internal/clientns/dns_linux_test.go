package clientns

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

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
// Ubuntu default): the isolated client still resolves through it, and has
// no capabilities the helper needed to get there. It needs a sandbox where
// the stub's port is free, with the host's resolv.conf.
func TestIsolatedClientReachesAStubResolver(t *testing.T) {
	requireIsolation(t)
	raw, _ := os.ReadFile(hostResolvConf)
	if _, ok := stubResolvConf(string(raw)); !ok {
		t.Skip("the host's resolver isn't a loopback stub")
	}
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

	r := startFakeClient(t, freePort(t), nil, false)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	v, err := r.b.Call(ctx, "dns", nil, 10*time.Second)
	if err != nil {
		t.Fatalf("dns: %v\nlog:\n%s", err, r.log)
	}
	var got struct{ Answer, CapEff, CapAmb string }
	if err := json.Unmarshal(v, &got); err != nil {
		t.Fatal(err)
	}
	if got.Answer != "answer to q" {
		t.Errorf("the client's DNS query: %q, want the host resolver's answer\nlog:\n%s", got.Answer, r.log)
	}
	if os.Getuid() != 0 && strings.Trim(got.CapEff+got.CapAmb, "0") != "" {
		t.Errorf("the client has capabilities: effective %s, ambient %s", got.CapEff, got.CapAmb)
	}
	if left, _ := os.ReadFile(hostResolvConf); string(left) != string(raw) {
		t.Error("the host's resolv.conf changed")
	}
}

// askDNS sends one datagram to the first resolver of this mount
// namespace's resolv.conf, and reads the process's capabilities.
func askDNS() map[string]string {
	out := map[string]string{}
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
	status, _ := os.ReadFile("/proc/self/status")
	for _, line := range strings.Split(string(status), "\n") {
		if name, v, ok := strings.Cut(line, ":"); ok && (name == "CapEff" || name == "CapAmb") {
			out[name] = strings.TrimSpace(v)
		}
	}
	return out
}
