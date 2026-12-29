package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// Updates, checks and repairs in a stage-1 run (issue #10), and the client's
// own downloads (docs/research/ubisoft-light-client.md §4).
//
// Platypus decides when a game updates, never the client. The client patches
// by itself unless told not to, and may start at sign-in, before the page
// swap: every run turns that off for the installed games, and pauses (never
// cancels) a download that isn't its own job's. The game then has an update to
// do, which Platypus runs as a job like any other.

// The client's download states (myState).
const (
	downloadPaused    = 3
	downloadFailure   = 5
	downloadCancelled = 6
	downloadCompleted = 7
)

// maxSteers bounds how often one run pauses or resumes the client's downloads:
// a client that keeps doing the opposite isn't argued with forever.
const maxSteers = 20

// queuedDownload is one entry of the client's download queue.
type queuedDownload struct {
	ID     json.RawMessage `json:"myId"`
	State  *int            `json:"myState"`
	Active bool            `json:"myIsActive"`
}

// observeDownload keeps what the client says of its downloads, and steers
// them.
func (r *s1Run) observeDownload(ev s1Event) {
	note := func(d queuedDownload) {
		id := strings.Trim(string(d.ID), `"`)
		if id == "" || d.State == nil {
			return
		}
		switch *d.State {
		case downloadFailure, downloadCancelled, downloadCompleted:
			r.dropDownload(id)
			return
		}
		r.downloads[id] = *d.State
		if d.Active {
			r.active = id
		}
	}
	switch ev.Name {
	case "MessageGameDownloadAdded":
		var d queuedDownload
		_ = json.Unmarshal(ev.field("myDownload"), &d)
		note(d)
	case "QueryResultGetDownloadQueue":
		var list []queuedDownload
		_ = json.Unmarshal(ev.field("myDownloads"), &list)
		for _, d := range list {
			note(d)
		}
		r.paused = r.paused || string(ev.field("myIsPaused")) == "true"
		r.queueRead = true
	case "MessageGameDownloadActiveChanged":
		r.active = ev.game()
	case "MessageDownloadStateUpdated":
		var d queuedDownload
		_ = json.Unmarshal(ev.P, &d)
		// Running is active, whoever said so first.
		d.Active = d.State != nil && *d.State != 0 && *d.State != downloadPaused
		note(d)
	case "MessageDownloadProgress":
		if g := ev.game(); g != "" {
			r.downloads[g], r.active = 2, g
		}
	case "MessageDownloadResumed":
		// The client resumes by itself after a game session.
		r.paused = false
	case "MessageDownloadCompleted":
		g := ev.game()
		r.dropDownload(g)
		delete(r.updates, g) // whether that was its update is the client's word
		if g == r.own {
			r.own, r.fetching = "", false
		}
	case "MessageDownloadFailed":
		r.dropDownload(ev.game())
	default:
		return
	}
	r.steer()
}

func (r *s1Run) dropDownload(id string) {
	delete(r.downloads, id)
	if r.active == id {
		r.active = ""
	}
}

// markUpdate says whether app has an update to do, over what the client says
// in this run: its own word on it (myHasPendingPatch) comes late, and stayed
// true after a finished update live.
func (r *s1Run) markUpdate(app string, due bool) {
	if app == "" {
		return
	}
	r.updates[app] = due
	r.keepUpdates(0)
}

// keepUpdates keeps what markUpdate said; at is when an update the client still
// calls pending ran, else 0 (see keepUpdates in library.go).
func (r *s1Run) keepUpdates(at int64) {
	if err := keepUpdates(r.prefix, r.updates, at); err != nil {
		logf("warning", "stage 1 run "+r.id+": a game's update wasn't kept ("+err.Error()+")")
	}
}

// steer has the client download this run's own game, once its job asked for
// it, and nothing else. Nothing is sent before the page swap.
func (r *s1Run) steer() {
	if !r.ready || r.finishing.Load() {
		return
	}
	for id := range r.downloads {
		if due, known := r.updates[id]; id != r.own && (!known || !due) {
			r.markUpdate(id, true)
		}
	}
	other := r.active != "" && r.active != r.own
	running := other && r.downloads[r.active] != downloadPaused
	if r.steers >= maxSteers {
		return
	}
	switch {
	case r.fetching && (other || r.paused || r.downloads[r.own] == downloadPaused):
		r.steers++
		r.active, r.paused = r.own, false
		delete(r.downloads, r.own) // until the client says how it goes
		if r.sent("MessageSetActiveDownload", map[string]any{"myId": r.own}) {
			r.sent("MessageResumeDownload", nil)
		}
	case !r.fetching && running && !r.paused:
		r.steers++
		logf("info", "stage 1 run "+r.id+": the client downloads "+r.active+" by itself; pausing it")
		r.paused = r.sent("MessagePauseDownload", nil)
	}
}

// sent is send for what the run goes on without.
func (r *s1Run) sent(name string, payload map[string]any) bool {
	err := r.send(name, payload)
	if err != nil {
		logf("warning", "stage 1 run "+r.id+": "+name+" wasn't delivered")
	}
	return err == nil
}

// autoPatchOff turns the client's own updates off for app, and asks it to
// confirm (observe logs one that stays on). It says whether the client got it.
func (r *s1Run) autoPatchOff(app string) bool {
	if r.finishing.Load() {
		return false
	}
	id := gameNumber(app)
	got := r.sent("MessageEnableGameAutoPatching", map[string]any{"myProductId": id, "myEnabled": false}) &&
		r.sent("QueryGetGameAutoPatchSettings", map[string]any{"myProductId": id})
	if got {
		r.asked[app] = true
	}
	return got
}

// settle waits for the client's library, which the login asked for, up to
// bound, then a moment for the auto-patch settings its answer led to
// (observe): a client that quits before it took them goes on updating games by
// itself. Every run does before it asks the client to quit (shutdown).
func (r *s1Run) settle(bound time.Duration) error {
	if err := r.awaitLibrary(bound); err != nil {
		return err
	}
	if len(r.asked) == 0 {
		return nil
	}
	_, err := r.wait(s1Timeout("REPLY"), "QueryResultGetGameAutoPatchSettings", func(s1Item) bool { return len(r.asked) == 0 }, nil)
	if errKind(err) == "timeout" {
		logf("info", "stage 1 run "+r.id+": the client didn't confirm its auto-patch setting")
		clear(r.asked)
		return nil
	}
	return err
}

// awaitLibrary waits for the client's library of this run, up to bound, and for
// every answer it still owes.
func (r *s1Run) awaitLibrary(bound time.Duration) error {
	if r.listed && r.owed == 0 {
		return nil
	}
	_, err := r.wait(bound, "QueryResultGetConnectGameStateInfo", func(it s1Item) bool {
		return it.ev.Name == "QueryResultGetConnectGameStateInfo" && r.owed == 0
	}, nil)
	return err
}

// askLibrary asks the client for its library (observe keeps the answer).
func (r *s1Run) askLibrary() bool {
	if !r.sent("QueryGetConnectGameStateInfo", nil) {
		return false
	}
	r.owed++
	return true
}

// queued says whether the client still has a download of the job's game in its
// queue, paused or going on by itself since the sign-in. The job then goes on
// with that one (follow, steer): asked anew, a repair wiped its files and
// failed live.
func (r *s1Run) queued() (bool, error) {
	known := func() bool { _, ok := r.downloads[r.job.app]; return ok }
	if !known() && !r.queueRead {
		_, err := r.wait(s1Timeout("REPLY"), "QueryResultGetDownloadQueue", func(s1Item) bool { return known() || r.queueRead }, nil)
		if err != nil && errKind(err) != "timeout" {
			return false, err
		}
	}
	return known(), nil
}

// askAgain has the client answer its library once more, and says whether it did
// in time. Answers don't say which query they are for: one still owed from
// before comes first, and never passes for this one.
func (r *s1Run) askAgain() (bool, error) {
	if err := r.awaitLibrary(s1Timeout("REPLY")); err != nil && errKind(err) != "timeout" {
		return false, err
	}
	if !r.askLibrary() {
		return false, nil
	}
	err := r.awaitLibrary(s1Timeout("CALL"))
	if errKind(err) == "timeout" {
		return false, nil
	}
	return err == nil, err
}

// update has the client bring the game up to date, from its own Update
// button's message to MessageDownloadCompleted. A download it has queued from
// before, or finished by itself at sign-in, may be a repair's: that one is
// followed first, and the client then says whether an update is left.
func (r *s1Run) update() error {
	app := r.job.app
	queued, err := r.queued()
	if err != nil {
		return err
	}
	left := true
	if queued || r.own == "" {
		if queued {
			if err := r.follow("MessageDownloadCompleted", "MessageResumeDownload"); err != nil {
				return err
			}
		}
		answered, err := r.askAgain()
		if err != nil {
			return err
		}
		left = !answered || keptGameOf(r.prefix, app).pending()
	}
	if left {
		if err := r.download(); err != nil {
			return err
		}
	}
	logf("info", "stage 1 run "+r.id+": update completed")
	r.finish(func() bool { return true }, "")
	return nil
}

// download asks for the game's update and follows it. Once it ran, the client
// is asked whether it still calls one pending (seen live): only then is that
// flag set aside (updateSettled).
func (r *s1Run) download() error {
	app := r.job.app
	err := r.send("MessageDownloadGame", map[string]any{"myGameId": gameNumber(app), "myDownloadTriggerInfo": map[string]any{
		"myBrandedInstallerInfo": map[string]any{"myId": "SHELL"}, "myInitiator": 5}})
	if err != nil {
		return err
	}
	err = r.follow("MessageDownloadCompleted", "MessageDownloadGame")
	var stopped *s1Error
	if errors.As(err, &stopped) && stopped.kind == "timeout" && stopped.msg == "MessageDownloadGame" && r.listed && !keptGameOf(r.prefix, app).Update {
		logf("info", "stage 1 run "+r.id+": the client has no update for "+app)
		r.own, r.fetching = "", false
		return nil
	}
	if err != nil {
		return err
	}
	r.markUpdate(app, false)
	delete(r.updates, app) // the client's word again
	answered, err := r.askAgain()
	switch {
	case err != nil && errKind(err) != "closed":
		return err
	case !answered:
		// An answer from before the update may have come: it says nothing of it.
		r.markUpdate(app, false)
		logf("info", "stage 1 run "+r.id+": the client didn't say whether "+app+" still has a pending update")
	case keptGameOf(r.prefix, app).pending():
		r.updates[app] = false
		r.keepUpdates(time.Now().Unix())
		delete(r.updates, app)
		logf("info", "stage 1 run "+r.id+": the client still calls the update of "+app+" pending after it ran")
	default:
		logf("info", "stage 1 run "+r.id+": the client cleared the pending update of "+app)
	}
	return nil
}

// follow follows this run's download to the message that ends it, answering
// what the client asks on the way like an install. asked is the message the
// download has to answer first ("" when it already did): one that never starts
// is a client that doesn't answer.
func (r *s1Run) follow(end, asked string) error {
	app := r.job.app
	r.own, r.fetching = app, true
	r.steer()
	_, started := r.downloads[app]
	began := time.Now()
	lastNews, lastPush := began, began
	for {
		it, err := r.wait(min(s1Timeout("POLL"), s1Timeout("STEP")), end, func(it s1Item) bool {
			ev := it.ev
			if it.kind != "event" || (ev.game() != "" && ev.game() != app) {
				return false
			}
			switch ev.Name {
			case end, "MessageDownloadFailed", "MessageDownloadSetupFailed", "MessageNewerVersionPartiallyDownloaded", "MessageVerifyGameFailed":
				return true
			case "MessageDownloadStateUpdated":
				state := string(ev.field("myState"))
				return state == fmt.Sprint(downloadFailure) || state == fmt.Sprint(downloadCancelled)
			}
			return strings.HasPrefix(ev.Name, "MessageDownloadSetup") && strings.HasSuffix(ev.Name, "Required")
		}, func(ev s1Event) {
			lastNews = time.Now()
			if ev.game() != app && ev.game() != "" {
				return
			}
			_, known := r.downloads[app]
			started = started || known || (ev.game() == app && strings.HasPrefix(ev.Name, "MessageDownload"))
			if (ev.Name == "MessageDownloadProgress" || ev.Name == "QueryResultDownloadProgress") && r.progress(ev) && ev.Name == "MessageDownloadProgress" {
				lastPush = time.Now()
			}
		})
		switch {
		case err == nil && it.ev.Name == end:
			return nil
		case err == nil:
			started, lastNews = true, time.Now()
			if err := r.answer(it.ev); err != nil {
				return err
			}
			continue
		case errKind(err) != "timeout":
			return err
		case asked != "" && !started:
			if time.Since(began) >= s1Timeout("STEP") {
				return s1Fail("timeout", asked)
			}
			continue
		case time.Since(lastNews) > s1Timeout("IDLE"):
			return s1Fail("timeout", end)
		}
		if time.Since(lastPush) >= s1Timeout("POLL") {
			if err := r.send("QueryDownloadProgress", map[string]any{"myGameId": gameNumber(app)}); err != nil {
				return err
			}
		}
	}
}

// answer answers what the client asks during a download, or says why the
// download can't go on.
func (r *s1Run) answer(ev s1Event) error {
	switch ev.Name {
	case "MessageDownloadSetupLanguageRequired":
		return r.answerLanguage(ev)
	case "MessageDownloadSetupInstallDirRequired":
		return r.answerFolder(ev)
	case "MessageDownloadSetupLicensesAcceptanceRequired":
		return r.answerLicence(ev)
	case "MessageNewerVersionPartiallyDownloaded":
		return r.send("MessageNewerVersionContinueDownload", map[string]any{"myGameId": gameNumber(r.job.app)})
	case "MessageVerifyGameFailed":
		if r.job.action != "repair" {
			return s1Fail("user", tr("verify_failed"))
		}
		return s1Fail("user", tr("repair_failed"))
	case "MessageDownloadFailed", "MessageDownloadStateUpdated":
		return downloadError(ev, "error_unknown", "error_disk", "error_disk_full", "error_disk_access")
	case "MessageDownloadSetupFailed":
		return downloadError(ev, "error_unknown", "error_rights", "error_folder", "error_network", "error_path")
	}
	return s1Fail("user", fmt.Sprintf(tr("download_prompt"), ev.Name))
}

// downloadError is a failed download as the user reads it; reasons are the
// client's myError values, in order.
func downloadError(ev s1Event, reasons ...string) error {
	code := 0
	_ = json.Unmarshal(ev.field("myError"), &code)
	if code < 0 || code >= len(reasons) {
		code = 0
	}
	return s1Fail("user", fmt.Sprintf(tr("download_failed"), tr(reasons[code])))
}

// verifyReport is job.done's verify (protocol 1.4). The client only counts
// the damaged files: how many it checked isn't known (0), and missing ones are
// among the damaged.
type verifyReport struct {
	Checked  int `json:"checked"`
	Damaged  int `json:"damaged"`
	Missing  int `json:"missing"`
	Repaired int `json:"repaired"`
}

// repairFile keeps the last repair's jobId and how many damaged files it found:
// resumed after a pause, it only sees what is left.
func repairFile() string { return pyJoin(dataDir(), "repair") }

// verify has the client check the game's files, and repair them for a repair
// job. The client only repairs in the run whose check found the damage, and
// says nothing of the result: a second check does. A repair the client still
// has queued is finished first, and may leave nothing else to do.
func (r *s1Run) verify() error {
	repair := r.job.action == "repair"
	resume := func() error {
		err := r.follow("MessageDownloadCompleted", "MessageResumeDownload")
		r.own = r.job.app // one that shows later is this job's too
		return err
	}
	counted := 0 // the damage this job found before it was paused
	if repair {
		queued, err := r.queued()
		if err == nil && queued {
			data, _ := os.ReadFile(repairFile())
			if job, n, _ := strings.Cut(string(data), "\n"); job == r.job.key {
				counted, _ = strconv.Atoi(n)
			}
			err = resume()
		}
		if err != nil {
			return err
		}
	}
	damaged, err := r.check()
	if err != nil {
		return err
	}
	report := verifyReport{Damaged: damaged}
	damaged = max(damaged, counted)
	if _, queued := r.downloads[r.job.app]; repair && queued && damaged > 0 {
		// It showed during the check.
		if err := resume(); err != nil {
			return err
		}
		if report.Damaged, err = r.check(); err != nil {
			return err
		}
	}
	if repair && report.Damaged > 0 {
		if err := os.WriteFile(repairFile(), []byte(r.job.key+"\n"+strconv.Itoa(damaged)), 0o644); err != nil {
			logf("warning", "stage 1 run "+r.id+": the damage found wasn't kept ("+err.Error()+")")
		}
		if err := r.send("MessageVerifyGameRepair", map[string]any{"myGameId": gameNumber(r.job.app)}); err != nil {
			return err
		}
		if err := r.follow("MessageDownloadCompleted", "MessageVerifyGameRepair"); err != nil {
			return err
		}
		if report.Damaged, err = r.check(); err != nil {
			return err
		}
	}
	if repair {
		report.Repaired = max(0, damaged-report.Damaged)
	}
	r.report = &report
	logf("info", "stage 1 run "+r.id+": "+r.job.action+" completed")
	r.finish(func() bool { return true }, "")
	return nil
}

// check runs one check of the game's files and returns how many are damaged.
func (r *s1Run) check() (int, error) {
	app := r.job.app
	r.checking = true
	if err := r.send("MessageVerifyGame", map[string]any{"myGameId": gameNumber(app)}); err != nil {
		return 0, err
	}
	percent := -1.0
	names := []string{"MessageVerifyingGame", "MessageVerifyGameProgress", "MessageVerifyGameCompleted", "MessageVerifyGameFailed", "MessageVerifyGameCancelled"}
	for bound, what := s1Timeout("STEP"), "MessageVerifyGame"; ; bound, what = s1Timeout("IDLE"), "MessageVerifyGameCompleted" {
		ev, err := r.waitFor(bound, nil, names...)
		if err != nil {
			if errKind(err) == "timeout" {
				err = s1Fail("timeout", what)
			}
			return 0, err
		}
		switch ev.Name {
		case "MessageVerifyGameProgress":
			var total float64
			if json.Unmarshal(ev.field("myTotalProgress"), &total) != nil {
				continue
			}
			// One push per file: only whole percents are passed on.
			if p := math.Floor(total*100 + 1e-6); p != percent && !r.canceled() {
				percent = p
				notify("job.progress", map[string]any{"jobId": r.job.id, "phase": "checking", "percent": p})
			}
		case "MessageVerifyGameCompleted":
			r.checking = false
			var mandatory, optional int
			_ = json.Unmarshal(ev.field("myCorruptedMandatoryFilesCount"), &mandatory)
			_ = json.Unmarshal(ev.field("myCorruptedOptionalFilesCount"), &optional)
			return mandatory + optional, nil
		case "MessageVerifyGameFailed", "MessageVerifyGameCancelled":
			r.checking = false
			return 0, s1Fail("user", tr("verify_failed"))
		}
	}
}

// cancel ends the run of a canceled (or paused) job. Over 1.29 the core tells
// the plugin first and waits: the download is paused, with what it fetched
// kept for the same job later, or the check canceled, and the client quits by
// itself. One whose page isn't up can't be asked, and an uninstall must not go
// on: those are stopped at once. An older core already stopped the run.
func (r *s1Run) cancel() {
	if r.job == nil || !negotiatedSince("1.29") || r.closed || r.finishing.Load() {
		return
	}
	if !r.attached || r.job.action == "uninstall" {
		r.stop()
		return
	}
	fetching := r.fetching
	r.own, r.fetching, r.hurried = "", false, true
	switch {
	case r.checking: // the client never answers it (seen live)
		r.sent("MessageCancelVerifyGame", map[string]any{"myGameId": gameNumber(r.job.app)})
	case fetching && r.sent("MessagePauseDownload", nil):
		r.paused = true
		_, _ = r.waitFor(s1Timeout("REPLY"), nil, "MessageDownloadPaused")
	}
	r.shutdown()
}

// patchAnswer answers the update the client offers during a launch, on a client
// that offers it here: the one tested live asks in a window of its own, so play
// doesn't start a game with a pending one. One the
// game can do without is declined. One it needs, or that comes with a licence,
// ends the launch: updates are Platypus's jobs, and nothing is accepted here.
func (r *s1Run) patchAnswer(ev s1Event) error {
	if ev.Name == "MessageGamePatchInfo" && string(ev.field("myIsRequired")) != "true" && string(ev.field("myIsForced")) != "true" {
		return r.send("MessageGamePatchDeclined", nil)
	}
	r.markUpdate(r.launch, true)
	r.sent("MessageCancelPlay", nil)
	return s1Fail("user", tr("needs_update"))
}
