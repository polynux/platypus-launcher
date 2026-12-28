// The core: the App without a window. The UI shell (the desktop app, see
// apps/desktop/)
// spawns this binary and talks to it over stdio: JSON-RPC 2.0, one object per
// line (internal/corerpc). Build it with
// `go build -o platypus-core ./cmd/platypus-core` (no GTK/WebKit linked).
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"

	"platypus/internal/app"
	"platypus/internal/clientns"
	"platypus/internal/corerpc"
	"platypus/internal/paths"
)

// version is the app's version (the root package.json), set at link time by
// apps/desktop/scripts/package.mjs; any other build says "dev".
var version = "dev"

// usernsProbeArg runs this binary as AppRun's sandbox check and nothing else.
const usernsProbeArg = "userns-probe"

func main() {
	// The isolated client helper (protocol 1.26) is this binary run inside
	// the client's namespace: it speaks to the core over its own stdin and
	// stdout, so it starts before anything below touches them.
	if len(os.Args) > 1 && os.Args[1] == clientns.HelperArg {
		os.Exit(clientns.HelperMain(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == usernsProbeArg {
		os.Exit(usernsProbe(os.Args[2:]))
	}

	// Close everything the shell leaked before the runtime opens its own
	// fds (netpoll's epoll, signal pipes): at this point only 0/1/2 plus
	// inherited fds exist (verified with fifty held open). No close_range:
	// /proc is a given on Linux and keeps this portable across arches and
	// older kernels.
	closeInheritedFds()

	// Stdout carries the protocol and nothing else: keep our own handle on it
	// and point fd 1 at stderr, so a stray print can't corrupt the stream.
	// Close-on-exec on the duplicate: plugins and games the core spawns must
	// not inherit the protocol fd (Go's os/exec only closes close-on-exec
	// fds, and a child holding our stdout open would stall EOF and could
	// inject stream lines).
	proto, err := protocolFile()
	if err != nil {
		fatal(err)
	}

	// Folders resolve once, from the environment (issue #41). The shell
	// passes PLATYPUS_* through when it spawns the core.
	cfg := paths.Resolve()
	a := app.NewAppWithOptions(app.Options{
		DataDir: cfg.DataDir, CacheDir: cfg.CacheDir, PluginsDir: cfg.PluginsDir, Home: cfg.Home,
	})
	srv := corerpc.New(a)
	app.SetHost(a, coreHost{srv: srv})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	art, err := serveArt(a)
	if err != nil {
		fatal(err)
	}
	srv.Info = map[string]any{"artURL": art.url, "artToken": art.token, "version": version}
	logf("info", "platypus-core %s (core protocol %s)", version, corerpc.Protocol)
	srv.OnInitialize = func() error {
		app.Startup(a, ctx)
		return nil
	}

	// SIGTERM/SIGINT end the stream like the shell closing our stdin does.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, shutdownSignals()...)
	go func() {
		<-sig
		_ = os.Stdin.Close()
	}()

	if err := srv.Serve(os.Stdin, proto); err != nil {
		fmt.Fprintln(os.Stderr, "core: reading the shell:", err)
	}
	app.Shutdown(a, ctx)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "core:", err)
	os.Exit(1)
}

// coreHost is the host of the Electron shell: events are notifications, the
// native dialogs are requests the shell answers, logs go to stderr (the shell
// forwards them).
type coreHost struct {
	srv *corerpc.Server
}

var _ app.Host = coreHost{}

func (h coreHost) Emit(event string, data ...any) {
	var payload any
	if len(data) > 0 {
		payload = data[0]
	}
	_ = h.srv.Notify("event", map[string]any{"name": event, "data": payload})
}

func (coreHost) Infof(format string, args ...any)  { logf("info", format, args...) }
func (coreHost) Warnf(format string, args ...any)  { logf("warn", format, args...) }
func (coreHost) Errorf(format string, args ...any) { logf("error", format, args...) }

func logf(level, format string, args ...any) {
	fmt.Fprintf(os.Stderr, level+" "+format+"\n", args...)
}

func (h coreHost) OpenFile(d app.FileDialog) (string, error) {
	var path string
	err := h.srv.Call(context.Background(), "dialog.openFile", d, &path)
	return path, err
}

func (h coreHost) OpenDirectory(d app.DirectoryDialog) (string, error) {
	var path string
	err := h.srv.Call(context.Background(), "dialog.openDirectory", d, &path)
	return path, err
}

// OpenPath and OpenURL are the shell's default handler and browser: the
// core never runs a desktop opener itself.
func (h coreHost) OpenPath(path string) error {
	return h.srv.Call(context.Background(), "host.openPath", path, nil)
}

func (h coreHost) OpenURL(url string) error {
	return h.srv.Call(context.Background(), "host.openURL", url, nil)
}

type artServer struct{ url, token string }

// serveArt serves the store plugins' local art (including the bundled Steam
// plugin's library cache files), the user's custom art, the store plugin
// logos and the data-plugin theme assets over HTTP
// on 127.0.0.1, for the shell's art protocol to fetch from. Every request must
// carry this run's random token, so another local process can't read the art
// (or probe the file paths) through the port.
func serveArt(a *app.App) (artServer, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return artServer{}, err
	}
	token := hex.EncodeToString(b)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return artServer{}, err
	}
	handler := app.PluginArt(a, app.ThemeArt(a, app.PluginGameArt(a, app.CustomArt(a, http.NotFoundHandler()))))
	go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Platypus-Token")), []byte(token)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	return artServer{url: "http://" + l.Addr().String(), token: token}, nil
}
