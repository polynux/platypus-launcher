package app

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"platypus/internal/apperr"
	"platypus/internal/jobs"
	"platypus/internal/plugins"
	"platypus/internal/types"
)

// Job terms (protocol 1.26, docs/plugins/protocol.md "Job terms"): a
// licence a store client shows in the middle of a job, which the plugin
// learns only then (Terms 1.11 lists terms before anything is queued). The
// plugin sends job.terms; Platypus shows the text and the user accepts it,
// or the job is canceled. Acceptance is kept per (term id, version) and
// game with the 1.11 terms, so a licence already accepted for the game is
// answered at once, without asking again.

// jobTermsVersion is the first protocol revision with job.terms.
var jobTermsVersion = plugins.Version{Major: 1, Minor: 26}

const (
	maxJobTerms     = 8
	maxJobTermField = 256
	maxJobTermText  = 1 << 20
)

// validJobTerms checks a job.terms list: one to maxJobTerms terms, each
// with an id and a version, short UTF-8 fields and a text of at most 1 MiB.
func validJobTerms(terms []types.JobTerm) error {
	if len(terms) == 0 || len(terms) > maxJobTerms {
		return fmt.Errorf("job.terms needs 1 to %d terms, got %d", maxJobTerms, len(terms))
	}
	for _, t := range terms {
		if t.ID == "" || t.Version == "" {
			return fmt.Errorf("a job term needs an id and a version")
		}
		if len(t.ID) > maxJobTermField || len(t.Version) > maxJobTermField || len(t.Title) > maxJobTermField {
			return fmt.Errorf("job term %q: id, version and title are at most %d bytes", t.ID, maxJobTermField)
		}
		if len(t.Text) > maxJobTermText {
			return fmt.Errorf("job term %q: the text is over 1 MiB", t.ID)
		}
		if !utf8.ValidString(t.ID + t.Version + t.Title + t.Text) {
			return fmt.Errorf("job term %q isn't UTF-8", t.ID)
		}
	}
	return nil
}

// jobTerms takes a plugin's job.terms. A plugin below 1.26 never
// negotiated it; another plugin's job, or one not running, is ignored like
// any job update. Unreadable terms fail the job (it would wait forever);
// terms the user already accepted for the game are answered at once.
func (a *App) jobTerms(source string, u plugins.JobUpdate) {
	if !a.plugins.Runtime(source).Speaks(jobTermsVersion) {
		return
	}
	list := a.jobs.List()
	i := slices.IndexFunc(list, func(j types.Job) bool { return j.ID == u.JobID })
	if i < 0 || list[i].Source != source || list[i].State != jobs.StateRunning {
		return
	}
	job := list[i]
	if err := validJobTerms(u.Terms); err != nil {
		a.warnf("job terms from %s: %v", source, err)
		a.jobs.Notify(source, "job.failed", plugins.JobUpdate{JobID: u.JobID, Error: "the store sent a licence Platypus can't show: " + err.Error()})
		return
	}
	accepted := a.settings.AcceptedTerms(job.GameID)
	known := func(t types.JobTerm) bool {
		return slices.ContainsFunc(accepted, func(r types.TermAcceptance) bool { return r.ID == t.ID && r.Version == t.Version })
	}
	if !slices.ContainsFunc(u.Terms, func(t types.JobTerm) bool { return !known(t) }) {
		a.termsAccepted(source, u.JobID)
		return
	}
	a.jobs.Notify(source, "job.terms", u)
}

// termsAccepted tells the plugin the user accepted its job's terms.
func (a *App) termsAccepted(source, jobID string) {
	id, _ := json.Marshal(jobID)
	if err := a.plugins.Notify(source, "job.termsAccepted", map[string]json.RawMessage{"jobId": id}); err != nil {
		a.warnf("job terms: job.termsAccepted to %s: %v", source, err)
	}
}

// AnswerJobTerms answers the licence a running job waits on (protocol
// 1.26 job.terms): accept records it for the game and lets the job go on;
// refuse cancels the job like the Cancel button.
func (a *App) AnswerJobTerms(id string, accept bool) error {
	job, ok := a.jobs.TakeTerms(id)
	if !ok {
		return apperr.New("terms.noJobTerms", "this download isn't waiting for a licence any more", nil)
	}
	if !accept {
		return a.CancelJob(id)
	}
	now := time.Now().Unix()
	records := make([]types.TermAcceptance, 0, len(job.Terms))
	for _, t := range job.Terms {
		records = append(records, types.TermAcceptance{ID: t.ID, Version: t.Version, At: now})
	}
	if err := a.settings.AcceptTerms(job.GameID, records); err != nil {
		// The user accepted: the job goes on; only the record is lost.
		a.warnf("job terms: keeping the acceptance for %s: %v", job.GameID, err)
	}
	a.termsAccepted(job.Source, id)
	return nil
}
