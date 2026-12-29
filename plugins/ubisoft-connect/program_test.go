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

// startProgram runs a stand-in for a Windows program at that path, in that Wine
// prefix, and returns what ends it.
func startProgram(t *testing.T, prefix, exe string) (end func()) {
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
	cmd.Env = append(os.Environ(), "WINEPREFIX="+prefix)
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

// programRun is a launch of game 635, installed in the client's own games
// folder, that the client said it starts.
type programRun struct {
	t             *testing.T
	sess          *plugtest.Session
	fc            *fakeCore
	prefix        string
	client, games string // the client's folder, and the game's in it
}

// startPlay launches an entry of the game: "" is the default, "1" its settings
// tool.
func startPlay(t *testing.T, choice string, extra map[string]string, setUp ...func(*fakeCore)) programRun {
	t.Helper()
	sess, fc, prefix := stage1Start(t, extra)
	for _, f := range setUp {
		f(fc)
	}
	plantInstalls(t, prefix, map[string]string{"635": `C:\Program Files (x86)\Ubisoft\Ubisoft Game Launcher\games\Game`})
	plantKept(t, sess, prefix, `{"id":"635","title":"Game","state":3,"exes":[{"index":0,"name":"Game"},{"index":1,"name":"Settings"}]}`)
	call(t, sess, "game.launchSpec", map[string]any{"id": "635", "choice": choice}, nil)
	client := filepath.Join(prefix, "drive_c", "Program Files (x86)", "Ubisoft", "Ubisoft Game Launcher")
	p := programRun{t: t, sess: sess, fc: fc, prefix: prefix, client: client, games: filepath.Join(client, "games", "Game")}
	if err := os.MkdirAll(p.games, 0o755); err != nil {
		t.Fatal(err)
	}
	fc.login("r1", "")
	want := 0.0
	if choice == "1" {
		want = 1
	}
	if got := fc.waitSend("MessagePlayGame").Payload["myExeIndex"]; got != want {
		t.Fatalf("myExeIndex = %v, want %v", got, want)
	}
	p.event("MessagePlayStart")
	p.waitStatus("launching")
	return p
}

func (p programRun) event(name string) {
	p.fc.event("r1", name, map[string]any{"myGameId": 635})
}

// program starts one of the game's programs.
func (p programRun) program(name string) (end func()) {
	p.t.Helper()
	return startProgram(p.t, p.prefix, filepath.Join(p.games, name))
}

func (p programRun) waitStatus(want string) {
	p.t.Helper()
	waitFor(p.t, "clientStatus "+want, 10*time.Second, func() bool { state, _ := launchStatus(p.t, p.sess); return state == want })
}

// stays checks that the status is want all along that time, as the core takes
// any other than "running" for the game's end, and that the client is neither
// asked to quit again nor stopped.
func (p programRun) stays(want string, during time.Duration) {
	p.t.Helper()
	asked := p.fc.sendCount("MessageShutdown")
	for deadline := time.Now().Add(during); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		state, label := launchStatus(p.t, p.sess)
		if _, stops := p.fc.counts(); state != want || p.fc.sendCount("MessageShutdown") != asked || stops != 0 {
			p.t.Fatalf("status %s %q, %d more shutdowns, %d stops; want %s and none", state, label, p.fc.sendCount("MessageShutdown")-asked, stops, want)
		}
	}
}

// quits plays the client's quit, which ends the launch with nothing stalled.
func (p programRun) quits() {
	p.t.Helper()
	p.fc.state("r1", "closed", "")
	p.waitStatus("idle")
	if _, label := launchStatus(p.t, p.sess); strings.Contains(label, "MessagePlay") {
		p.t.Errorf("the launch ended with %q, want no stalled step", label)
	}
	if _, stops := p.fc.counts(); stops != 0 {
		p.t.Error("a client that quit was stopped")
	}
}

// The game's programs are looked at right before the client is asked to quit: one
// that shows while the run still waits for the client's library keeps it.
func TestStage1ProgramShowsWhileTheRunSettles(t *testing.T) {
	p := startPlay(t, "", map[string]string{"PLATYPUS_UBISOFT_T_GAME": "0.6", "PLATYPUS_UBISOFT_T_STEP": "8"}, (*fakeCore).manual)
	waitFor(t, "the launch to give up on a session", 5*time.Second, func() bool {
		return strings.Contains(strings.Join(p.fc.logs(), "\n"), "no MessagePlaySessionStarted; asking the client to quit")
	})
	p.program("Game.exe")
	time.Sleep(200 * time.Millisecond)
	p.fc.event("r1", "QueryResultGetConnectGameStateInfo", map[string]any{"myGamesMap": map[string]any{}})
	p.waitStatus("running")
	p.fc.never("MessageShutdown")
}

// A launch the client accepts and then leaves there (it asks something in a
// window nobody sees) ends well before the wait for a session: launches took 16
// to 47 s live. One whose dependencies install, or whose program showed and
// went, still gets the long wait.
func TestStage1LaunchThatNeverStarts(t *testing.T) {
	short := map[string]string{"PLATYPUS_UBISOFT_T_START": "0.6", "PLATYPUS_UBISOFT_T_GAME": "30"}
	p := startPlay(t, "", short)
	p.fc.waitSend("MessageShutdown")
	if state, label := launchStatus(t, p.sess); state != "idle" || !strings.Contains(label, "didn't start the game") || strings.Contains(label, "stalled") {
		t.Errorf("status = %s %q, want why nothing started", state, label)
	}
	p.fc.event("r1", "MessagePlayEnd", map[string]any{"myGameId": 635})
	p.quits()
	if _, label := launchStatus(t, p.sess); !strings.Contains(label, "didn't start the game") {
		t.Errorf("the reason is gone: %q", label)
	}

	p = startPlay(t, "", short)
	p.event("MessageInstallingDependency")
	p.stays("launching", 1500*time.Millisecond)
	p.event("MessagePlayLaunchingGame")
	end := p.program("Game.exe")
	p.waitStatus("running")
	end()
	p.stays("running", 1500*time.Millisecond)
}

// The tool runs while one of its programs does, past the wait for a session.
// Once the last one ended, by itself or closed by "Arrêter" (which the core
// does for a game that runs), the client is asked to quit, and the launch ends
// when it did.
func TestStage1ProgramWithoutSession(t *testing.T) {
	p := startPlay(t, "1", map[string]string{"PLATYPUS_UBISOFT_T_GAME": "3"})
	endLauncher := p.program("Launcher.exe")
	p.waitStatus("running")
	endTool := p.program("bin/SettingsApplication.exe")
	endLauncher()
	p.stays("running", 4*time.Second) // past GAME, and past the wait for another program
	endTool()
	p.fc.waitSend("MessageShutdown")
	p.stays("running", 500*time.Millisecond)
	p.quits()
}

// The default entry's launcher can end long before its game shows (14 s in the
// live trace of docs/research/ubisoft-light-client.md): that ends nothing, and
// the session goes on as without the launcher. A game that never shows leaves
// no idle client.
func TestStage1LauncherBeforeItsGame(t *testing.T) {
	p := startPlay(t, "", nil)
	endLauncher := p.program("Launcher.exe")
	p.waitStatus("running")
	endLauncher()
	p.stays("running", 3*time.Second) // well past GONE
	endGame := p.program("Game.exe")
	p.event("MessagePlaySessionStarted")
	p.stays("running", time.Second)
	endGame()
	p.event("MessagePlaySessionEnded")
	p.waitStatus("idle")
	p.event("MessagePlayEnd")
	p.fc.waitSend("MessageShutdown")
	p.quits()

	p = startPlay(t, "", map[string]string{"PLATYPUS_UBISOFT_T_GAME": "3"})
	endLauncher = p.program("Launcher.exe")
	p.waitStatus("running")
	endLauncher()
	p.stays("running", 2*time.Second)
	p.fc.waitSend("MessageShutdown")
	p.quits()
}

// A client that refuses to quit says that a game runs: the core must not hear
// that it ended. The client is asked again later.
func TestStage1ProgramEndRefused(t *testing.T) {
	p := startPlay(t, "1", map[string]string{"PLATYPUS_UBISOFT_T_GAME": "3"})
	end := p.program("SettingsApplication.exe")
	p.waitStatus("running")
	end()
	p.fc.waitSend("MessageShutdown")
	p.event("MessageShutdownFailedGameRunning")
	p.stays("running", 2*time.Second)
	p.fc.waitSend("MessageShutdown")
	p.quits()
}

// A program that shows while a silent client is asked to quit keeps the client
// from being stopped with the program in it.
func TestStage1ProgramBackDuringShutdown(t *testing.T) {
	p := startPlay(t, "1", nil)
	end := p.program("Launcher.exe")
	p.waitStatus("running")
	end()
	p.fc.waitSend("MessageShutdown")
	end = p.program("SettingsApplication.exe")
	p.stays("running", 3*time.Second) // past SHUTDOWN
	end()
	p.fc.waitSend("MessageShutdown")
	p.quits()
}

// What the client says again about a play without a session doesn't end it for
// the core while its program runs; its end of the play does once it is gone,
// for the default entry too.
func TestStage1ProgramOutlivesThePlayMessages(t *testing.T) {
	p := startPlay(t, "", nil)
	end := p.program("Game.exe")
	p.waitStatus("running")
	p.event("MessagePlayStart")
	p.stays("running", time.Second)
	p.event("MessagePlayEnd")
	p.stays("running", 2*time.Second)
	end()
	p.fc.waitSend("MessageShutdown")
	p.quits()
}

// Once the client announces a session, the game is followed from its word
// alone: its programs' end, before or after the session's, changes nothing.
func TestStage1SessionOverridesPrograms(t *testing.T) {
	p := startPlay(t, "1", nil)
	end := p.program("Game.exe")
	p.waitStatus("running")
	p.event("MessagePlaySessionStarted")
	time.Sleep(300 * time.Millisecond)
	end()
	p.stays("running", 3*time.Second)
	p.program("Game.exe")
	p.event("MessagePlaySessionEnded")
	p.waitStatus("idle")
	p.stays("idle", 3*time.Second)
	p.event("MessagePlayEnd")
	p.fc.waitSend("MessageShutdown")
	p.quits()
}

// The client's own programs and Wine's are no game, even with the game in the
// client's folder, and neither is the game run from another prefix: the launch
// times out as without them.
func TestStage1OtherProgramsAreNoGame(t *testing.T) {
	p := startPlay(t, "1", map[string]string{"PLATYPUS_UBISOFT_T_GAME": "4"})
	startProgram(t, p.prefix, filepath.Join(p.client, "upc.exe"))
	startProgram(t, p.prefix, filepath.Join(p.prefix, "drive_c", "windows", "system32", "explorer.exe"))
	startProgram(t, t.TempDir(), filepath.Join(p.games, "Game.exe"))
	p.stays("launching", 3*time.Second) // the last scan can be 2 s old
	p.fc.waitSend("MessageShutdown")
	if state, label := launchStatus(t, p.sess); state != "idle" || !strings.Contains(label, "didn't start the game") {
		t.Errorf("status = %s %q, want idle with what never came", state, label)
	}
	p.fc.state("r1", "closed", "")
}

// The install scripts and dependency installers of a first launch run from the
// game's folder too, one after the other: they are no game, whether the client
// tells of them before or after they show, and their end asks nothing of it.
func TestStage1DependenciesAreNoGame(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		seenFirst     bool
	}{
		{"script told first", "MessageRunningInstallScript", false},
		{"dependency told first", "MessageInstallingDependency", false},
		{"dependency seen first", "MessageInstallingDependency", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := startPlay(t, "1", nil)
			if !tc.seenFirst {
				p.fc.event("r1", tc.message, nil)
			}
			end := p.program("_CommonRedist/vcredist_x64.exe")
			status := "launching"
			if tc.seenFirst {
				status = "running" // the core heard it: taking it back would end the game
				p.waitStatus(status)
				p.fc.event("r1", tc.message, nil)
			}
			p.stays(status, 2500*time.Millisecond)
			end()
			p.stays(status, 1500*time.Millisecond)
			p.event("MessagePlayLaunchingGame")
			p.program("SettingsApplication.exe")
			p.waitStatus("running")
			p.quits()
		})
	}
}

// A client that tells of an install script and never that it launches the game:
// the programs are followed again once it said nothing of an install for a
// while. Until then the client isn't asked to quit under one that runs.
func TestStage1InstallNeverSaidOver(t *testing.T) {
	p := startPlay(t, "1", map[string]string{"PLATYPUS_UBISOFT_T_INSTALL": "3"})
	p.fc.event("r1", "MessageRunningInstallScript", nil)
	end := p.program("SettingsApplication.exe")
	p.stays("launching", 1500*time.Millisecond)
	p.waitStatus("running")
	end()
	p.fc.waitSend("MessageShutdown")
	p.quits()

	p = startPlay(t, "1", map[string]string{"PLATYPUS_UBISOFT_T_GAME": "2"})
	p.fc.event("r1", "MessageRunningInstallScript", nil)
	end = p.program("SettingsApplication.exe")
	p.waitStatus("running") // past GAME
	p.stays("running", 3*time.Second)
	if n := p.fc.sendCount("MessageShutdown"); n != 0 {
		t.Fatalf("the client was asked to quit %d times while a program of the game's runs", n)
	}
	end()
	p.fc.waitSend("MessageShutdown")
	p.quits()
}
