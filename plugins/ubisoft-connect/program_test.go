package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"platypus/internal/plugtest"
)

// A launch entry whose program never talks to the client (a settings tool):
// the client starts it and announces no session, so its processes tell when it
// runs. The programs are copies of the shell named like Windows ones, so they
// show in /proc as Wine's do.

// startProgram runs a stand-in for a Windows program at that path, and returns
// what ends it.
func startProgram(t *testing.T, exe string) (end func()) {
	t.Helper()
	shell, err := os.ReadFile("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(exe)
	if err := os.WriteFile(exe, shell, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-c", "while :; do sleep 0.05; done")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	end = func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	t.Cleanup(end)
	return end
}

// startPlay launches game 635, installed in the client's own games folder,
// until the client says it starts it.
func startPlay(t *testing.T, extra map[string]string) (sess *plugtest.Session, fc *fakeCore, client, games string) {
	t.Helper()
	sess, fc, prefix := stage1Start(t, extra)
	plantInstalls(t, prefix, map[string]string{"635": `C:\Program Files (x86)\Ubisoft\Ubisoft Game Launcher\games\Game`})
	call(t, sess, "game.launchSpec", map[string]any{"id": "635"}, nil)
	client = filepath.Join(prefix, "drive_c", "Program Files (x86)", "Ubisoft", "Ubisoft Game Launcher")
	games = filepath.Join(client, "games", "Game")
	if err := os.MkdirAll(games, 0o755); err != nil {
		t.Fatal(err)
	}
	fc.login("r1", "")
	fc.waitSend("MessagePlayGame")
	fc.event("r1", "MessagePlayStart", map[string]any{"myGameId": 635})
	waitStatus(t, sess, "launching")
	return sess, fc, client, games
}

func waitStatus(t *testing.T, sess *plugtest.Session, want string) {
	t.Helper()
	waitFor(t, "clientStatus "+want, 10*time.Second, func() bool { state, _ := launchStatus(t, sess); return state == want })
}

// The game runs while one of its programs does, past the wait for a session.
// Once the last one ended, by itself or closed by "Arrêter" (which the core
// does for a game that runs), the session ends and the client is asked to
// quit; nothing stops it.
func TestStage1ProgramWithoutSession(t *testing.T) {
	sess, fc, _, games := startPlay(t, map[string]string{"PLATYPUS_UBISOFT_T_GAME": "1"})
	endLauncher := startProgram(t, filepath.Join(games, "Launcher.exe"))
	waitStatus(t, sess, "running")
	endTool := startProgram(t, filepath.Join(games, "bin", "SettingsApplication.exe"))
	endLauncher()
	time.Sleep(2 * time.Second) // past GAME, and past the wait for another program
	if state, _ := launchStatus(t, sess); state != "running" || fc.sendCount("MessageShutdown") != 0 {
		t.Fatalf("status %q, %d shutdowns while a program of the game's runs", state, fc.sendCount("MessageShutdown"))
	}
	endTool()
	fc.waitSend("MessageShutdown")
	if state, label := launchStatus(t, sess); state != "idle" || strings.Contains(label, "MessagePlay") {
		t.Errorf("status = %s %q, want idle without a stalled step", state, label)
	}
	fc.state("r1", "closed", "")
	time.Sleep(200 * time.Millisecond)
	if state, label := launchStatus(t, sess); state != "idle" || strings.Contains(label, "MessagePlay") {
		t.Errorf("status after the run = %s %q, want idle without a stalled step", state, label)
	}
	if _, stops := fc.counts(); stops != 0 {
		t.Error("a client that quit was stopped")
	}
}

// The end is reported before a "Arrêter" that finds no process any more gives
// up on the client and ends its run (the core's noGameWait, 4 s).
func TestStage1ProgramEndReportedInTime(t *testing.T) {
	sess, _, _, games := startPlay(t, map[string]string{"PLATYPUS_UBISOFT_T_PROGRAM": "", "PLATYPUS_UBISOFT_T_GONE": ""})
	end := startProgram(t, filepath.Join(games, "SettingsApplication.exe"))
	waitStatus(t, sess, "running")
	end()
	ended := time.Now()
	waitStatus(t, sess, "idle")
	if took := time.Since(ended); took >= 4*time.Second {
		t.Errorf("the end was reported after %v, want less than the core's 4 s", took)
	}
}

// Once the client announces a session, the game is followed from its word
// alone: its programs' end, before or after the session's, changes nothing.
func TestStage1SessionOverridesPrograms(t *testing.T) {
	sess, fc, _, games := startPlay(t, nil)
	end := startProgram(t, filepath.Join(games, "Game.exe"))
	waitStatus(t, sess, "running")
	fc.event("r1", "MessagePlaySessionStarted", map[string]any{"myGameId": 635})
	time.Sleep(300 * time.Millisecond)
	end()
	time.Sleep(1500 * time.Millisecond)
	if state, _ := launchStatus(t, sess); state != "running" || fc.sendCount("MessageShutdown") != 0 {
		t.Fatalf("status %q, %d shutdowns during the game's session", state, fc.sendCount("MessageShutdown"))
	}
	startProgram(t, filepath.Join(games, "Game.exe"))
	fc.event("r1", "MessagePlaySessionEnded", map[string]any{"myGameId": 635})
	waitStatus(t, sess, "idle")
	time.Sleep(time.Second)
	if state, _ := launchStatus(t, sess); state != "idle" || fc.sendCount("MessageShutdown") != 0 {
		t.Fatalf("status %q, %d shutdowns after the session, before the client's play end", state, fc.sendCount("MessageShutdown"))
	}
	fc.event("r1", "MessagePlayEnd", map[string]any{"myGameId": 635})
	fc.waitSend("MessageShutdown")
	fc.state("r1", "closed", "")
}

// The client's own programs and Wine's are no game, even with the game in the
// client's folder: the launch times out as without them.
func TestStage1ClientAndWineAreNoGame(t *testing.T) {
	sess, fc, client, _ := startPlay(t, map[string]string{"PLATYPUS_UBISOFT_T_GAME": "2"})
	startProgram(t, filepath.Join(client, "upc.exe"))
	startProgram(t, filepath.Join(client, "..", "..", "..", "windows", "system32", "explorer.exe"))
	for fc.sendCount("MessageShutdown") == 0 {
		if state, _ := launchStatus(t, sess); state == "running" {
			t.Fatal("the client or Wine counts as the game")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if state, label := launchStatus(t, sess); state != "idle" || !strings.Contains(label, "MessagePlaySessionStarted") {
		t.Errorf("status = %s %q, want idle with what never came", state, label)
	}
	fc.state("r1", "closed", "")
}

// The dependency installers of a first launch run from the game's folder too,
// one after the other: they are no game, and their end asks nothing of the
// client.
func TestStage1DependenciesAreNoGame(t *testing.T) {
	sess, fc, _, games := startPlay(t, nil)
	fc.event("r1", "MessageInstallingDependency", nil)
	end := startProgram(t, filepath.Join(games, "_CommonRedist", "vcredist_x64.exe"))
	time.Sleep(time.Second)
	if state, _ := launchStatus(t, sess); state != "launching" {
		t.Errorf("status %q while the client installs a dependency, want launching", state)
	}
	end()
	time.Sleep(time.Second)
	if n := fc.sendCount("MessageShutdown"); n != 0 {
		t.Fatal("the client was asked to quit between a dependency and the game")
	}
	fc.event("r1", "MessagePlayLaunchingGame", nil)
	startProgram(t, filepath.Join(games, "SettingsApplication.exe"))
	waitStatus(t, sess, "running")
	fc.state("r1", "closed", "")
	waitStatus(t, sess, "idle")
}
