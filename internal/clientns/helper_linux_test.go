package clientns

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// The helper signals only what it started. Two processes the test starts
// itself survive the run's stop: one outside every namespace, and one that
// joined the run's user and network namespaces from outside (as pasta
// does), so it shares them but not the PID namespace. The client and its
// orphan don't survive. The /proc scan this replaced killed the second.
func TestTeardownSignalsOnlyItsOwnChildren(t *testing.T) {
	requireIsolation(t)
	nsenter, err := exec.LookPath("nsenter")
	if err != nil {
		t.Skip("needs nsenter")
	}
	r := startFakeClient(t, freePort(t), nil, false)
	unshare := r.b.Cmd.Process.Pid
	ns, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", unshare))
	if err != nil {
		t.Fatal(err)
	}
	outside := exec.Command("sleep", "600")
	joined := exec.Command(nsenter, "-t", strconv.Itoa(unshare), "-U", "-n", "--preserve-credentials", "--", "sleep", "600")
	for _, c := range []*exec.Cmd{outside, joined} {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = c.Process.Kill()
			_ = c.Wait()
		})
	}
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(netnsMembers(ns), joined.Process.Pid) {
		if time.Now().After(deadline) {
			t.Fatalf("the joined process never entered %s", ns)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Stop the run the way the core does.
	_ = syscall.Kill(-unshare, syscall.SIGTERM)
	select {
	case <-r.closed:
	case <-time.After(20 * time.Second):
		t.Fatalf("the run never closed\nlog:\n%s", r.log)
	}
	deadline = time.Now().Add(10 * time.Second)
	for {
		members := netnsMembers(ns)
		if slices.Equal(members, []int{joined.Process.Pid}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("namespace members after the stop: %v, want only the joined process %d", members, joined.Process.Pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for name, c := range map[string]*exec.Cmd{"the process outside": outside, "the process that joined": joined} {
		if !alive(c.Process.Pid) {
			t.Errorf("%s (%d) was killed by the run's stop", name, c.Process.Pid)
		}
	}
}
