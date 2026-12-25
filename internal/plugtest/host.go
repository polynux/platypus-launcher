package plugtest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"platypus/internal/jobs"
	"platypus/internal/plugins"
	"platypus/internal/settings"
	"platypus/internal/stores"
	"platypus/internal/types"
)

// Host is Platypus's side of one plugin, wired as the app wires it.
type Host struct {
	Manager *plugins.Manager
	Queue   *jobs.Queue
	Store   *stores.Plugin
	Games   string // the Games folder
	Folder  string // the plugin's install folder
}

// NewHost approves the plugin in root/plugins/<id> and starts its job queue.
// The rest of Platypus's data goes in root too. notified, when set, sees every
// notification the plugin sends, before the queue does.
func NewHost(t *testing.T, root, id string, notified func(method string, params json.RawMessage)) *Host {
	t.Helper()
	st, err := settings.Open(filepath.Join(root, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{Games: filepath.Join(root, "Games")}
	// The plugin starts after the queue is open, so its notifications find it.
	h.Manager = plugins.NewManager(plugins.Options{
		Dir: filepath.Join(root, "plugins"), LogDir: filepath.Join(root, "logs"),
		DataDir: filepath.Join(root, "data"), Settings: st,
		OnNotify: func(id, method string, params json.RawMessage) {
			if notified != nil {
				notified(method, params)
			}
			var u plugins.JobUpdate
			if json.Unmarshal(params, &u) == nil {
				h.Queue.Notify(id, method, u)
			}
		},
		OnExit: func(id string, err error) { h.Queue.PluginExited(id, err) },
	})
	if h.Queue, err = jobs.Open(filepath.Join(root, "jobs.json"), backend{h.Manager}, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go h.Queue.Run(ctx)
	t.Cleanup(func() { cancel(); h.Manager.Shutdown() })

	if _, err := h.Manager.Discover(); err != nil {
		t.Fatal(err)
	}
	if p, _ := h.Manager.Plugin(id); p.Status != plugins.StatusUnapproved {
		t.Fatalf("plugin %s before its approval: %+v", id, p)
	}
	if err := h.Manager.Approve(id); err != nil {
		t.Fatal(err)
	}
	p, _ := h.Manager.Plugin(id)
	if p.Status != plugins.StatusReady {
		t.Fatalf("plugin %s not ready: %+v", id, p)
	}
	h.Folder, _ = h.Manager.InstallFolder(id, h.Games)
	h.Store = stores.NewPlugin(h.Manager, p, func() []string { return h.Manager.Folders(id, h.Games) })
	return h
}

// backend sends the plugin what the app's own does (internal/app/app_jobs.go),
// without the checks the app makes first.
type backend struct{ m *plugins.Manager }

func (b backend) Size(ctx context.Context, j types.Job) (plugins.InstallSize, error) {
	var s plugins.InstallSize
	if j.Kind == jobs.KindWorkshop {
		var items []plugins.WorkshopItem
		err := b.m.Call(ctx, j.Source, "workshop.list", map[string]any{"id": j.StoreGameID}, &items)
		for _, it := range items {
			s.DiskBytes += max(it.SizeBytes, 0)
		}
		s.DownloadBytes = s.DiskBytes
		return s, err
	}
	params := map[string]any{"id": j.StoreGameID}
	if j.Target != nil {
		params["target"] = j.Target
	}
	if j.Options != nil {
		params["options"] = j.Options
	}
	err := b.m.Call(ctx, j.Source, "game.installSize", params, &s)
	return s, err
}

func (b backend) Start(ctx context.Context, j types.Job) error {
	method := "game." + j.Kind
	params := map[string]any{"id": j.StoreGameID, "jobId": j.ID}
	if j.Kind != jobs.KindUninstall {
		params["installDir"] = j.InstallDir
	}
	switch j.Kind {
	case jobs.KindVerify:
		params["repair"] = j.Repair
	case jobs.KindWorkshop:
		method = "workshop.sync"
	case jobs.KindInstall, jobs.KindUpdate:
		if j.Title != "" {
			params["title"] = j.Title
		}
		if j.Target != nil {
			params["target"] = j.Target
		}
		if j.Options != nil {
			params["options"] = j.Options
		}
	}
	return b.m.Call(ctx, j.Source, method, params, nil)
}

func (b backend) Cancel(ctx context.Context, j types.Job) error {
	return b.m.Call(ctx, j.Source, "job.cancel", map[string]any{"jobId": j.ID}, nil)
}

func (b backend) Discard(ctx context.Context, j types.Job) error {
	return b.m.Call(ctx, j.Source, "job.discard", map[string]any{
		"jobId": j.ID, "id": j.StoreGameID, "kind": j.Kind, "installDir": j.InstallDir}, nil)
}

// WaitFor waits until ok says the job is where the test wants it, and fails
// when the job ends without getting there.
func WaitFor(t *testing.T, q *jobs.Queue, jobID, what string, ok func(types.Job) bool) types.Job {
	t.Helper()
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		for _, j := range q.List() {
			switch {
			case j.ID != jobID:
			case ok(j):
				return j
			case Ended(j):
				t.Fatalf("job ended while waiting for %s: %+v", what, j)
			}
		}
	}
	t.Fatalf("job %s never reached %s: %+v", jobID, what, q.List())
	return types.Job{}
}

// WaitState waits until the job is in one of the states.
func WaitState(t *testing.T, q *jobs.Queue, jobID string, states ...string) types.Job {
	t.Helper()
	return WaitFor(t, q, jobID, states[0], func(j types.Job) bool { return slices.Contains(states, j.State) })
}

// Ended says whether the job is done or failed.
func Ended(j types.Job) bool { return j.State == jobs.StateDone || j.State == jobs.StateFailed }

// Downloading says whether the job runs and has bytes.
func Downloading(j types.Job) bool { return j.State == jobs.StateRunning && j.Bytes > 0 }

// CopyFile copies one file, making its folder.
func CopyFile(t *testing.T, src, dst string, mode os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, mode); err != nil {
		t.Fatal(err)
	}
}

// Exists says whether something is at path.
func Exists(path string) bool { _, err := os.Stat(path); return err == nil }
