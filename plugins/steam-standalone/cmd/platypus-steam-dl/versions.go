// Branches, beta passwords and version targets from PICS app info
// (protocol 1.3, docs/plugins/protocol.md, "Versions"). Branch metadata
// comes from depots/branches/<name> (buildid, timeupdated, description,
// pwdrequired), confirmed live, plus per-depot manifests/<branch>/gid.
// The plugin's versions.list and versions.unlock are served by the
// `versions` and `unlock` subcommands; installs resolve their target here
// so one CM session covers the PICS read and the download.
package main

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"platypus/internal/steam"
	"platypus/internal/steamcm"
)

// notFoundError marks an unknown app: the plugin turns it into a plain
// error for the user, not a "try again later".
type notFoundError struct{ msg string }

func (e notFoundError) Error() string { return e.msg }

// notFoundOr maps "no product info" to not-found, everything else to a
// call error.
func notFoundOr(op string, appID uint32, err error) error {
	var ce *steamcm.CMError
	if errors.As(err, &ce) && strings.Contains(ce.Msg, "no product info") {
		return notFoundError{msg: fmt.Sprintf("Steam has no product info for app %d", appID)}
	}
	return callErr(op, err)
}

// refused reports a server refusal (EResult set, e.g. a wrong beta
// password) as opposed to a dropped connection (EResult 0): only the
// former is an answer, the latter must error.
func refused(err error) bool {
	var ce *steamcm.CMError
	return errors.As(err, &ce) && ce.EResult != 0
}

// branchInfo is one PICS branch with the manifest gid per depot that
// carries it. Manifests only lists depots with a gid for this branch.
type branchInfo struct {
	Name        string            `json:"name"`
	BuildID     string            `json:"build_id"`
	TimeUpdated string            `json:"time_updated,omitempty"`
	Description string            `json:"description,omitempty"`
	PwdRequired bool              `json:"pwd_required"`
	Manifests   map[uint32]uint64 `json:"manifests"`
}

// versionTarget mirrors the plugin protocol's install target: a channel, a
// build, typed values (manual.input, one manifest per depot per line), and
// for a build from the install history the reference Platypus kept.
type versionTarget struct {
	Channel    string            `json:"channel,omitempty"`
	Build      string            `json:"build,omitempty"`
	Manual     map[string]string `json:"manual,omitempty"`
	ArchiveRef json.RawMessage   `json:"archiveRef,omitempty"`
}

// resolvedTarget is what fetchDepots downloads: the branch for the request
// codes, the manifest gid overrides, and the build id to record.
type resolvedTarget struct {
	branch      string
	password    string
	manifests   map[uint32]uint64
	build       string
	versionName string
	launch      []launchEntry
}

// parseBranches reads the PICS branch list. "public" comes first, the rest
// sort by name. Apps without a branches section (old fixtures, minimal
// entries) get a synthesized public branch from the depots' public
// manifests, so installs without a target keep working; an app with
// neither is an error, never an empty list that could install the wrong
// build.
func parseBranches(kv *steam.KV) ([]branchInfo, error) {
	depots := kv.Get("depots")
	if depots == nil {
		return nil, fmt.Errorf("app has no depots section")
	}
	// Per-depot manifests per branch, keyed depot -> branch -> gid.
	byDepot := map[uint32]map[string]uint64{}
	for id, d := range depots.Children {
		var depotID uint32
		fmt.Sscanf(id, "%d", &depotID)
		if depotID == 0 {
			continue
		}
		manifests := d.Get("manifests")
		if manifests == nil {
			continue
		}
		for branch, m := range manifests.Children {
			var gid uint64
			fmt.Sscanf(m.String("gid"), "%d", &gid)
			if gid == 0 {
				continue
			}
			if byDepot[depotID] == nil {
				byDepot[depotID] = map[string]uint64{}
			}
			byDepot[depotID][branch] = gid
		}
	}
	branches := map[string]*branchInfo{}
	brSection := depots.Get("branches")
	if brSection != nil {
		for name, b := range brSection.Children {
			bi := &branchInfo{
				Name:        name,
				BuildID:     b.String("buildid"),
				Description: b.String("description"),
				PwdRequired: b.String("pwdrequired") == "1",
				Manifests:   map[uint32]uint64{},
			}
			if ts := b.String("timeupdated"); ts != "" {
				if unix, err := strconv.ParseInt(ts, 10, 64); err == nil {
					bi.TimeUpdated = time.Unix(unix, 0).UTC().Format("2006-01-02")
				}
			}
			branches[name] = bi
		}
	}
	for depotID, perBranch := range byDepot {
		for branch, gid := range perBranch {
			bi, ok := branches[branch]
			if !ok {
				bi = &branchInfo{Name: branch, Manifests: map[uint32]uint64{}}
				branches[branch] = bi
			}
			bi.Manifests[depotID] = gid
		}
	}
	// Drop open branches with no manifests anywhere: not installable.
	// Locked branches stay listed even with none: live, their gids may
	// live only in encryptedmanifests (decrypted after an unlock) or be
	// absent. The plugin shows the channel locked with no builds instead
	// of dropping it.
	out := make([]branchInfo, 0, len(branches))
	for _, bi := range branches {
		if len(bi.Manifests) == 0 && !bi.PwdRequired {
			continue
		}
		out = append(out, *bi)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("app has no downloadable branches")
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == "public" {
			return true
		}
		if out[j].Name == "public" {
			return false
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// findBranch returns the branch with this name, or nil.
func findBranch(branches []branchInfo, name string) *branchInfo {
	for i := range branches {
		if branches[i].Name == name {
			return &branches[i]
		}
	}
	return nil
}

// branchForBuild returns the first branch (public first) at this build id.
func branchForBuild(branches []branchInfo, build string) *branchInfo {
	for i := range branches {
		if branches[i].BuildID == build {
			return &branches[i]
		}
	}
	return nil
}

// branchForManifests returns the first branch (public first) whose manifests
// cover every override gid, so a pinned set reinstalls under its own branch.
// A locked branch only counts when its password is stored (hasPassword):
// an old public build kept on a locked branch must not route there, or the
// install is refused (or lands under the wrong branch). Nil when no single
// branch carries them all.
func branchForManifests(branches []branchInfo, overrides map[uint32]uint64, hasPassword func(string) bool) *branchInfo {
	if len(overrides) == 0 {
		return nil
	}
	for i := range branches {
		if branches[i].PwdRequired && (hasPassword == nil || !hasPassword(branches[i].Name)) {
			continue
		}
		match := true
		for depot, gid := range overrides {
			if branches[i].Manifests[depot] != gid {
				match = false
				break
			}
		}
		if match {
			return &branches[i]
		}
	}
	return nil
}

// parseManualManifests reads manual.input: one manifest per depot per line,
// "depot: gid" (":" or "=" separates). Anything else is an error naming the
// line, so a typo never installs the default instead.
func parseManualManifests(input string) (map[uint32]uint64, error) {
	out := map[uint32]uint64{}
	for _, line := range strings.Split(input, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		sep := strings.IndexAny(line, ":=")
		if sep < 0 {
			return nil, fmt.Errorf("bad manifest line %q: want \"depot: gid\"", line)
		}
		depot64, err := strconv.ParseUint(strings.TrimSpace(line[:sep]), 10, 32)
		if err != nil || depot64 == 0 {
			return nil, fmt.Errorf("bad manifest line %q: want \"depot: gid\"", line)
		}
		gid, err := strconv.ParseUint(strings.TrimSpace(line[sep+1:]), 10, 64)
		if err != nil || gid == 0 {
			return nil, fmt.Errorf("bad manifest line %q: want \"depot: gid\"", line)
		}
		out[uint32(depot64)] = gid
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("type one manifest id per depot, like \"11: 1234567890\"")
	}
	return out, nil
}

// parseArchiveManifests reads the install history's reference:
// {"depots": {"<id>": "<gid>"}}.
func parseArchiveManifests(raw json.RawMessage) (map[uint32]uint64, error) {
	var ref struct {
		Depots map[string]string `json:"depots"`
	}
	if err := json.Unmarshal(raw, &ref); err != nil {
		return nil, fmt.Errorf("bad archive reference: %v", err)
	}
	out := map[uint32]uint64{}
	for idStr, gidStr := range ref.Depots {
		depot64, err := strconv.ParseUint(strings.TrimSpace(idStr), 10, 32)
		if err != nil || depot64 == 0 {
			return nil, fmt.Errorf("bad archive reference: depot %q", idStr)
		}
		gid, err := strconv.ParseUint(strings.TrimSpace(gidStr), 10, 64)
		if err != nil || gid == 0 {
			return nil, fmt.Errorf("bad archive reference: manifest %q", gidStr)
		}
		out[uint32(depot64)] = gid
	}
	return out, nil
}

// manualBuildID names a manifest-pinned set stably for the install ledger.
func manualBuildID(manifests map[uint32]uint64) string {
	depots := make([]uint32, 0, len(manifests))
	for d := range manifests {
		depots = append(depots, d)
	}
	sort.Slice(depots, func(i, j int) bool { return depots[i] < depots[j] })
	var sb strings.Builder
	for _, d := range depots {
		fmt.Fprintf(&sb, "%d:%d,", d, manifests[d])
	}
	sum := sha1.Sum([]byte(sb.String()))
	return fmt.Sprintf("manual-%.12x", sum)
}

// resolveTarget turns the install target into a branch, manifest overrides
// and the build id to record. No target means the default branch. A locked
// channel without its password is refused, and an explicit build that is no
// longer the branch's tip is refused too: both must error, never silently
// install another build.
func resolveTarget(branches []branchInfo, req request) (resolvedTarget, error) {
	passwordFor := func(branch string) string {
		if req.BranchPassword != "" {
			return req.BranchPassword
		}
		return req.BranchPasswords[branch]
	}
	locked := func(bi *branchInfo, pw string) error {
		if bi.PwdRequired && pw == "" {
			return fmt.Errorf("the %s branch is locked: enter its password first", bi.Name)
		}
		return nil
	}
	t := req.Target
	if t == nil {
		branch := req.Branch
		if branch == "" {
			branch = "public"
		}
		bi := findBranch(branches, branch)
		if bi == nil {
			return resolvedTarget{}, fmt.Errorf("Steam has no branch %q for app %d", branch, req.AppID)
		}
		pw := passwordFor(branch)
		if err := locked(bi, pw); err != nil {
			return resolvedTarget{}, err
		}
		return resolvedTarget{branch: branch, password: pw, build: bi.BuildID, versionName: bi.Name}, nil
	}
	overrides := map[uint32]uint64{}
	// Typed values with no usable input must error, never fall through
	// to the default branch.
	if len(t.Manual) > 0 && strings.TrimSpace(t.Manual["input"]) == "" {
		return resolvedTarget{}, fmt.Errorf("type one manifest id per depot, like \"11: 1122334455\"")
	}
	if input := strings.TrimSpace(t.Manual["input"]); input != "" {
		m, err := parseManualManifests(input)
		if err != nil {
			return resolvedTarget{}, err
		}
		for d, g := range m {
			overrides[d] = g
		}
	}
	if len(t.ArchiveRef) > 0 {
		m, err := parseArchiveManifests(t.ArchiveRef)
		if err != nil {
			return resolvedTarget{}, err
		}
		for d, g := range m {
			overrides[d] = g
		}
	}
	branch := ""
	if t.Channel != "" {
		branch = t.Channel
	} else if len(overrides) > 0 {
		if bi := branchForManifests(branches, overrides, func(branch string) bool { return passwordFor(branch) != "" }); bi != nil {
			branch = bi.Name
		} else {
			branch = "public"
		}
	} else if t.Build != "" {
		bi := branchForBuild(branches, t.Build)
		if bi == nil {
			return resolvedTarget{}, fmt.Errorf("Steam has no build %q for app %d", t.Build, req.AppID)
		}
		branch = bi.Name
	} else {
		branch = "public"
	}
	bi := findBranch(branches, branch)
	if bi == nil {
		return resolvedTarget{}, fmt.Errorf("Steam has no branch %q for app %d", branch, req.AppID)
	}
	pw := passwordFor(branch)
	if err := locked(bi, pw); err != nil {
		return resolvedTarget{}, err
	}
	// An explicit build pins exactly that build: with manifest overrides
	// the ledger's build id travels through, otherwise the branch must
	// still be at it.
	build := bi.BuildID
	versionName := bi.Name
	if len(overrides) > 0 {
		if t.Build != "" {
			build = t.Build
		} else {
			build = manualBuildID(overrides)
		}
		// A history build keeps its ledger name (or "build N"); the
		// generic label is only for typed input.
		if len(t.ArchiveRef) > 0 {
			versionName = "build " + build
		} else {
			versionName = "pinned manifests"
		}
	} else if t.Build != "" && t.Build != bi.BuildID {
		return resolvedTarget{}, fmt.Errorf("the %s branch is now at build %s, not %s: pick the version again", bi.Name, bi.BuildID, t.Build)
	} else if t.Build != "" {
		build = t.Build
	}
	return resolvedTarget{branch: branch, password: pw, manifests: overrides, build: build, versionName: versionName}, nil
}

// wrongPasswordError marks a refused beta password: Steam answered the
// CheckBetaPassword call (or the key opened another branch), as opposed
// to a dropped connection. Only this error drops the stored secret; a
// transport error with EResult 0 never does.
type wrongPasswordError struct {
	Branch string
	Err    error
}

func (e wrongPasswordError) Error() string {
	return fmt.Sprintf("wrong branch password for %q: %v", e.Branch, e.Err)
}

// sortedKeys lists a string map's keys in order, so multi-branch work
// doesn't depend on map iteration order.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// branchesForRequest parses the PICS branches and merges the private-beta
// sections of password branches, so depot selection sees plain manifests.
// A locked branch carries no plain manifests (live shape): its gids come
// from the private-beta section. A password branch is normally hidden from
// PICS entirely, so when the requested branch is missing it resolves here
// and joins the list; a listed locked branch just merges its gids. Either
// way the target below sees plain manifests. Shared by fetchDepots and the
// DLC catalog (which degrades to the open sections when the password is
// missing or refused).
func branchesForRequest(cm *steamcm.Session, kv *steam.KV, appID uint32, token uint64, req request) ([]branchInfo, error) {
	branches, err := parseBranches(kv)
	if err != nil {
		return nil, fmt.Errorf("app %d: %v", appID, err)
	}
	if name, pw := privateBranchRequest(req); name != "" && pw != "" {
		// An open branch resolves from plain PICS; only a hidden or
		// locked one needs its private-beta section.
		if listed := findBranch(branches, name); listed == nil || listed.PwdRequired {
			pbi, err := privateBranchInfo(cm, kv, appID, token, name, pw)
			if err != nil {
				return nil, err
			}
			if listed == nil {
				branches = append(branches, *pbi)
			}
		}
	} else if t := req.Target; t != nil && t.Build != "" && t.Channel == "" {
		// A build with no channel names no branch: resolve the stored
		// branches PICS hides so branchForBuild sees them, and merge the
		// private gids for listed locked ones. Only branches without a
		// password resolve from plain PICS. A refused password only fails
		// the install when no branch holds the build; otherwise the wrong
		// branch is not this one.
		var firstErr error
		for _, name := range sortedKeys(req.BranchPasswords) {
			pw := req.BranchPasswords[name]
			if pw == "" {
				continue
			}
			listed := findBranch(branches, name)
			if listed != nil && !listed.PwdRequired {
				continue
			}
			pbi, err := privateBranchInfo(cm, kv, appID, token, name, pw)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if listed == nil {
				branches = append(branches, *pbi)
			}
		}
		if branchForBuild(branches, t.Build) == nil && firstErr != nil {
			return nil, firstErr
		}
	}
	return branches, nil
}

// privateBranchRequest names the explicitly requested branch and its
// password, if any: the plain branch or the target's channel, mirroring
// resolveTarget's password lookup. Empty unless both are set.
func privateBranchRequest(req request) (string, string) {
	branch := req.Branch
	if t := req.Target; t != nil && t.Channel != "" {
		branch = t.Channel
	}
	if branch == "" || branch == "public" {
		return "", ""
	}
	pw := req.BranchPassword
	if pw == "" {
		pw = req.BranchPasswords[branch]
	}
	if pw == "" {
		return "", ""
	}
	return branch, pw
}

// privateBranchInfo resolves a password branch hidden from PICS through its
// private-beta section (live shape, proven on real Steam for Valheim's
// public-test and No Man's Sky's experimental): the section arrives wrapped
// in a privatedepots node carrying per-depot manifests plus the branch
// metadata. It merges the gids into kv's manifests, so depot selection
// works off the one app-info read, and returns the branch for the target.
// A wrong password, a key for some other branch, or a missing section all
// refuse distinctly.
func privateBranchInfo(cm *steamcm.Session, kv *steam.KV, appID uint32, token uint64, branch, password string) (*branchInfo, error) {
	keys, err := cm.CheckBetaPassword(appID, password, 0)
	if err != nil {
		if refused(err) {
			return nil, wrongPasswordError{Branch: branch, Err: err}
		}
		return nil, err
	}
	key, ok := keys[branch]
	if !ok || len(key) == 0 {
		return nil, wrongPasswordError{Branch: branch, Err: fmt.Errorf("Steam opened another branch")}
	}
	section, err := cm.PrivateBeta(appID, token, branch, key, 0)
	if err != nil {
		if refused(err) {
			return nil, fmt.Errorf("Steam refused the %s section for app %d: %w", branch, appID, err)
		}
		return nil, err
	}
	if wrapped := section.Get("privatedepots"); wrapped != nil {
		section = wrapped
	}
	bi := &branchInfo{Name: branch, PwdRequired: true, Manifests: map[uint32]uint64{}}
	if meta := section.Get("branches", branch); meta != nil {
		bi.BuildID = meta.String("buildid")
		bi.Description = meta.String("description")
		if ts := meta.String("timeupdated"); ts != "" {
			if unix, err := strconv.ParseInt(ts, 10, 64); err == nil {
				bi.TimeUpdated = time.Unix(unix, 0).UTC().Format("2006-01-02")
			}
		}
	}
	depots := kv.Get("depots")
	if depots == nil {
		return nil, fmt.Errorf("app %d: product info has no depots section", appID)
	}
	for id, d := range section.Children {
		var depID uint32
		fmt.Sscanf(id, "%d", &depID)
		if depID == 0 {
			continue
		}
		var gid uint64
		fmt.Sscanf(d.String("manifests", branch, "gid"), "%d", &gid)
		if gid == 0 {
			continue
		}
		bi.Manifests[depID] = gid
		if entry := depots.Get(id); entry != nil {
			manifests := entry.Get("manifests")
			if manifests == nil {
				manifests = &steam.KV{Children: map[string]*steam.KV{}}
				entry.Children["manifests"] = manifests
			}
			manifests.Children[branch] = &steam.KV{Children: map[string]*steam.KV{"gid": {Value: fmt.Sprint(gid)}}}
		}
	}
	if len(bi.Manifests) == 0 {
		return nil, fmt.Errorf("Steam has no %s manifests for app %d", branch, appID)
	}
	return bi, nil
}

// versionResult adds what the plugin records for the install ledger to an
// install/update result: the branch, the build id, the app's launch entries
// and the manifest gid per depot.
func versionResult(rt resolvedTarget, depots []fetchedDepot, res map[string]any) map[string]any {
	manifests := map[uint32]uint64{}
	for _, d := range depots {
		manifests[d.ref.DepotID] = d.ref.GID
	}
	depotDLC := map[uint32]uint32{}
	for _, d := range depots {
		if d.ref.DLCAppID != 0 {
			depotDLC[d.ref.DepotID] = d.ref.DLCAppID
		}
	}
	build := rt.build
	if build == "" && rt.branch != "" && len(manifests) > 0 {
		// A private section without branch metadata names no build:
		// pin the manifest set so the install still records its
		// channel and a later plain update stays on it.
		build = manualBuildID(manifests)
	}
	res["branch"] = rt.branch
	res["build"] = build
	res["version_name"] = rt.versionName
	res["manifests"] = manifests
	res["depot_dlc"] = depotDLC
	res["launch"] = rt.launch
	return res
}

// runVersions answers the plugin's versions list: PICS branches with their
// per-depot manifests, and the app's launch entries from the same read.
// Unknown apps and CM failures are errors; an empty branch list would install
// the wrong build, so it errors too.
func runVersions(ctx context.Context, req request) error {
	if req.AppID == 0 {
		return fmt.Errorf("app_id is missing")
	}
	cm, err := dialCM(ctx, req.RefreshToken)
	if err != nil {
		return err
	}
	defer cm.Close()
	toks, err := cm.PICSAccessTokens([]uint32{req.AppID}, nil, 0)
	if err != nil {
		return callErr("product info tokens", err)
	}
	kv, _, err := cm.ProductInfo(req.AppID, toks[req.AppID], 0)
	if err != nil {
		return notFoundOr("product info", req.AppID, err)
	}
	branches, err := parseBranches(kv)
	if err != nil {
		return fmt.Errorf("app %d: %v", req.AppID, err)
	}
	// A stored password may open branches PICS hides: resolve each one
	// through its private section so the list shows it unlocked. A
	// refused password is reported by name so the plugin drops it; a
	// transport failure keeps the branch listed as unlocked with no
	// build id, and the install names any other failure.
	var refused []string
	for _, name := range sortedKeys(req.BranchPasswords) {
		if pw := req.BranchPasswords[name]; pw != "" && findBranch(branches, name) == nil {
			bi, err := privateBranchInfo(cm, kv, req.AppID, toks[req.AppID], name, pw)
			if err == nil {
				branches = append(branches, *bi)
				continue
			}
			var wpe wrongPasswordError
			if errors.As(err, &wpe) {
				refused = append(refused, name)
				continue
			}
			branches = append(branches, branchInfo{Name: name, PwdRequired: true, Manifests: map[uint32]uint64{}})
		}
	}
	emit(map[string]any{"type": "result", "branches": branches, "refused": refused, "launch": launchEntries(kv)})
	return nil
}

// runUnlock checks one branch password. A wrong password is
// {"unlocked": false}, not an error: only transport failures error.
func runUnlock(ctx context.Context, req request) error {
	if req.AppID == 0 {
		return fmt.Errorf("app_id is missing")
	}
	if req.Branch == "" {
		return fmt.Errorf("branch is missing")
	}
	if req.BranchPassword == "" {
		return fmt.Errorf("password is missing")
	}
	cm, err := dialCM(ctx, req.RefreshToken)
	if err != nil {
		return err
	}
	defer cm.Close()
	toks, err := cm.PICSAccessTokens([]uint32{req.AppID}, nil, 0)
	if err != nil {
		return callErr("product info tokens", err)
	}
	kv, _, err := cm.ProductInfo(req.AppID, toks[req.AppID], 0)
	if err != nil {
		return notFoundOr("product info", req.AppID, err)
	}
	branches, err := parseBranches(kv)
	if err != nil {
		return fmt.Errorf("app %d: %v", req.AppID, err)
	}
	// A password branch is normally hidden from PICS entirely (live
	// shape): only a listed passwordless branch refuses the password
	// here. Anything else is decided by what the password opens below.
	if bi := findBranch(branches, req.Branch); bi != nil && !bi.PwdRequired {
		return fmt.Errorf("the %s branch has no password", bi.Name)
	}
	keys, err := cm.CheckBetaPassword(req.AppID, req.BranchPassword, 0)
	if err != nil {
		if refused(err) {
			emit(map[string]any{"type": "result", "unlocked": false})
			return nil
		}
		return err
	}
	// Call success alone is not an unlock: the response lists the
	// branches the password opened. Anything else is a wrong password
	// or an unknown branch name.
	if _, ok := keys[req.Branch]; ok {
		emit(map[string]any{"type": "result", "unlocked": true})
		return nil
	}
	return fmt.Errorf("wrong password or unknown branch name %q for app %d", req.Branch, req.AppID)
}
