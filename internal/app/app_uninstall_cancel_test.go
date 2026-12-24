package app

import (
	"context"
	"os"
	"testing"
	"time"

	"platypus/internal/jobs"
	"platypus/internal/types"
)

// Canceling an uninstall while its save backup still runs keeps the game.
func TestCancelDuringTheUninstallBackupKeepsTheGame(t *testing.T) {
	e := backupsEnv(t)
	installed := e.installedTiny(t)
	entered, release, left := make(chan struct{}), make(chan struct{}), make(chan struct{})
	e.a.backupGateForTests = func(context.Context, types.Game, string, bool) (types.SaveGate, error) {
		defer close(left)
		close(entered)
		<-release // a big save folder being zipped
		return types.SaveGate{}, nil
	}
	j, err := e.a.UninstallGame(installed)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := e.a.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-left
	// The game would be gone within moments of the backup's end.
	for end := time.Now().Add(1500 * time.Millisecond); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(installed.InstallDir); err != nil {
			t.Fatalf("the canceled uninstall deleted the game: %v", err)
		}
	}
	for _, x := range e.a.jobs.List() {
		if x.ID == j.ID && x.State != jobs.StateCanceled {
			t.Fatalf("job state = %s", x.State)
		}
	}
}
