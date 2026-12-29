package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"platypus/internal/apperr"
	"platypus/internal/jobs"
	"platypus/internal/platform"
	"platypus/internal/plugins"
	"platypus/internal/types"
)

// Discard asks the job's plugin to delete the partial data of a canceled
// download. Plugins own their staging folders; Platypus only checks the install
// folder it names and which job it is about.
func (b jobBackend) Discard(ctx context.Context, j types.Job) error {
	p, ok := b.a.plugins.Plugin(j.Source)
	if !ok || !b.a.plugins.Has(j.Source, "discard") {
		return jobs.ErrDiscardUnsupported
	}
	params, err := discardParamsFor(j, b.a.settings.GamesFolder(), b.a.homeDir())
	if err != nil {
		return err
	}
	if run := b.a.clientRuns.of(j.ID); run != nil {
		run.wait(ctx) // the canceled job's client still quits
	}
	err = b.a.plugins.Call(ctx, j.Source, "job.discard", params, nil)
	if errors.Is(err, plugins.ErrExited) {
		return apperr.New("jobs.discardStopped", fmt.Sprintf("%s stopped while deleting the data", p.Manifest.Name), map[string]string{"name": p.Manifest.Name})
	}
	return err
}

// discardParamsFor builds job.discard's params: the job to forget, what it was
// (a canceled update must never take the installed game with it) and the
// plugin install folder it ran in. The plugin finds the game's own subfolder
// itself. Only installs and updates have downloaded data.
func discardParamsFor(j types.Job, gamesRoot, home string) (map[string]any, error) {
	if !jobs.Downloads(j.Kind) {
		// The others work on the installed game (or the core-owned client
		// prefix): discarding would delete it.
		return nil, jobs.ErrNoData
	}
	if err := checkFolderFor(j.InstallDir, gamesRoot, "clean", home); err != nil {
		return nil, err
	}
	return map[string]any{"jobId": j.ID, "id": j.StoreGameID, "kind": j.Kind, "installDir": j.InstallDir}, nil
}

// checkFolderFor is the guard for every folder Platypus lets a plugin or a move
// write into: anything relative or unclean, the filesystem root, system folders,
// the home folder or a parent of it, and the Games folder itself (a plugin's
// folder is always a subfolder of it, or a folder the user picked on purpose)
// are refused. action ("clean", "move into") names what would be done to it in
// the messages.
func checkFolderFor(dir, gamesRoot, action, home string) error {
	if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return apperr.New("folder.notClean", fmt.Sprintf("refusing to %s %q: not a clean absolute path", action, dir), map[string]string{"path": dir})
	}
	if platform.IsRoot(dir) {
		return apperr.New("folder.root", fmt.Sprintf("refusing to %s the filesystem root", action), nil)
	}
	if platform.IsProtected(dir) {
		return apperr.New("folder.system", fmt.Sprintf("refusing to %s system folder %s", action, dir), map[string]string{"path": dir})
	}
	if home != "" && isHomeOrAbove(dir, home) {
		return apperr.New("folder.home", fmt.Sprintf("refusing to %s your home folder or one above it (%s)", action, dir), map[string]string{"path": dir})
	}
	if root := filepath.Clean(gamesRoot); gamesRoot != "" && dir == root {
		return apperr.New("folder.games", fmt.Sprintf("refusing to %s the Games folder itself (%s)", action, dir), map[string]string{"path": dir})
	}
	return nil
}
