// Updates, checks and repairs through the hidden client (issue #10, protocol
// 1.29), with the fake core of stage1_test.go on the other side of the page
// bridge. Message names and fields are those of
// docs/research/ubisoft-light-client.md §4; the values are made up.
package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"platypus/internal/plugins"
	"platypus/internal/plugtest"
	"platypus/internal/types"
)

// ownedStates is the client's library: 111 installed, 635 not. Both have a
// pending patch and auto-patching on, as the client says of games that aren't
// installed too.
func ownedStates(state111 map[string]any) map[string]any {
	game := map[string]any{"myName": "Prince of Persia", "myState": 3, "myInstallationFolder": `C:\Games\PoP`,
		"myHasPendingPatch": true, "myIsAutoPatchEnabled": true, "myIsDownloadNeeded": false}
	for k, v := range state111 {
		game[k] = v
	}
	return map[string]any{"myGamesMap": map[string]any{"111": game,
		"635": map[string]any{"myName": "Assassin's Creed III", "myState": 1, "myInstallationFolder": "",
			"myHasPendingPatch": true, "myIsAutoPatchEnabled": true, "myIsDownloadNeeded": true}}}
}

// listed is game app in library.list.
func listed(t *testing.T, sess *plugtest.Session, app string) plugins.LibraryGame {
	t.Helper()
	var lib plugins.LibraryList
	call(t, sess, "library.list", nil, &lib)
	for _, g := range lib.Games {
		if g.ID == app {
			return g
		}
	}
	t.Fatalf("game %s isn't listed: %+v", app, lib.Games)
	return plugins.LibraryGame{}
}

// updateStart is a stage-1 prefix whose library only the client reads, with
// 111 installed and an update known for it. The user is French.
func updateStart(t *testing.T, extra map[string]string) (*plugtest.Session, *fakeCore, string) {
	t.Helper()
	env := map[string]string{"PLATYPUS_UBISOFT_T_REPLY": "0.6"}
	for k, v := range extra {
		env[k] = v
	}
	sess, fc, prefix := refreshStart(t, env)
	if err := sess.Notify("locale.changed", map[string]string{"locale": "fr-FR"}); err != nil {
		t.Fatal(err)
	}
	plantKept(t, sess, prefix, `{"id":"111","title":"Prince of Persia","state":3,"installDir":"C:\\Games\\PoP","update":true},`+
		`{"id":"635","title":"Assassin's Creed III","state":1}`)
	if err := os.MkdirAll(popDir(prefix), 0o755); err != nil {
		t.Fatal(err)
	}
	fc.library = ownedStates(map[string]any{"myIsAutoPatchEnabled": false})
	return sess, fc, prefix
}

// popDir is where 111 is installed.
func popDir(prefix string) string { return filepath.Join(prefix, "drive_c", "Games", "PoP") }

// begin asks for a job on 111 and signs its run in.
func begin(t *testing.T, sess *plugtest.Session, fc *fakeCore, method, run, jobID string, extra map[string]any) {
	t.Helper()
	params := map[string]any{"id": "111", "jobId": jobID, "installDir": "/games/pop"}
	for k, v := range extra {
		params[k] = v
	}
	var ans plugins.InstallAnswer
	call(t, sess, method, params, &ans)
	wantStage1Run(t, ans)
	fc.login(run, jobID)
}

// quits is the client quitting when asked to.
func (fc *fakeCore) quits(run, jobID string) {
	fc.t.Helper()
	fc.waitSend("MessageShutdown")
	fc.state(run, "closed", jobID)
}

func (fc *fakeCore) never(names ...string) {
	fc.t.Helper()
	for _, name := range names {
		if n := fc.sendCount(name); n != 0 {
			fc.t.Errorf("%s sent %d times: %v", name, n, fc.sendNames())
		}
	}
}

func (fc *fakeCore) noOutcome(jobID string) {
	fc.t.Helper()
	time.Sleep(300 * time.Millisecond)
	if done, failed := fc.jobNotes("job.done", jobID), fc.jobNotes("job.failed", jobID); len(done)+len(failed) != 0 {
		fc.t.Fatalf("%s ended: %s %s", jobID, done, failed)
	}
}

// download plays the start of a download of game 111, as seen live.
func (fc *fakeCore) download(run string) {
	fc.event(run, "MessageGameDownloadAdded", map[string]any{"myDownload": map[string]any{"myId": "111", "myGameId": 111, "myType": "DownloadType_Edison", "myState": 0, "myIsActive": true}})
	fc.event(run, "MessageGameDownloadActiveChanged", map[string]any{"myId": "111"})
	fc.event(run, "MessageGameStateUpdated", map[string]any{"myGameId": 111, "myState": 3, "myIsDownloadNeeded": true})
	fc.event(run, "MessageDownloadStateUpdated", map[string]any{"myId": "111", "myProductId": 111, "myState": 2})
}

func progress(id string, done, total int) map[string]any {
	return map[string]any{"myId": id, "myProgress": map[string]any{"myBytesDownloaded": done, "myBytesToDownload": total, "mySessionBytesPerSecond": 50}}
}

// Every run turns the client's own auto-patching off for the installed games
// that have it on, and reads the setting back. An update shows for an
// installed game only.
func TestRefreshReportsUpdatesAndTurnsAutoPatchOff(t *testing.T) {
	sess, fc, prefix := updateStart(t, nil)
	fc.manual()
	refreshSpec(t, sess, prefix, "refresh-1")
	fc.login("r1", "refresh-1")
	fc.waitSend("QueryGetConnectGameStateInfo")
	fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(nil))
	off := fc.waitSend("MessageEnableGameAutoPatching")
	if payloadNum(off, "myProductId") != 111 || off.Payload["myEnabled"] != false {
		t.Errorf("MessageEnableGameAutoPatching = %+v, want 111 off", off.Payload)
	}
	if asked := fc.waitSend("QueryGetGameAutoPatchSettings"); payloadNum(asked, "myProductId") != 111 {
		t.Errorf("QueryGetGameAutoPatchSettings = %+v, want 111", asked.Payload)
	}
	if swaps, _ := fc.counts(); swaps != 1 {
		t.Error("the setting was sent before the page swap")
	}
	fc.never("MessageShutdown") // it waits for the setting's answer
	fc.event("r1", "QueryResultGetGameAutoPatchSettings", map[string]any{"myProductId": 111, "myEnabled": false})
	fc.quits("r1", "refresh-1")
	fc.waitJobNote("job.done", "refresh-1")
	if n := fc.sendCount("MessageEnableGameAutoPatching"); n != 1 {
		t.Errorf("auto-patching set %d times, want once: the other game isn't installed", n)
	}
	if g := listed(t, sess, "111"); !g.UpdateAvailable || !g.Installed {
		t.Errorf("111 = %+v, want installed with an update", g)
	}
	if g := listed(t, sess, "635"); g.UpdateAvailable || g.Installed {
		t.Errorf("635 = %+v, want no update for a game that isn't installed", g)
	}

	// Off already: nothing to set. Up to date: no update left.
	refreshSpec(t, sess, prefix, "refresh-2")
	fc.login("r2", "refresh-2")
	fc.waitSend("QueryGetConnectGameStateInfo")
	fc.event("r2", "QueryResultGetConnectGameStateInfo", ownedStates(map[string]any{"myHasPendingPatch": false, "myIsAutoPatchEnabled": false}))
	fc.quits("r2", "refresh-2")
	fc.waitJobNote("job.done", "refresh-2")
	if n := fc.sendCount("MessageEnableGameAutoPatching"); n != 1 {
		t.Errorf("auto-patching set again (%d times) though it is off", n)
	}
	if g := listed(t, sess, "111"); g.UpdateAvailable {
		t.Errorf("111 = %+v, want no update left", g)
	}
}

// A client that doesn't take the setting says so in the log, and holds nothing.
func TestAutoPatchThatStaysOn(t *testing.T) {
	sess, fc, prefix := updateStart(t, nil)
	fc.manual()
	refreshSpec(t, sess, prefix, "refresh-1")
	fc.login("r1", "refresh-1")
	fc.waitSend("QueryGetConnectGameStateInfo")
	fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(nil))
	fc.waitSend("QueryGetGameAutoPatchSettings")
	fc.event("r1", "QueryResultGetGameAutoPatchSettings", map[string]any{"myProductId": 111, "myEnabled": true})
	fc.quits("r1", "refresh-1")
	fc.waitJobNote("job.done", "refresh-1")
	if logs := strings.Join(fc.logs(), "\n"); !strings.Contains(logs, "still updates 111 by itself") {
		t.Errorf("the log doesn't say the setting didn't take:\n%s", logs)
	}
}

// An update the client started by itself at sign-in, before the page swap, is
// paused in a run that isn't its job, never canceled, and shows as an update
// to do. The client resuming it (it does after a game session) is paused again.
func TestRefreshPausesAnUpdateTheClientStarted(t *testing.T) {
	for _, how := range []string{"seen at sign-in", "found in the queue"} {
		t.Run(how, func(t *testing.T) {
			sess, fc, prefix := updateStart(t, nil)
			fc.manual()
			refreshSpec(t, sess, prefix, "refresh-1")
			fc.state("r1", "started", "refresh-1")
			fc.state("r1", "attached", "refresh-1")
			if how == "seen at sign-in" {
				fc.download("r1")
			}
			time.Sleep(200 * time.Millisecond)
			fc.never("MessagePauseDownload") // nothing before the sign-in is over
			fc.event("r1", "QueryResultPassAuthenticate", map[string]any{"myIsSuccess": true})
			fc.waitSend("QueryGetDownloadQueue")
			if how == "found in the queue" {
				fc.event("r1", "QueryResultGetDownloadQueue", map[string]any{"myIsPaused": false, "myDownloads": []any{
					map[string]any{"myId": "111", "myGameId": 111, "myState": 2, "myIsActive": true}}})
			}
			fc.waitSend("MessagePauseDownload")
			fc.event("r1", "MessageDownloadStateUpdated", map[string]any{"myId": "111", "myState": 3})
			fc.event("r1", "MessageDownloadResumed", nil)
			fc.event("r1", "MessageDownloadStateUpdated", map[string]any{"myId": "111", "myState": 2})
			fc.waitSend("MessagePauseDownload")
			fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(map[string]any{"myHasPendingPatch": false, "myIsAutoPatchEnabled": false}))
			fc.quits("r1", "refresh-1")
			fc.waitJobNote("job.done", "refresh-1")
			fc.never("MessageCancelDownload", "MessageResumeDownload", "MessageDownloadGame")
			if g := listed(t, sess, "111"); !g.UpdateAvailable {
				t.Errorf("111 = %+v, want the paused update to do", g)
			}
		})
	}
}

// A game being repaired, or found damaged and left so, reads as "downloadable"
// from the client: it stays installed here. One that was never installed (a
// first install cut short looks the same) doesn't become so, and an uninstall
// still counts.
func TestDamagedGameStaysInstalled(t *testing.T) {
	sess, fc, prefix := updateStart(t, nil)
	fc.manual()
	refreshSpec(t, sess, prefix, "refresh-1")
	fc.login("r1", "refresh-1")
	fc.waitSend("QueryGetConnectGameStateInfo")
	fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(map[string]any{"myState": 1, "myIsDownloadNeeded": true,
		"myInstallationFolder": "", "myIsAutoPatchEnabled": false}))
	fc.waitSend("MessageShutdown")
	want := popDir(prefix)
	if g := listed(t, sess, "111"); !g.Installed || g.InstallPath != want {
		t.Errorf("111 = %+v, want it still installed in %s", g, want)
	}
	if g := listed(t, sess, "635"); g.Installed {
		t.Errorf("635 = %+v, want it not installed", g)
	}
	fc.event("r1", "MessageGameStateUpdated", map[string]any{"myGameId": 111, "myState": 1, "myIsDownloadNeeded": true})
	time.Sleep(200 * time.Millisecond)
	if g := listed(t, sess, "111"); !g.Installed || g.InstallPath != want {
		t.Errorf("111 after a push = %+v, want it still installed", g)
	}
	fc.event("r1", "MessageGameUninstalled", map[string]any{"myGameId": 111, "myUplayId": 46})
	waitFor(t, "the uninstall to count", 5*time.Second, func() bool { g := listed(t, sess, "111"); return !g.Installed && !g.UpdateAvailable })
	fc.state("r1", "closed", "refresh-1")
}

// A game uninstalled outside Platypus can read like a damaged one, "to
// download": with its folder gone and nothing in the client's registry, it is
// not installed, and has no update.
func TestGameUninstalledElsewhere(t *testing.T) {
	gone := map[string]any{"myState": 1, "myIsDownloadNeeded": true, "myInstallationFolder": ""}
	for _, push := range []bool{false, true} {
		sess, fc, prefix := updateStart(t, nil)
		if err := os.RemoveAll(popDir(prefix)); err != nil {
			t.Fatal(err)
		}
		fc.manual()
		refreshSpec(t, sess, prefix, "refresh-1")
		fc.login("r1", "refresh-1")
		fc.waitSend("QueryGetConnectGameStateInfo")
		if push {
			fc.event("r1", "MessageGameStateUpdated", map[string]any{"myGameId": 111, "myState": 1, "myIsDownloadNeeded": true})
		} else {
			fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(gone))
		}
		waitFor(t, "the uninstall to count", 3*time.Second, func() bool { g := listed(t, sess, "111"); return !g.Installed && !g.UpdateAvailable })
		if n := fc.sendCount("MessageEnableGameAutoPatching"); n != 0 {
			t.Errorf("auto-patching set for a game that isn't installed")
		}
	}

	// Its registry entry alone is enough: the folder may be on a disk that
	// isn't there right now.
	sess, fc, prefix := updateStart(t, nil)
	_ = os.RemoveAll(popDir(prefix))
	plantInstalls(t, prefix, map[string]string{"111": `C:\Games\PoP`})
	fc.manual()
	refreshSpec(t, sess, prefix, "refresh-1")
	fc.login("r1", "refresh-1")
	fc.waitSend("QueryGetConnectGameStateInfo")
	gone["myIsAutoPatchEnabled"] = false
	fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(gone))
	fc.waitSend("MessageShutdown")
	if g := listed(t, sess, "111"); !g.Installed {
		t.Errorf("111 = %+v, want it installed: the client's registry has it", g)
	}
}

// Whatever a run is for, and however it ends, the client isn't asked to quit
// before it answered its library and confirmed the auto-patch settings that
// led to.
func TestEveryRunSettlesAutoPatchBeforeItQuits(t *testing.T) {
	job := func(method string) func(*testing.T, *plugtest.Session, *fakeCore) {
		return func(t *testing.T, sess *plugtest.Session, fc *fakeCore) {
			call(t, sess, method, map[string]any{"id": "111", "jobId": "job-1"}, nil)
			fc.state("r1", "started", "job-1")
			fc.state("r1", "attached", "job-1")
			if method == "game.update" { // the client finished it by itself
				fc.download("r1")
				fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
			}
			fc.event("r1", "QueryResultPassAuthenticate", map[string]any{"myIsSuccess": true})
		}
	}
	for name, run := range map[string]func(*testing.T, *plugtest.Session, *fakeCore){
		"update": job("game.update"),
		"verify": func(t *testing.T, sess *plugtest.Session, fc *fakeCore) {
			job("game.verify")(t, sess, fc)
			fc.waitSend("MessageVerifyGame")
			fc.checked("r1", 0, 0)
		},
		"failed verify": func(t *testing.T, sess *plugtest.Session, fc *fakeCore) {
			job("game.verify")(t, sess, fc)
			fc.waitSend("MessageVerifyGame")
			fc.event("r1", "MessageVerifyGameFailed", map[string]any{"myGameId": 111})
		},
		"paused update": func(t *testing.T, sess *plugtest.Session, fc *fakeCore) {
			call(t, sess, "game.update", map[string]any{"id": "111", "jobId": "job-1"}, nil)
			fc.login("r1", "job-1")
			fc.waitSend("MessageDownloadGame")
			fc.download("r1")
			call(t, sess, "job.cancel", map[string]any{"jobId": "job-1"}, nil)
			fc.waitSend("MessagePauseDownload")
			fc.event("r1", "MessageDownloadPaused", nil)
		},
		"update paused as it ends": func(t *testing.T, sess *plugtest.Session, fc *fakeCore) {
			job("game.update")(t, sess, fc)
			fc.waitSend("QueryGetDownloadQueue")
			time.Sleep(200 * time.Millisecond) // it waits for the library
			call(t, sess, "job.cancel", map[string]any{"jobId": "job-1"}, nil)
		},
		"launch": func(t *testing.T, sess *plugtest.Session, fc *fakeCore) {
			call(t, sess, "game.launchSpec", map[string]any{"id": "111"}, nil)
			fc.login("r1", "")
			fc.waitSend("MessagePlayGame") // the library's answer is late
			fc.event("r1", "MessagePlayStart", map[string]any{"myGameId": 111})
			fc.event("r1", "MessagePlayEnd", map[string]any{"myGameId": 111})
		},
	} {
		t.Run(name, func(t *testing.T) {
			sess, fc, _ := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_T_REPLY": "3"})
			fc.manual()
			run(t, sess, fc)
			fc.waitSend("QueryGetConnectGameStateInfo")
			time.Sleep(400 * time.Millisecond)
			fc.never("MessageShutdown")
			fc.answers(map[string]any{"myHasPendingPatch": false}) // when asked again
			fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(nil))
			fc.waitSend("MessageEnableGameAutoPatching")
			fc.waitSend("QueryGetGameAutoPatchSettings")
			time.Sleep(200 * time.Millisecond)
			fc.never("MessageShutdown")
			fc.event("r1", "QueryResultGetGameAutoPatchSettings", map[string]any{"myProductId": 111, "myEnabled": false})
			fc.waitSend("MessageShutdown")
			fc.state("r1", "closed", "")
		})
	}
}

// An update runs in the hidden client to MessageDownloadCompleted: the install
// message that comes earlier only says the required files are there. The update
// is then no longer to do, even when the client still says it is.
func TestUpdate(t *testing.T) {
	sess, fc, _ := updateStart(t, nil)
	begin(t, sess, fc, "game.update", "r1", "update-1", nil)
	start := fc.waitSend("MessageDownloadGame")
	info, _ := start.Payload["myDownloadTriggerInfo"].(map[string]any)
	if payloadNum(start, "myGameId") != 111 || info["myInitiator"] != 5.0 {
		t.Errorf("MessageDownloadGame = %+v, want game 111 from the client's own Update button", start.Payload)
	}
	if err := sess.Call("game.launchSpec", map[string]any{"id": "111"}, nil); err == nil || !strings.Contains(err.Error(), "travaille sur un jeu") {
		t.Errorf("a launch during the update: %v, want it refused", err)
	}
	fc.download("r1")
	fc.event("r1", "MessageDownloadProgress", progress("635", 1, 2)) // another game's
	fc.event("r1", "MessageDownloadProgress", progress("111", 30, 120))
	var u plugins.JobUpdate
	_ = json.Unmarshal(fc.waitJobNote("job.progress", "update-1"), &u)
	if u.Bytes != 30 || u.Total != 120 || u.Speed != 50 || u.Phase != "downloading" {
		t.Errorf("progress = %+v, want 30/120 at 50 B/s", u)
	}
	fc.event("r1", "MessageDownloadMandatoryFilesCompleted", map[string]any{"myGameId": 111})
	fc.event("r1", "MessageInstallCompleted", map[string]any{"myGameId": 111})
	fc.noOutcome("update-1")
	fc.never("MessageShutdown")
	fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
	fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(map[string]any{"myIsAutoPatchEnabled": false}))
	fc.quits("r1", "update-1")
	fc.waitJobNote("job.done", "update-1")
	if g := listed(t, sess, "111"); g.UpdateAvailable || !g.Installed {
		t.Errorf("111 = %+v, want it installed with no update left", g)
	}
}

// answers changes what the client's library answers from now on.
func (fc *fakeCore) answers(state111 map[string]any) {
	state111["myIsAutoPatchEnabled"] = false
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.library = ownedStates(state111)
}

// refreshed says whether 111 has an update to do after a library refresh whose
// answer is state111.
func refreshed(t *testing.T, sess *plugtest.Session, fc *fakeCore, prefix, run string, state111 map[string]any) bool {
	t.Helper()
	fc.answers(state111)
	refreshSpec(t, sess, prefix, "refresh-"+run)
	fc.login(run, "refresh-"+run)
	fc.quits(run, "refresh-"+run)
	fc.waitJobNote("job.done", "refresh-"+run)
	return listed(t, sess, "111").UpdateAvailable
}

func (fc *fakeCore) logged(want string) bool {
	return strings.Contains(strings.Join(fc.logs(), "\n"), want)
}

// The client may have finished a download of the game by itself before the job
// could ask: whether that was the update is the client's word.
func TestUpdateAlreadyDoneAtSignIn(t *testing.T) {
	for _, pending := range []bool{false, true} {
		sess, fc, _ := updateStart(t, nil)
		fc.answers(map[string]any{"myHasPendingPatch": pending})
		var ans plugins.InstallAnswer
		call(t, sess, "game.update", map[string]any{"id": "111", "jobId": "update-1"}, &ans)
		fc.state("r1", "started", "update-1")
		fc.state("r1", "attached", "update-1")
		fc.download("r1")
		fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
		fc.event("r1", "QueryResultPassAuthenticate", map[string]any{"myIsSuccess": true})
		if pending {
			fc.waitSend("MessageDownloadGame")
			fc.download("r1")
			fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
		}
		fc.quits("r1", "update-1")
		fc.waitJobNote("job.done", "update-1")
		if n := fc.sendCount("MessageDownloadGame"); (n == 1) != pending {
			t.Errorf("pending %v: MessageDownloadGame sent %d times", pending, n)
		}
		if g := listed(t, sess, "111"); g.UpdateAvailable {
			t.Errorf("pending %v: the update is still to do", pending)
		}
	}
}

// A repair canceled during its download leaves it queued. An update that
// finishes that one hasn't updated the game: it asks the client again.
func TestUpdateAfterACanceledRepair(t *testing.T) {
	for _, pending := range []bool{true, false} {
		sess, fc, prefix := updateStart(t, nil)
		begin(t, sess, fc, "game.verify", "r1", "repair-1", map[string]any{"repair": true})
		fc.waitSend("MessageVerifyGame")
		fc.checked("r1", 2, 0)
		fc.waitSend("MessageVerifyGameRepair")
		fc.download("r1")
		time.Sleep(200 * time.Millisecond)
		call(t, sess, "job.cancel", map[string]any{"jobId": "repair-1"}, nil)
		fc.quits("r1", "repair-1")

		begin(t, sess, fc, "game.update", "r2", "update-1", nil)
		fc.event("r2", "QueryResultGetDownloadQueue", map[string]any{"myIsPaused": true, "myDownloads": []any{
			map[string]any{"myId": "111", "myGameId": 111, "myState": 3, "myIsActive": true}}})
		fc.waitSend("MessageResumeDownload")
		fc.event("r2", "MessageDownloadStateUpdated", map[string]any{"myId": "111", "myState": 2})
		time.Sleep(200 * time.Millisecond)
		fc.never("MessageDownloadGame")
		fc.answers(map[string]any{"myHasPendingPatch": pending})
		fc.event("r2", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
		if pending {
			fc.waitSend("MessageDownloadGame")
			fc.noOutcome("update-1")
			fc.download("r2")
			fc.event("r2", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
		}
		fc.quits("r2", "update-1")
		fc.waitJobNote("job.done", "update-1")
		if n := fc.sendCount("MessageDownloadGame"); (n == 1) != pending {
			t.Errorf("pending %v: MessageDownloadGame sent %d times", pending, n)
		}
		if g := listed(t, sess, "111"); g.UpdateAvailable {
			t.Errorf("pending %v: the update is still to do", pending)
		}
		// Only an update that ran hides the client's flag.
		if due := refreshed(t, sess, fc, prefix, "r3", map[string]any{}); due == pending {
			t.Errorf("pending %v: an update to do at the next refresh = %v", pending, due)
		}
	}
}

// Nor has a repair that finished an update's queued download updated the game.
func TestRepairAfterAPausedUpdate(t *testing.T) {
	sess, fc, prefix := updateStart(t, nil)
	begin(t, sess, fc, "game.verify", "r1", "repair-1", map[string]any{"repair": true})
	fc.event("r1", "QueryResultGetDownloadQueue", map[string]any{"myIsPaused": true, "myDownloads": []any{
		map[string]any{"myId": "111", "myGameId": 111, "myState": 3, "myIsActive": true}}})
	fc.waitSend("MessageResumeDownload")
	fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
	fc.waitSend("MessageVerifyGame")
	fc.checked("r1", 0, 0)
	fc.quits("r1", "repair-1")
	fc.waitJobNote("job.done", "repair-1")
	if !listed(t, sess, "111").UpdateAvailable || !refreshed(t, sess, fc, prefix, "r2", map[string]any{}) {
		t.Error("the repair hid the update")
	}
}

// Once its update ran, the run asks the client again. One that cleared its flag
// leaves nothing to hide: the next patch shows at once. One that says nothing
// isn't taken to call it pending.
func TestUpdateAsksWhetherItIsStillPending(t *testing.T) {
	for _, tc := range []struct {
		name string
		then func(fc *fakeCore)
		logs string
		next bool // the flag at the next refresh is a patch to do
	}{
		{"cleared", func(fc *fakeCore) { fc.answers(map[string]any{"myHasPendingPatch": false}) }, "the client cleared the pending update of 111", true},
		{"still pending", func(*fakeCore) {}, "the client still calls the update of 111 pending", false},
		{"no answer", (*fakeCore).manual, "the client didn't say whether 111 still has a pending update", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, fc, prefix := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_T_CALL": "1"})
			begin(t, sess, fc, "game.update", "r1", "update-1", nil)
			fc.waitSend("MessageDownloadGame")
			fc.download("r1")
			tc.then(fc)
			fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
			fc.quits("r1", "update-1")
			fc.waitJobNote("job.done", "update-1")
			if n := fc.sendCount("QueryGetConnectGameStateInfo"); n != 2 {
				t.Errorf("the library was asked %d times, want at sign-in and after the update", n)
			}
			if !fc.logged(tc.logs) {
				t.Errorf("the log doesn't say %q", tc.logs)
			}
			if listed(t, sess, "111").UpdateAvailable {
				t.Error("the finished update is still to do")
			}
			if due := refreshed(t, sess, fc, prefix, "r2", map[string]any{}); due != tc.next {
				t.Errorf("an update to do at the next refresh = %v, want %v", due, tc.next)
			}
		})
	}
}

// The sign-in's library answer can come after the update ran. It was asked for
// before, so its pending patch says nothing of the update: with no answer to
// the question asked since, nothing is hidden.
func TestAnswerFromBeforeTheUpdateHidesNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reply   string
		queries int // when the old answer comes
	}{
		{"before the client is asked again", "3", 1},
		{"after", "0.3", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, fc, prefix := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_T_CALL": "1", "PLATYPUS_UBISOFT_T_STEP": "1", "PLATYPUS_UBISOFT_T_REPLY": tc.reply})
			fc.manual()
			begin(t, sess, fc, "game.update", "r1", "update-1", nil)
			fc.waitSend("MessageDownloadGame")
			fc.download("r1")
			fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
			waitFor(t, "the library's queries", 5*time.Second, func() bool { return fc.sendCount("QueryGetConnectGameStateInfo") == tc.queries })
			time.Sleep(200 * time.Millisecond)
			fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(map[string]any{"myIsAutoPatchEnabled": false}))
			fc.quits("r1", "update-1")
			fc.waitJobNote("job.done", "update-1")
			if n := fc.sendCount("QueryGetConnectGameStateInfo"); n != 2 {
				t.Errorf("the library was asked %d times, want 2", n)
			}
			if !fc.logged("the client didn't say whether 111 still has a pending update") {
				t.Error("the old answer passed for the new one")
			}
			if listed(t, sess, "111").UpdateAvailable {
				t.Error("the finished update is still to do")
			}
			if !refreshed(t, sess, fc, prefix, "r2", map[string]any{}) {
				t.Error("the old answer hid the update at the next refresh")
			}
		})
	}
}

// A client that goes away once its update ran, before it answered again,
// leaves the update done.
func TestClientGoneAfterItsUpdate(t *testing.T) {
	sess, fc, _ := updateStart(t, nil)
	begin(t, sess, fc, "game.update", "r1", "update-1", nil)
	fc.waitSend("MessageDownloadGame")
	fc.download("r1")
	fc.manual()
	fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
	waitFor(t, "the client to be asked again", 5*time.Second, func() bool { return fc.sendCount("QueryGetConnectGameStateInfo") == 2 })
	fc.state("r1", "closed", "update-1")
	fc.waitJobNote("job.done", "update-1")
	if failed := fc.jobNotes("job.failed", "update-1"); len(failed) != 0 {
		t.Errorf("the finished update failed: %s", failed)
	}
	if listed(t, sess, "111").UpdateAvailable {
		t.Error("the finished update is still to do")
	}
}

// The library's answer can come after the launch gave up on it. When it calls
// an update pending, the client is waiting for an answer nobody sees: the
// launch ends then, unless the game is on its way.
func TestLaunchWhoseLibraryAnswerIsLate(t *testing.T) {
	launch := func(t *testing.T, extra map[string]string) (*plugtest.Session, *fakeCore) {
		t.Helper()
		env := map[string]string{"PLATYPUS_UBISOFT_T_CALL": "0.6"}
		for k, v := range extra {
			env[k] = v
		}
		sess, fc, prefix := updateStart(t, env)
		plantKept(t, sess, prefix, `{"id":"111","title":"PoP","state":3,"installDir":"C:\\Games\\PoP"}`)
		fc.manual()
		call(t, sess, "game.launchSpec", map[string]any{"id": "111"}, nil)
		fc.login("r1", "")
		fc.waitSend("MessagePlayGame")
		fc.event("r1", "MessagePlayStart", map[string]any{"myGameId": 111})
		return sess, fc
	}
	late := func(fc *fakeCore) {
		fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(map[string]any{"myIsAutoPatchEnabled": false}))
	}
	needsUpdate := func(t *testing.T, sess *plugtest.Session) {
		t.Helper()
		if state, label := playStatus(t, sess); state != "idle" || !strings.Contains(label, "doit être mis à jour") {
			t.Errorf("status = %s %q, want the update it needs", state, label)
		}
		if !listed(t, sess, "111").UpdateAvailable {
			t.Error("the needed update isn't to do")
		}
	}
	t.Run("nothing started", func(t *testing.T) {
		sess, fc := launch(t, nil)
		late(fc)
		fc.quits("r1", "")
		needsUpdate(t, sess)
	})
	t.Run("the game runs", func(t *testing.T) {
		sess, fc := launch(t, nil)
		fc.event("r1", "MessagePlaySessionStarted", map[string]any{"myGameId": 111})
		late(fc)
		time.Sleep(500 * time.Millisecond)
		if state, _ := playStatus(t, sess); state != "running" {
			t.Errorf("status = %s, want running", state)
		}
		fc.never("MessageShutdown")
	})
	t.Run("the client starts the game", func(t *testing.T) {
		sess, fc := launch(t, nil)
		fc.event("r1", "MessageInstallingDependency", nil)
		fc.event("r1", "MessagePlayLaunchingGame", map[string]any{"myGameId": 111})
		late(fc)
		time.Sleep(500 * time.Millisecond)
		if state, label := playStatus(t, sess); state != "launching" {
			t.Errorf("status = %s %q, want it still launching", state, label)
		}
		fc.never("MessageShutdown")
	})
	t.Run("dependencies install, then nothing", func(t *testing.T) {
		sess, fc := launch(t, map[string]string{"PLATYPUS_UBISOFT_T_GAME": "1.5"})
		fc.event("r1", "MessageInstallingDependency", nil)
		late(fc)
		time.Sleep(500 * time.Millisecond)
		fc.never("MessageShutdown")
		fc.quits("r1", "")
		needsUpdate(t, sess)
	})
}

// A client that starts nothing: there was nothing to update when it lists the
// game as up to date in this run; else it stalled, a paused download it was
// asked to resume included.
func TestUpdateThatNeverStarts(t *testing.T) {
	for _, upToDate := range []bool{true, false} {
		sess, fc, _ := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_T_STEP": "0.8"})
		begin(t, sess, fc, "game.update", "r1", "update-1", nil)
		fc.waitSend("MessageDownloadGame")
		if upToDate {
			fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(map[string]any{"myHasPendingPatch": false, "myIsAutoPatchEnabled": false}))
		} else {
			fc.event("r1", "QueryResultGetDownloadQueue", map[string]any{"myIsPaused": true, "myDownloads": []any{}})
			fc.waitSend("MessageResumeDownload")
			fc.event("r1", "MessageDownloadServiceConnectionRestored", nil)
		}
		fc.quits("r1", "update-1")
		if upToDate {
			fc.waitJobNote("job.done", "update-1")
		} else if msg := fc.jobError("update-1"); !strings.Contains(msg, "étape bloquée : MessageDownloadGame") {
			t.Errorf("job error = %q, want the client that doesn't answer", msg)
		}
	}
}

func TestUpdateFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload map[string]any
		event   string
		want    string
	}{
		{"disk full", map[string]any{"myId": "111", "myError": 2}, "MessageDownloadFailed", "le disque est plein"},
		{"unknown error", map[string]any{"myId": "111", "myError": 99}, "MessageDownloadFailed", "erreur inconnue"},
		{"setup", map[string]any{"myGameId": 111, "myError": 3}, "MessageDownloadSetupFailed", "la connexion"},
		{"the client's own check", map[string]any{"myGameId": 111}, "MessageVerifyGameFailed", "n'a pas pu vérifier"},
		{"canceled in the client", map[string]any{"myId": "111", "myState": 6}, "MessageDownloadStateUpdated", "erreur inconnue"},
		{"a prompt Platypus can't answer", map[string]any{"myGameId": 111}, "MessageDownloadSetupActivationRequired", "MessageDownloadSetupActivationRequired"},
		{"no answer", nil, "", "ne répond pas : réessayez (étape bloquée : MessageDownloadGame)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{}
			if tc.event == "" {
				env["PLATYPUS_UBISOFT_T_STEP"] = "0.8"
			}
			sess, fc, _ := updateStart(t, env)
			begin(t, sess, fc, "game.update", "r1", "update-1", nil)
			fc.waitSend("MessageDownloadGame")
			if tc.event != "" {
				fc.event("r1", "MessageDownloadFailed", map[string]any{"myId": "635", "myError": 1}) // another game's
				fc.event("r1", tc.event, tc.payload)
			}
			fc.quits("r1", "update-1")
			if msg := fc.jobError("update-1"); !strings.Contains(msg, tc.want) {
				t.Errorf("job error = %q, want %q", msg, tc.want)
			}
			if g := listed(t, sess, "111"); !g.UpdateAvailable {
				t.Error("the failed update isn't to do any more")
			}
		})
	}
}

// A new licence in an update is shown in Platypus like an install's.
func TestUpdateAsksForTheLicence(t *testing.T) {
	sess, fc, _ := updateStart(t, nil)
	begin(t, sess, fc, "game.update", "r1", "update-1", nil)
	fc.waitSend("MessageDownloadGame")
	fc.event("r1", "MessageDownloadSetupLanguageRequired", map[string]any{"myGameId": 111, "myLanguages": []string{"en-US", "fr-FR"}, "myInstalledLanguages": []string{"en-US"}})
	if lang := fc.waitSend("MessageDownloadSetupLanguageSelected"); lang.Payload["myLanguage"] != "en-US" {
		t.Errorf("language = %+v, want the installed one kept", lang.Payload)
	}
	fc.event("r1", "MessageDownloadSetupLicensesAcceptanceRequired", map[string]any{"myGameId": 111,
		"myLicenses": []any{map[string]any{"myIdentifier": "eula", "myVersion": "4", "myLocales": []any{map[string]any{"myLanguage": "fr-FR", "myText": "Conditions."}}}}})
	fc.waitJobNote("job.terms", "update-1")
	time.Sleep(200 * time.Millisecond)
	fc.never("MessageDownloadSetupLicensesAccepted")
	fc.send("job.termsAccepted", map[string]any{"jobId": "update-1"})
	fc.waitSend("MessageDownloadSetupLicensesAccepted")
	fc.download("r1")
	fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
	fc.quits("r1", "update-1")
	fc.waitJobNote("job.done", "update-1")
}

// The log says the run waits for the user only when it does (#241): the core
// answers at once for a licence accepted before.
func TestLicenceLog(t *testing.T) {
	const waiting, accepted = "waiting for the user to accept the licence", "licence accepted"
	for _, tc := range []struct {
		name, atOnce string
		late         bool
	}{
		{"accepted before", "5", false},
		{"accepted by the user", "0.1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, fc, _ := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_T_ATONCE": tc.atOnce})
			line := func(text string) int {
				return slices.IndexFunc(fc.logs(), func(l string) bool { return strings.Contains(l, text) })
			}
			begin(t, sess, fc, "game.update", "r1", "update-1", nil)
			fc.waitSend("MessageDownloadGame")
			fc.event("r1", "MessageDownloadSetupLicensesAcceptanceRequired", map[string]any{"myGameId": 111,
				"myLicenses": []any{map[string]any{"myIdentifier": "eula", "myVersion": "4", "myLocales": []any{map[string]any{"myLanguage": "fr-FR", "myText": "Conditions."}}}}})
			fc.waitJobNote("job.terms", "update-1")
			if tc.late {
				waitFor(t, "the waiting line", 5*time.Second, func() bool { return line(waiting) >= 0 })
				if line(accepted) >= 0 {
					t.Error("the log says accepted before the user agreed")
				}
			}
			fc.send("job.termsAccepted", map[string]any{"jobId": "update-1"})
			fc.waitSend("MessageDownloadSetupLicensesAccepted")
			waitFor(t, "the accepted line", 5*time.Second, func() bool { return line(accepted) >= 0 })
			if w := line(waiting); (w >= 0) != tc.late || w > line(accepted) {
				t.Errorf("waiting line at %d, accepted at %d, want a wait first: %v", w, line(accepted), tc.late)
			}
		})
	}
}

// A licence nobody answers fails the job at TERMS, after the waiting line,
// whatever the first wait took of it, and is never accepted.
func TestLicenceNeverAnswered(t *testing.T) {
	sess, fc, _ := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_T_TERMS": "1", "PLATYPUS_UBISOFT_T_ATONCE": "0.1"})
	begin(t, sess, fc, "game.update", "r1", "update-1", nil)
	fc.waitSend("MessageDownloadGame")
	fc.event("r1", "MessageDownloadSetupLicensesAcceptanceRequired", map[string]any{"myGameId": 111,
		"myLicenses": []any{map[string]any{"myIdentifier": "eula", "myVersion": "4", "myLocales": []any{map[string]any{"myLanguage": "fr-FR", "myText": "Conditions."}}}}})
	fc.waitJobNote("job.terms", "update-1")
	time.Sleep(400 * time.Millisecond) // past ATONCE, before TERMS
	if n := fc.sendCount("MessageShutdown"); n != 0 || len(fc.jobNotes("job.failed", "update-1")) != 0 {
		t.Fatalf("the run gave up on the licence before TERMS (%d shutdowns)", n)
	}
	if msg := fc.jobError("update-1"); !strings.Contains(msg, "La licence n'a pas été acceptée à temps") {
		t.Errorf("job error = %q, want the licence timeout", msg)
	}
	if !fc.logged("waiting for the user to accept the licence") || fc.logged("licence accepted") {
		t.Errorf("log = %q, want the waiting line and no acceptance", fc.logs())
	}
	fc.never("MessageDownloadSetupLicensesAccepted")
}

// A pause is a cancel: the download is paused, never canceled, and the client
// quits by itself. The same job again picks the download up.
func TestUpdatePausedThenResumed(t *testing.T) {
	sess, fc, _ := updateStart(t, nil)
	begin(t, sess, fc, "game.update", "r1", "update-1", nil)
	fc.waitSend("MessageDownloadGame")
	fc.download("r1")
	fc.event("r1", "MessageDownloadProgress", progress("111", 30, 120))
	fc.waitJobNote("job.progress", "update-1")
	call(t, sess, "job.cancel", map[string]any{"jobId": "update-1"}, nil)
	fc.waitSend("MessagePauseDownload")
	fc.never("MessageShutdown") // the pause is the client's first
	fc.event("r1", "MessageDownloadPaused", nil)
	fc.quits("r1", "update-1")
	fc.noOutcome("update-1")
	if _, stops := fc.counts(); stops != 0 {
		t.Error("the client was stopped though it quits")
	}
	if g := listed(t, sess, "111"); !g.UpdateAvailable {
		t.Error("the paused update isn't to do any more")
	}

	begin(t, sess, fc, "game.update", "r2", "update-1", nil)
	fc.waitSend("QueryGetDownloadQueue")
	fc.event("r2", "QueryResultGetDownloadQueue", map[string]any{"myIsPaused": true, "myDownloads": []any{
		map[string]any{"myId": "111", "myGameId": 111, "myState": 3, "myIsActive": true}}})
	if active := fc.waitSend("MessageSetActiveDownload"); active.Payload["myId"] != "111" {
		t.Errorf("MessageSetActiveDownload = %+v, want the id as a string", active.Payload)
	}
	fc.waitSend("MessageResumeDownload")
	fc.event("r2", "MessageDownloadStateUpdated", map[string]any{"myId": "111", "myState": 2})
	fc.answers(map[string]any{"myHasPendingPatch": false}) // it was the update
	fc.event("r2", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
	fc.quits("r2", "update-1")
	fc.waitJobNote("job.done", "update-1")
	fc.never("MessageCancelDownload")
	if n := fc.sendCount("MessageDownloadGame"); n != 1 {
		t.Errorf("MessageDownloadGame sent %d times, want none over the queued download", n)
	}
}

// A repair whose download was paused goes on with it, as the same job or as a
// new repair after a cancel: another MessageVerifyGameRepair would wipe what
// the client has queued, and fail. The check after it says what is left, and
// only then may a repair start over.
func TestRepairGoesOnWithAQueuedDownload(t *testing.T) {
	for _, tc := range []struct {
		name string
		job  string
		seen func(fc *fakeCore) // how the run learns of the download
		sent bool               // the run has to resume it
		left int                // damaged files after it
		want int                // repaired, as far as this job counted them
	}{
		{"resumed by the client at sign-in", "repair-1", func(fc *fakeCore) {
			fc.event("r2", "MessageDownloadPaused", nil)
			fc.event("r2", "MessageGameDownloadAdded", map[string]any{"myDownload": map[string]any{"myId": "111", "myGameId": 111, "myState": 3, "myIsActive": true}})
			fc.event("r2", "MessageDownloadStateUpdated", map[string]any{"myId": "111", "myState": 2})
		}, false, 0, 2},
		{"paused in the queue, a new repair", "repair-2", func(fc *fakeCore) {
			fc.waitSend("QueryGetDownloadQueue")
			fc.event("r2", "QueryResultGetDownloadQueue", map[string]any{"myIsPaused": true, "myDownloads": []any{
				map[string]any{"myId": "111", "myGameId": 111, "myState": 3, "myIsActive": true}}})
		}, true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, fc, _ := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_T_REPLY": "2"})
			begin(t, sess, fc, "game.verify", "r1", "repair-1", map[string]any{"repair": true})
			fc.waitSend("MessageVerifyGame")
			fc.checked("r1", 2, 0)
			fc.waitSend("MessageVerifyGameRepair")
			fc.download("r1")
			time.Sleep(200 * time.Millisecond)
			call(t, sess, "job.cancel", map[string]any{"jobId": "repair-1"}, nil)
			fc.waitSend("MessagePauseDownload")
			fc.quits("r1", "repair-1")

			var ans plugins.InstallAnswer
			call(t, sess, "game.verify", map[string]any{"id": "111", "jobId": tc.job, "repair": true}, &ans)
			fc.state("r2", "started", tc.job)
			fc.state("r2", "attached", tc.job)
			if !tc.sent {
				tc.seen(fc)
			}
			fc.event("r2", "QueryResultPassAuthenticate", map[string]any{"myIsSuccess": true})
			if tc.sent {
				tc.seen(fc)
				fc.waitSend("MessageSetActiveDownload")
				fc.waitSend("MessageResumeDownload")
				fc.event("r2", "MessageDownloadStateUpdated", map[string]any{"myId": "111", "myState": 2})
			}
			time.Sleep(400 * time.Millisecond)
			if checks, repairs, pauses := fc.sendCount("MessageVerifyGame"), fc.sendCount("MessageVerifyGameRepair"), fc.sendCount("MessagePauseDownload"); checks != 1 || repairs != 1 || pauses != 1 {
				t.Fatalf("over the queued download: %d checks, %d repairs, %d pauses in all, want the first run's alone: %v", checks, repairs, pauses, fc.sendNames())
			}
			fc.event("r2", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
			fc.waitSend("MessageVerifyGame")
			fc.checked("r2", tc.left, 0)
			if tc.left > 0 {
				fc.waitSend("MessageVerifyGameRepair")
				fc.download("r2")
				fc.event("r2", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
				fc.waitSend("MessageVerifyGame")
				fc.checked("r2", 0, 0)
			}
			fc.quits("r2", tc.job)
			if got, want := fc.report(tc.job), (types.VerifyReport{Repaired: tc.want}); got != want {
				t.Errorf("report = %+v, want %+v", got, want)
			}
		})
	}
}

// The client can queue the download while the repair checks: it is finished
// first then too.
func TestRepairWhoseDownloadShowsLate(t *testing.T) {
	sess, fc, _ := updateStart(t, nil)
	begin(t, sess, fc, "game.verify", "r1", "repair-1", map[string]any{"repair": true})
	fc.waitSend("MessageVerifyGame")
	fc.event("r1", "MessageGameDownloadAdded", map[string]any{"myDownload": map[string]any{"myId": "111", "myGameId": 111, "myState": 3, "myIsActive": true}})
	fc.checked("r1", 2, 0)
	fc.waitSend("MessageResumeDownload")
	fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
	fc.waitSend("MessageVerifyGame")
	fc.checked("r1", 0, 0)
	fc.quits("r1", "repair-1")
	if got, want := fc.report("repair-1"), (types.VerifyReport{Repaired: 2}); got != want {
		t.Errorf("report = %+v, want %+v", got, want)
	}
	fc.never("MessageVerifyGameRepair")
}

// The client can give up on a repair (seen live), before or while it downloads.
func TestRepairThatFails(t *testing.T) {
	sess, fc, _ := updateStart(t, nil)
	begin(t, sess, fc, "game.verify", "r1", "repair-1", map[string]any{"repair": true})
	fc.waitSend("MessageVerifyGame")
	fc.checked("r1", 2, 0)
	fc.waitSend("MessageVerifyGameRepair")
	fc.download("r1")
	fc.event("r1", "MessageVerifyGameFailed", map[string]any{"myGameId": 111})
	fc.quits("r1", "repair-1")
	if msg := fc.jobError("repair-1"); !strings.Contains(msg, "n'a pas pu réparer les fichiers du jeu") {
		t.Errorf("job error = %q, want the repair that failed", msg)
	}
}

// The client says that an update is pending even after it ran (seen live). A
// finished one stays finished until the client says something else of the game,
// or for a week.
func TestFinishedUpdateStaysFinished(t *testing.T) {
	refresh := refreshed
	updated := func(t *testing.T) (*plugtest.Session, *fakeCore, string) {
		t.Helper()
		sess, fc, prefix := updateStart(t, nil)
		begin(t, sess, fc, "game.update", "r1", "update-1", nil)
		fc.waitSend("QueryGetConnectGameStateInfo")
		fc.waitSend("MessageDownloadGame")
		fc.download("r1")
		fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
		fc.quits("r1", "update-1")
		fc.waitJobNote("job.done", "update-1")
		if refresh(t, sess, fc, prefix, "r2", map[string]any{}) {
			t.Fatal("the update that ran is to do again")
		}
		return sess, fc, prefix
	}
	t.Run("then another one", func(t *testing.T) {
		sess, fc, prefix := updated(t)
		if refresh(t, sess, fc, prefix, "r3", map[string]any{"myHasPendingPatch": false}) {
			t.Error("an update is to do though the client has none")
		}
		if !refresh(t, sess, fc, prefix, "r4", map[string]any{}) {
			t.Error("the client's next update doesn't show")
		}
	})
	t.Run("then damaged", func(t *testing.T) {
		sess, fc, prefix := updated(t)
		if !refresh(t, sess, fc, prefix, "r3", map[string]any{"myState": 1, "myIsDownloadNeeded": true}) {
			t.Error("the client needs a download, and no update shows")
		}
	})
	// The client's push spells the folder its own way: still the same one.
	t.Run("then named differently", func(t *testing.T) {
		sess, fc, prefix := updated(t)
		fc.manual()
		asked := fc.sendCount("QueryGetDownloadQueue")
		refreshSpec(t, sess, prefix, "refresh-r3")
		fc.login("r3", "refresh-r3")
		waitFor(t, "the run to be signed in", 5*time.Second, func() bool { return fc.sendCount("QueryGetDownloadQueue") > asked })
		fc.event("r3", "MessageGameStateUpdated", map[string]any{"myGameId": 111, "myState": 3, "myIsDownloadNeeded": false, "myInstallDir": "c:/games/pop/"})
		fc.event("r3", "QueryResultGetConnectGameStateInfo", ownedStates(map[string]any{"myIsAutoPatchEnabled": false}))
		fc.quits("r3", "refresh-r3")
		fc.waitJobNote("job.done", "refresh-r3")
		if listed(t, sess, "111").UpdateAvailable {
			t.Error("the update that ran is to do again")
		}
	})
	t.Run("a week later", func(t *testing.T) {
		sess, fc, prefix := updated(t)
		data, err := os.ReadFile(keptFile(sess))
		if err != nil {
			t.Fatal(err)
		}
		at := regexp.MustCompile(`"updatedAt": \d+`)
		if !at.Match(data) {
			t.Fatalf("the kept library has no date for the update:\n%s", data)
		}
		old := at.ReplaceAll(data, []byte(fmt.Sprintf(`"updatedAt": %d`, time.Now().Add(-8*24*time.Hour).Unix())))
		if err := os.WriteFile(keptFile(sess), old, 0o644); err != nil {
			t.Fatal(err)
		}
		if !refresh(t, sess, fc, prefix, "r3", map[string]any{}) {
			t.Error("a week later, the update the client still asks for doesn't show")
		}
	})
	// Launched meanwhile, the game is started. When the client then does
	// nothing, it was right: it asks for an update in its own window.
	t.Run("then launched", func(t *testing.T) {
		sess, fc, prefix := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_T_START": "0.6"})
		plantKept(t, sess, prefix, fmt.Sprintf(`{"id":"111","title":"PoP","state":3,"installDir":"C:\\Games\\PoP","updatedAt":%d}`, time.Now().Unix()))
		call(t, sess, "game.launchSpec", map[string]any{"id": "111"}, nil)
		fc.login("r1", "")
		fc.waitSend("MessagePlayGame")
		fc.event("r1", "MessagePlayStart", map[string]any{"myGameId": 111})
		fc.quits("r1", "")
		if state, label := playStatus(t, sess); state != "idle" || !strings.Contains(label, "doit être mis à jour") {
			t.Errorf("status = %s %q, want the update it needs", state, label)
		}
		if !listed(t, sess, "111").UpdateAvailable {
			t.Error("the update the client asks for isn't to do")
		}
	})
}

// playStatus asks the plugin for game 111's launch.
func playStatus(t *testing.T, sess *plugtest.Session) (state, label string) {
	t.Helper()
	var st struct{ State, Label string }
	call(t, sess, "game.clientStatus", map[string]any{"id": "111", "since": 0}, &st)
	return st.State, st.Label
}

// The client asks for a pending update in a window of its own, which nobody
// sees, and starts nothing meanwhile: the game isn't started at all. What
// counts is what the client says in this run, not what was kept.
func TestLaunchOfAGameWithAnUpdateToDo(t *testing.T) {
	for _, pending := range []bool{true, false} {
		sess, fc, prefix := updateStart(t, nil)
		plantKept(t, sess, prefix, `{"id":"111","title":"PoP","state":3,"installDir":"C:\\Games\\PoP","update":`+strconv.FormatBool(!pending)+`}`)
		fc.manual()
		call(t, sess, "game.launchSpec", map[string]any{"id": "111"}, nil)
		fc.login("r1", "")
		fc.waitSend("QueryGetConnectGameStateInfo")
		time.Sleep(200 * time.Millisecond)
		fc.never("MessagePlayGame")
		fc.event("r1", "QueryResultGetConnectGameStateInfo", ownedStates(map[string]any{"myHasPendingPatch": pending, "myIsAutoPatchEnabled": false}))
		if !pending {
			fc.waitSend("MessagePlayGame")
			continue
		}
		fc.quits("r1", "")
		fc.never("MessagePlayGame", "MessageCancelPlay")
		if state, label := playStatus(t, sess); state != "idle" || !strings.Contains(label, "doit être mis à jour") {
			t.Errorf("status = %s %q, want idle, the update needed first", state, label)
		}
		if g := listed(t, sess, "111"); !g.UpdateAvailable {
			t.Error("the needed update isn't to do")
		}
	}
}

// A cancel before the client's page is up has nobody to ask: the run is
// stopped at once, not left to the core's wait.
func TestCancelBeforeTheClientAnswers(t *testing.T) {
	for _, started := range []bool{true, false} {
		sess, fc, _ := updateStart(t, nil)
		call(t, sess, "game.update", map[string]any{"id": "111", "jobId": "update-1"}, nil)
		if started {
			fc.state("r1", "started", "update-1")
		}
		call(t, sess, "job.cancel", map[string]any{"jobId": "update-1"}, nil)
		if !started {
			fc.state("r1", "started", "update-1") // the core was already starting it
		}
		waitFor(t, "the run's stop", 2*time.Second, func() bool { _, stops := fc.counts(); return stops == 1 })
		fc.noOutcome("update-1")
		fc.never("MessageShutdown", "MessagePauseDownload")
	}
}

// Another game's update, started by the client at sign-in, makes way for the
// job's own and waits for its turn as an update to do.
func TestUpdateBesideAnother(t *testing.T) {
	sess, fc, prefix := updateStart(t, nil)
	plantKept(t, sess, prefix, `{"id":"111","title":"PoP","state":3,"installDir":"C:\\Games\\PoP","update":true},{"id":"46","title":"Far Cry 3","state":3,"installDir":"C:\\Games\\FC3"}`)
	fc.library = map[string]any{"myGamesMap": map[string]any{}} // the kept one stays
	begin(t, sess, fc, "game.update", "r1", "update-1", nil)
	fc.event("r1", "MessageGameDownloadAdded", map[string]any{"myDownload": map[string]any{"myId": "46", "myGameId": 46, "myState": 2, "myIsActive": true}})
	fc.waitSend("MessageDownloadGame")
	fc.waitSend("MessageSetActiveDownload")
	fc.waitSend("MessageResumeDownload")
	fc.download("r1")
	fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
	paused := fc.sendCount("MessagePauseDownload")
	fc.event("r1", "MessageGameDownloadActiveChanged", map[string]any{"myId": "46"}) // its turn, says the client
	waitFor(t, "the other update's pause", 5*time.Second, func() bool { return fc.sendCount("MessagePauseDownload") > paused })
	fc.quits("r1", "update-1")
	fc.waitJobNote("job.done", "update-1")
	if g := listed(t, sess, "46"); !g.UpdateAvailable {
		t.Errorf("46 = %+v, want its update to do", g)
	}
}

// A finished install turns auto-patching off for the new game.
func TestInstallTurnsAutoPatchOff(t *testing.T) {
	sess, fc, prefix := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_REPLY": "5"})
	call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-1"}, nil)
	fc.login("r1", "install-1")
	fc.waitSend("MessageDownloadGame")
	fc.event("r1", "MessageDownloadSetupLanguageRequired", map[string]any{"myGameId": 635, "myLanguages": []string{"en-US"}})
	fc.waitSend("MessageDownloadSetupLanguageSelected")
	fc.event("r1", "MessageDownloadSetupInstallDirRequired", map[string]any{"myGameId": 635})
	fc.waitSend("MessageDownloadSetupInstallDirSelected")
	fc.event("r1", "MessageDownloadSetupLicensesAcceptanceRequired", map[string]any{"myGameId": 635, "myLicenses": []any{}})
	fc.waitSend("MessageDownloadSetupLicensesAccepted")
	fc.never("MessageEnableGameAutoPatching")
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	fc.event("r1", "MessageInstallCompleted", map[string]any{"myGameId": 635})
	if off := fc.waitSend("MessageEnableGameAutoPatching"); payloadNum(off, "myProductId") != 635 || off.Payload["myEnabled"] != false {
		t.Errorf("MessageEnableGameAutoPatching = %+v, want 635 off", off.Payload)
	}
	fc.event("r1", "QueryResultGetGameAutoPatchSettings", map[string]any{"myProductId": 635, "myEnabled": false})
	fc.quits("r1", "install-1")
	fc.waitJobNote("job.done", "install-1")
}

// An install paused during its download goes on with the same job: the client
// has the download in its queue and asks none of the setup's questions again.
func TestInstallResumed(t *testing.T) {
	sess, fc, prefix := stage1Start(t, map[string]string{"PLATYPUS_UBISOFT_T_REPLY": "0.3"})
	call(t, sess, "game.install", map[string]any{"id": "635", "jobId": "install-1"}, nil)
	fc.login("r1", "install-1")
	fc.waitSend("MessageDownloadGame")
	fc.event("r1", "QueryResultGetDownloadQueue", map[string]any{"myIsPaused": true, "myDownloads": []any{
		map[string]any{"myId": "635", "myGameId": 635, "myState": 3, "myIsActive": true}}})
	fc.waitSend("MessageResumeDownload")
	plantInstalls(t, prefix, map[string]string{"635": `C:\Ubisoft\Game`})
	fc.event("r1", "MessageInstallCompleted", map[string]any{"myGameId": 635})
	fc.quits("r1", "install-1")
	fc.waitJobNote("job.done", "install-1")
}

// report waits for a check's outcome.
func (fc *fakeCore) report(jobID string) types.VerifyReport {
	fc.t.Helper()
	var u plugins.JobUpdate
	_ = json.Unmarshal(fc.waitJobNote("job.done", jobID), &u)
	if u.Verify == nil {
		fc.t.Fatalf("%s ended without a report", jobID)
	}
	return *u.Verify
}

func (fc *fakeCore) checked(run string, mandatory, optional int) {
	fc.event(run, "MessageVerifyingGame", map[string]any{"myGameId": 111})
	fc.event(run, "MessageVerifyGameProgress", map[string]any{"myGameId": 111, "myTotalProgress": 0.42})
	fc.event(run, "MessageVerifyGameCompleted", map[string]any{"myGameId": 111, "myCorruptedMandatoryFilesCount": mandatory, "myCorruptedOptionalFilesCount": optional})
}

// A check only reads: it reports the client's two damage counts as one, and
// repairs nothing. The client names no count of files checked.
func TestVerify(t *testing.T) {
	for _, damage := range [][2]int{{0, 0}, {2, 1}} {
		sess, fc, _ := updateStart(t, nil)
		begin(t, sess, fc, "game.verify", "r1", "verify-1", map[string]any{"repair": false})
		if check := fc.waitSend("MessageVerifyGame"); payloadNum(check, "myGameId") != 111 {
			t.Errorf("MessageVerifyGame = %+v, want game 111", check.Payload)
		}
		fc.checked("r1", damage[0], damage[1])
		fc.quits("r1", "verify-1")
		if got, want := fc.report("verify-1"), (types.VerifyReport{Damaged: damage[0] + damage[1]}); got != want {
			t.Errorf("report = %+v, want %+v", got, want)
		}
		var u plugins.JobUpdate
		_ = json.Unmarshal(fc.waitJobNote("job.progress", "verify-1"), &u)
		if u.Phase != "checking" || u.Percent == nil || *u.Percent != 42 {
			t.Errorf("progress = %+v, want 42%% checking", u)
		}
		fc.never("MessageVerifyGameRepair", "MessageDownloadGame")
	}
}

func TestVerifyThatFails(t *testing.T) {
	for event, want := range map[string]string{"MessageVerifyGameFailed": "n'a pas pu vérifier", "": "étape bloquée : MessageVerifyGame)"} {
		sess, fc, _ := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_T_STEP": "0.8"})
		begin(t, sess, fc, "game.verify", "r1", "verify-1", nil)
		fc.waitSend("MessageVerifyGame")
		if event != "" {
			fc.event("r1", event, map[string]any{"myGameId": 111})
		}
		fc.quits("r1", "verify-1")
		if msg := fc.jobError("verify-1"); !strings.Contains(msg, want) {
			t.Errorf("job error = %q, want %q", msg, want)
		}
	}
}

// A repair checks, repairs in the same run, follows the download to its end
// (MessageVerifyGameResolveCompleted is not it) and checks again: the report
// is what is wrong after it.
func TestRepair(t *testing.T) {
	sess, fc, _ := updateStart(t, nil)
	begin(t, sess, fc, "game.verify", "r1", "repair-1", map[string]any{"repair": true})
	fc.waitSend("MessageVerifyGame")
	fc.checked("r1", 2, 1)
	if fix := fc.waitSend("MessageVerifyGameRepair"); payloadNum(fix, "myGameId") != 111 {
		t.Errorf("MessageVerifyGameRepair = %+v, want game 111", fix.Payload)
	}
	fc.event("r1", "MessageGameStateUpdated", map[string]any{"myGameId": 111, "myState": 1, "myIsDownloadNeeded": true})
	fc.event("r1", "MessageVerifyGameResolveCompleted", map[string]any{"myGameId": 111})
	fc.noOutcome("repair-1")
	fc.never("MessageShutdown")
	if g := listed(t, sess, "111"); !g.Installed {
		t.Error("a game under repair reads as not installed")
	}
	fc.download("r1")
	fc.event("r1", "MessageDownloadProgress", progress("111", 10, 40))
	fc.event("r1", "MessageInstallCompleted", map[string]any{"myGameId": 111})
	fc.event("r1", "MessageDownloadCompleted", map[string]any{"myGameId": 111})
	fc.waitSend("MessageVerifyGame")
	fc.checked("r1", 1, 0)
	fc.quits("r1", "repair-1")
	if got, want := fc.report("repair-1"), (types.VerifyReport{Damaged: 1, Repaired: 2}); got != want {
		t.Errorf("report = %+v, want %+v", got, want)
	}
	fc.never("MessagePauseDownload")
}

// A canceled check is canceled in the client; a repair's download is paused,
// like an update's.
func TestVerifyCanceled(t *testing.T) {
	t.Run("check", func(t *testing.T) {
		sess, fc, _ := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_T_REPLY": "3"})
		begin(t, sess, fc, "game.verify", "r1", "verify-1", nil)
		fc.waitSend("MessageVerifyGame")
		call(t, sess, "job.cancel", map[string]any{"jobId": "verify-1"}, nil)
		if stop := fc.waitSend("MessageCancelVerifyGame"); payloadNum(stop, "myGameId") != 111 {
			t.Errorf("MessageCancelVerifyGame = %+v, want game 111", stop.Payload)
		}
		// The client never answers it (seen live): nothing waits for that.
		waitFor(t, "the client to be asked to quit", time.Second, func() bool { return fc.sendCount("MessageShutdown") == 1 })
		fc.quits("r1", "verify-1")
		fc.noOutcome("verify-1")
		fc.never("MessagePauseDownload")
	})
	t.Run("repair", func(t *testing.T) {
		sess, fc, _ := updateStart(t, nil)
		begin(t, sess, fc, "game.verify", "r1", "repair-1", map[string]any{"repair": true})
		fc.waitSend("MessageVerifyGame")
		fc.checked("r1", 1, 0)
		fc.waitSend("MessageVerifyGameRepair")
		fc.download("r1")
		time.Sleep(200 * time.Millisecond)
		call(t, sess, "job.cancel", map[string]any{"jobId": "repair-1"}, nil)
		fc.waitSend("MessagePauseDownload") // no word on it: the client is asked to quit all the same
		fc.quits("r1", "repair-1")
		fc.noOutcome("repair-1")
		fc.never("MessageCancelVerifyGame", "MessageCancelDownload")
	})
}

// A launch of a game with an update to do: one the game can do without is
// declined, one it needs ends the launch and says so. No licence is ever
// accepted there.
func TestLaunchWithAPendingPatch(t *testing.T) {
	start := func(t *testing.T) (*plugtest.Session, *fakeCore) {
		sess, fc, prefix := updateStart(t, nil)
		plantKept(t, sess, prefix, `{"id":"111","title":"PoP","state":3,"installDir":"C:\\Games\\PoP"}`)
		fc.library = ownedStates(map[string]any{"myHasPendingPatch": false, "myIsAutoPatchEnabled": false})
		call(t, sess, "game.launchSpec", map[string]any{"id": "111"}, nil)
		fc.login("r1", "")
		fc.waitSend("MessagePlayGame")
		fc.event("r1", "MessageGamePatchInit", map[string]any{"myGameId": 111, "myIsLaunchOfflineSupported": true})
		return sess, fc
	}
	status := playStatus
	t.Run("optional", func(t *testing.T) {
		sess, fc := start(t)
		fc.event("r1", "MessageGamePatchInfo", map[string]any{"myIsForced": false, "myIsRequired": false, "myIsNewPatch": true})
		fc.waitSend("MessageGamePatchDeclined")
		fc.event("r1", "MessagePlayStart", map[string]any{"myGameId": 111})
		fc.event("r1", "MessagePlaySessionStarted", map[string]any{"myGameId": 111})
		waitFor(t, "the game to run", 5*time.Second, func() bool { state, _ := status(t, sess); return state == "running" })
		fc.never("MessageShutdown", "MessageGamePatchAccepted", "MessageCancelPlay")
	})
	for _, tc := range []struct {
		name, event string
		payload     map[string]any
	}{
		{"required", "MessageGamePatchInfo", map[string]any{"myIsForced": false, "myIsRequired": true}},
		{"forced", "MessageGamePatchInfo", map[string]any{"myIsForced": true, "myIsRequired": false}},
		{"licence", "MessageGamePatchAcceptLicenseRequired", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, fc := start(t)
			fc.event("r1", tc.event, tc.payload)
			fc.waitSend("MessageCancelPlay")
			fc.waitSend("MessageShutdown")
			fc.event("r1", "MessagePlayEnd", map[string]any{"myGameId": 111})
			fc.state("r1", "closed", "")
			time.Sleep(200 * time.Millisecond)
			if state, label := status(t, sess); state != "idle" || !strings.Contains(label, "doit être mis à jour") {
				t.Errorf("status = %s %q, want idle, the update needed first", state, label)
			}
			if g := listed(t, sess, "111"); !g.UpdateAvailable {
				t.Error("the needed update isn't to do")
			}
			fc.never("MessageGamePatchAccepted", "MessageGamePatchLicensesAccepted", "MessageGamePatchDeclined")
		})
	}
}

// Updates and checks have no visible way: without the hidden client they are
// refused with why, and never fall back to a uplay:// command.
func TestUpdateAndVerifyNeedTheHiddenClient(t *testing.T) {
	procSys := t.TempDir()
	_ = os.MkdirAll(filepath.Join(procSys, "user"), 0o755)
	if err := os.WriteFile(filepath.Join(procSys, "user", "max_user_namespaces"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess, _, _ := updateStart(t, map[string]string{"PLATYPUS_UBISOFT_PROC_SYS": procSys})
	for _, method := range []string{"game.update", "game.verify"} {
		err := sess.Call(method, map[string]any{"id": "111", "jobId": "j"}, nil)
		if err == nil || !strings.Contains(err.Error(), "ne peut pas s'exécuter en arrière-plan") {
			t.Errorf("%s: %v, want why the hidden client can't run", method, err)
		}
	}
	sess, _, _ = updateStart(t, nil)
	for _, method := range []string{"game.update", "game.verify"} {
		if err := sess.Call(method, map[string]any{"id": "635", "jobId": "j"}, nil); err == nil || !strings.Contains(err.Error(), "not installed") {
			t.Errorf("%s of a game that isn't installed: %v", method, err)
		}
		wantCode(t, sess, method, map[string]any{"id": "111"}, -32602)
	}
	var init struct {
		Capabilities []string `json:"capabilities"`
	}
	call(t, sess, "initialize", map[string]any{"api": 1, "protocols": []string{"1.27", "1.28"}}, &init)
	if slices.Contains(init.Capabilities, "verify") {
		t.Errorf("capabilities over 1.28 = %v, want no verify: the core can't run its client", init.Capabilities)
	}
	wantCode(t, sess, "game.verify", map[string]any{"id": "111", "jobId": "j"}, -32601)
}
