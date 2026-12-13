package clientns

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"time"

	"platypus/internal/jsonrpc"
)

// Box is one isolated client run, seen from the core. Cmd is the helper
// process: the caller waits on it (it exits with the client's exit code)
// and stops it like any client command (SIGTERM to its process group: the
// helper then takes the whole namespace down).
type Box struct {
	Cmd *exec.Cmd

	o      Options
	conn   *jsonrpc.Conn
	in     *os.File // the helper's stdin, our end
	out    *os.File // the helper's stdout, our end
	pasta  *exec.Cmd
	pastaW chan struct{} // closed once pasta was reaped
	pid    int
	closed chan struct{}
}

// Pid is the client's pid (the helper's child, inside the namespace).
func (b *Box) Pid() int { return b.pid }

// Done is closed once the run is over: the helper exited, pasta stopped
// and OnClosed returned.
func (b *Box) Done() <-chan struct{} { return b.closed }

// Call runs window[fn](...args) on the bridged page and returns its JSON
// value. timeout also bounds the helper's side. A call made before the
// helper attached waits for the attach, within timeout. Errors are
// *jsonrpc.Error from the helper (-32002: not attached, timed out, closed;
// -32000: the page threw), or jsonrpc.ErrClosed when the client exited
// during the call.
func (b *Box) Call(ctx context.Context, fn string, args []json.RawMessage, timeout time.Duration) (json.RawMessage, error) {
	var res CallResult
	err := b.conn.Call(ctx, "call", callParams{Function: fn, Args: args, TimeoutMs: int(timeout / time.Millisecond)}, &res)
	if err != nil {
		return nil, err
	}
	if len(res.Value) == 0 {
		return json.RawMessage("null"), nil
	}
	return res.Value, nil
}

// Swap navigates the bridged page to the spec's page and returns once it
// loaded.
func (b *Box) Swap(ctx context.Context, timeout time.Duration) error {
	return b.conn.Call(ctx, "swap", callParams{TimeoutMs: int(timeout / time.Millisecond)}, nil)
}

func (b *Box) logf(format string, args ...any) {
	if b.o.Logf != nil {
		b.o.Logf(format, args...)
	}
}
