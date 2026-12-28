// Shared CM + CDN flow for the subcommands: log on, pick depots from
// PICS, fetch manifests, and download with the multi-host scheduler.
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"platypus/internal/depot"
	"platypus/internal/steamcm"
)

type fetchedDepot struct {
	ref   DepotRef
	man   *depot.Manifest
	raw   []byte
	key   []byte
	code  uint64
	hosts []depot.Host
}

type session struct {
	cm      *steamcm.Session
	dataDir string
	req     request
	hosts   []depot.Host
	tokens  map[tokenKey]tokenVal
}

type tokenVal struct {
	token  string
	expiry time.Time
}

// tokenFresh reports whether a cached token is still usable: zero expiry
// (no TTL) stays cached, otherwise refresh 5m before expiry (STEAM-14).
func tokenFresh(expiry, now time.Time) bool {
	if expiry.IsZero() {
		return true
	}
	return now.Before(expiry.Add(-5 * time.Minute))
}

func dataDir() string {
	if d := os.Getenv("PLATYPUS_PLUGIN_DATA"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".platypus-steam-standalone")
}

// cellID mirrors the plugin's download region: PLATYPUS_STEAM_CELLID wins,
// else the Steam client's CellIDServerOverride, else 0 (CM decides).
func cellID() uint32 {
	if env := strings.TrimSpace(os.Getenv("PLATYPUS_STEAM_CELLID")); env != "" {
		if n, err := strconv.Atoi(env); err == nil && n > 0 {
			return uint32(n)
		}
	}
	re := regexp.MustCompile(`"CellIDServerOverride"\s+"(\d+)"`)
	for _, cfg := range steamClientConfigs() {
		raw, err := os.ReadFile(cfg)
		if err != nil {
			continue
		}
		if m := re.FindSubmatch(raw); m != nil {
			if n, err := strconv.Atoi(string(m[1])); err == nil && n > 0 {
				return uint32(n)
			}
		}
	}
	return 0
}

// steamClientConfigs lists the Steam client's config.vdf candidates: the
// explicit PLATYPUS_STEAM_ROOT first (issue #41: tests point it at a temp
// dir instead of setting HOME), then the home-relative ones.
func steamClientConfigs() []string {
	if root := os.Getenv("PLATYPUS_STEAM_ROOT"); root != "" && filepath.IsAbs(root) {
		return []string{filepath.Join(root, "config/config.vdf")}
	}
	home, _ := os.UserHomeDir()
	return []string{
		filepath.Join(home, ".local/share/Steam/config/config.vdf"),
		filepath.Join(home, ".steam/steam/config/config.vdf"),
	}
}

func dialCM(ctx context.Context, token string) (*steamcm.Session, error) {
	s, err := steamcm.Dial(ctx, token)
	if err != nil {
		if ce, ok := err.(*steamcm.CMError); ok {
			return nil, cmErr{msg: ce.Error(), auth: ce.Auth}
		}
		return nil, err
	}
	return s, nil
}

func callErrf(format string, depotID uint32, err error) error {
	return callErr(fmt.Sprintf(format, depotID), err)
}

func depErrf(depotID uint32, err error) error {
	return fmt.Errorf("depot %d: %w", depotID, err)
}

func callErr(op string, err error) error {
	if ce, ok := err.(*steamcm.CMError); ok {
		return cmErr{msg: fmt.Sprintf("%s: %s", op, ce.Error()), auth: ce.Auth}
	}
	return fmt.Errorf("%s: %w", op, err)
}

// fetchDepots resolves the app's depots for the install target and downloads
// every manifest: PICS tokens, product info (linux first, windows fallback),
// depot keys, server list, request codes and manifest bodies. The target
// (branch, build, typed manifests or install-history reference) resolves
// against the same PICS read, so one CM session covers listing and download.
func fetchDepots(ctx context.Context, s *session) ([]fetchedDepot, string, resolvedTarget, error) {
	appID := s.req.AppID
	toks, err := s.cm.PICSAccessTokens([]uint32{appID}, nil, 0)
	if err != nil {
		return nil, "", resolvedTarget{}, callErr("product info tokens", err)
	}
	kv, _, err := s.cm.ProductInfo(appID, toks[appID], 0)
	if err != nil {
		return nil, "", resolvedTarget{}, callErr("product info", err)
	}
	branches, err := branchesForRequest(s.cm, kv, appID, toks[appID], s.req)
	if err != nil {
		return nil, "", resolvedTarget{}, err
	}
	rt, err := resolveTarget(branches, s.req)
	if err != nil {
		return nil, "", resolvedTarget{}, err
	}
	rt.launch = launchEntries(kv)
	// Downstream (request codes, shared resolution) works off the request:
	// point it at the resolved branch and its password.
	s.req.Branch = rt.branch
	s.req.BranchPassword = rt.password
	// Linux depots first, Windows fallback — the platform used decides
	// `native`, like the old `-os linux` then `-os windows` runs.
	var refs []DepotRef
	var osUsed string
	for _, osname := range []string{"linux", "windows"} {
		if r, err := selectDepots(kv, appID, rt.branch, osname); err == nil {
			refs, osUsed = r, osname
			break
		}
	}
	if len(refs) == 0 {
		return nil, "", resolvedTarget{}, fmt.Errorf("no depots for this platform")
	}
	// DLC selection (protocol 1.5): depots of unselected add-ons leave
	// the set before anything is resolved or downloaded — the depot keys,
	// request codes and manifests below only cover kept depots. A nil
	// selection installs the old set (the legacy request shape). Pinned
	// manifests for dropped depots are forgotten, not errors: deselecting
	// an add-on shrinks the install history to the kept depots.
	keep, err := dlcKeepSet(s.req.DLC)
	if err != nil {
		return nil, "", resolvedTarget{}, err
	}
	if keep != nil {
		var dropped []DepotRef
		refs, dropped = filterDepotsByDLC(refs, keep)
		for _, r := range dropped {
			delete(rt.manifests, r.DepotID)
		}
		if len(refs) == 0 {
			return nil, "", resolvedTarget{}, fmt.Errorf("the dlc selection leaves no depots to download")
		}
	}
	// Resolve shared depots: the manifest gid comes straight from the
	// source app's entry (DepotDownloader recurses the same way), and
	// the depot key is keyed to the source app unless the game itself
	// is free to download.
	free := kv.Get("common") != nil && kv.Get("common").String("freetodownload") == "1"
	for i, r := range refs {
		if r.FromApp == 0 {
			refs[i].KeyAppID = appID
			continue
		}
		if free {
			refs[i].KeyAppID = appID
		} else {
			refs[i].KeyAppID = r.FromApp
		}
		// A pinned override names the manifest itself: no need to ask
		// the source app, which may not even carry this branch.
		if _, ok := rt.manifests[r.DepotID]; ok {
			continue
		}
		gid, err := sharedManifestGID(ctx, s, r.DepotID, r.FromApp, rt.branch, 0)
		if err != nil {
			return nil, "", resolvedTarget{}, err
		}
		refs[i].GID = gid
	}
	// Pinned manifests (typed or from the install history) win over the
	// branch's: an override naming a depot outside this branch errors
	// instead of installing the branch's gid there.
	seen := map[uint32]bool{}
	for i, r := range refs {
		seen[r.DepotID] = true
		if gid, ok := rt.manifests[r.DepotID]; ok {
			refs[i].GID = gid
		}
	}
	for depot := range rt.manifests {
		if !seen[depot] {
			return nil, "", resolvedTarget{}, fmt.Errorf("depot %d isn't downloadable from the %s branch", depot, rt.branch)
		}
	}
	// Adding DLC while pinned: an add-on in the selection without a pinned
	// manifest would mix the pinned build with the branch tip, so refuse
	// with a clear error instead. Unpin (a plain update) to fetch it.
	if len(rt.manifests) > 0 {
		var missing []uint32
		seenMissing := map[uint32]bool{}
		for _, r := range refs {
			if r.DLCAppID == 0 {
				continue
			}
			if _, ok := rt.manifests[r.DepotID]; !ok && !seenMissing[r.DLCAppID] {
				seenMissing[r.DLCAppID] = true
				missing = append(missing, r.DLCAppID)
			}
		}
		if len(missing) > 0 {
			return nil, "", resolvedTarget{}, fmt.Errorf("add-on %d has no pinned manifests for this version: update without a version pin to fetch it", missing[0])
		}
	}
	servers, err := s.cm.ServersForSteamPipe(cellID(), 32, 0)
	if err != nil {
		return nil, "", resolvedTarget{}, callErr("server list", err)
	}
	hosts := depotHosts(servers, appID)
	if len(hosts) == 0 {
		return nil, "", resolvedTarget{}, fmt.Errorf("Steam returned no download hosts for this app")
	}
	s.hosts = hosts
	// Branch passwords (STEAM-4): a locked branch was already checked by
	// the private-beta merge above; send SHA1(password) with every
	// request-code call.
	pwHash := branchPasswordHash(s.req)
	client := depot.NewClient()
	// STEAM-5: fetch depot keys/codes/manifests concurrently (bounded
	// pool) instead of serially; small depots were dominated by
	// O(depots) CM round trips before the first byte.
	out := make([]fetchedDepot, len(refs))
	type depRes struct {
		idx  int
		fd   fetchedDepot
		err  error
		skip error
	}
	jobs := make(chan int, len(refs))
	results := make(chan depRes, len(refs))
	workers := 4
	if workers > len(refs) {
		workers = len(refs)
	}
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				r := refs[i]
				keyApp := r.KeyAppID
				if keyApp == 0 {
					keyApp = appID
				}
				key, err := s.cm.DepotKey(r.DepotID, keyApp, 0)
				if err != nil {
					// A depot the account may not fetch (a refunded or
					// borrowed DLC whose licence is gone) is skipped
					// instead of failing the job; anything else fails.
					if accessDenied(err) {
						results <- depRes{idx: i, skip: callErrf("depot %d key", r.DepotID, err)}
						continue
					}
					results <- depRes{idx: i, err: callErrf("depot %d key", r.DepotID, err)}
					continue
				}
				code, err := s.cm.ManifestRequestCode(keyApp, r.DepotID, r.GID, r.Branch, pwHash, 30*time.Second)
				if err != nil {
					results <- depRes{idx: i, err: callErrf("depot %d request code", r.DepotID, err)}
					continue
				}
				raw, err := fetchManifest(ctx, client, hosts, r.DepotID, r.GID, code)
				if err != nil {
					results <- depRes{idx: i, err: err}
					continue
				}
				man, err := depot.ParseManifest(raw)
				if err != nil {
					results <- depRes{idx: i, err: depErrf(r.DepotID, err)}
					continue
				}
				if man.Meta.FilenamesEncrypted {
					if err := man.DecryptFilenames(key); err != nil {
						results <- depRes{idx: i, err: depErrf(r.DepotID, err)}
						continue
					}
				}
				results <- depRes{idx: i, fd: fetchedDepot{ref: r, man: man, raw: raw, key: key, code: code}}
			}
		}()
	}
	for i := range refs {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	close(results)
	var firstSkip error
	skipped := map[int]bool{}
	for res := range results {
		if res.err != nil {
			return nil, "", resolvedTarget{}, res.err
		}
		if res.skip != nil {
			if firstSkip == nil {
				firstSkip = res.skip
			}
			skipped[res.idx] = true
			continue
		}
		out[res.idx] = res.fd
	}
	final := make([]fetchedDepot, 0, len(refs))
	for i := range refs {
		if !skipped[i] {
			final = append(final, out[i])
		}
	}
	out = final
	if len(out) == 0 {
		// Every depot refused: report the first denial rather than an
		// empty download set.
		if firstSkip != nil {
			return nil, "", resolvedTarget{}, firstSkip
		}
		return nil, "", resolvedTarget{}, fmt.Errorf("the dlc selection leaves no depots to download")
	}
	// CDN tokens for hosts that need them (third-party CDNs); the fake
	// CDN ignores the query, real ones may require it.
	withTokens(ctx, s, out)
	return out, osUsed, rt, nil
}

// accessDenied reports whether err is a CM refusal for lack of permission
// (EResult AccessDenied, e.g. a refunded or unshared DLC depot key). Such
// depots are skipped instead of failing the job.
func accessDenied(err error) bool {
	var ce *steamcm.CMError
	return errors.As(err, &ce) && ce.EResult == 15
}

// depotHosts keeps SteamCache and CDN types, honours allowed_app_ids, and
// keeps Steam's order (penalty, then weighted load). The VHost carries the
// download hostname when present, else the host.
func depotHosts(servers []steamcm.Server, appID uint32) []depot.Host {
	var out []depot.Host
	for _, sv := range servers {
		if sv.Type != "SteamCache" && sv.Type != "CDN" {
			continue
		}
		if len(sv.AllowedAppIDs) > 0 {
			ok := false
			for _, a := range sv.AllowedAppIDs {
				if a == appID {
					ok = true
				}
			}
			if !ok {
				continue
			}
		}
		name := sv.Host
		if sv.VHost != "" {
			name = sv.VHost
		}
		scheme := "http"
		if sv.UseHTTPS {
			scheme = "https"
		}
		out = append(out, depot.Host{Name: name, BaseURL: scheme + "://" + name})
	}
	return out
}

func withTokens(ctx context.Context, s *session, depots []fetchedDepot) {
	for i := range depots {
		depots[i].hosts = s.hostsForDepot(ctx, depots[i].ref)
	}
}

// hostsForDepot copies the server list for one depot, attaching that
// depot's CDN auth tokens (tokens are per depot and host). Results are
// cached on the session with expiry and refreshed past the margin, so
// multi-hour jobs don't go stale (STEAM-14).
func (s *session) hostsForDepot(ctx context.Context, r DepotRef) []depot.Host {
	hosts := append([]depot.Host{}, s.hosts...)
	keyApp := r.KeyAppID
	if keyApp == 0 {
		keyApp = s.req.AppID
	}
	now := time.Now()
	if s.tokens == nil {
		s.tokens = map[tokenKey]tokenVal{}
	}
	// STEAM-5: fetch CDN tokens in parallel (bounded pool); CM calls stay
	// correct via Session.mu, CDN manifest fetches overlap after it.
	type tokRes struct {
		idx int
		tok string
		exp uint32
	}
	jobs := make(chan int, len(hosts))
	results := make(chan tokRes, len(hosts))
	workers := 8
	if workers > len(hosts) {
		workers = len(hosts)
	}
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				h := hosts[i]
				ck := tokenKey{host: h.Name, depot: r.DepotID}
				tok, exp, err := s.cm.CDNAuthToken(r.DepotID, h.Name, keyApp, 15*time.Second)
				if err != nil || tok == "" {
					continue
				}
				results <- tokRes{idx: i, tok: tok, exp: exp}
				_ = ck
			}
		}()
	}
	for i := range hosts {
		ck := tokenKey{host: hosts[i].Name, depot: r.DepotID}
		if tv, ok := s.tokens[ck]; ok && tokenFresh(tv.expiry, now) {
			hosts[i].Token = tv.token
			continue
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	close(results)
	for res := range results {
		var expiry time.Time
		if res.exp != 0 {
			expiry = time.Unix(int64(res.exp), 0)
		}
		ck := tokenKey{host: hosts[res.idx].Name, depot: r.DepotID}
		s.tokens[ck] = tokenVal{token: res.tok, expiry: expiry}
		hosts[res.idx].Token = res.tok
	}
	return hosts
}

type tokenKey struct {
	host  string
	depot uint32
}

// sharedManifestGID resolves a shared depot's manifest gid straight from
// the source app's entry, recursing like DepotDownloader when the source
// entry itself proxies elsewhere. When the source app has no gid for the
// branch, its public gid is used: shared depots rarely carry every beta.
// Depths stay tiny; self-references stop.
func sharedManifestGID(ctx context.Context, s *session, depotID, appID uint32, branch string, depth int) (uint64, error) {
	if depth > 3 {
		return 0, fmt.Errorf("shared depot %d resolution too deep", depotID)
	}
	toks, err := s.cm.PICSAccessTokens([]uint32{appID}, nil, 0)
	if err != nil {
		return 0, callErr("shared depot tokens", err)
	}
	kv, _, err := s.cm.ProductInfo(appID, toks[appID], 0)
	if err != nil {
		return 0, callErr("shared depot info", err)
	}
	entry := kv.Get("depots", fmt.Sprint(depotID))
	if entry == nil {
		return 0, fmt.Errorf("shared depot %d has no entry in app %d", depotID, appID)
	}
	try := []string{branch}
	if branch != "public" {
		try = append(try, "public")
	}
	for _, b := range try {
		if gidStr := entry.String("manifests", b, "gid"); gidStr != "" {
			var gid uint64
			if _, err := fmt.Sscanf(gidStr, "%d", &gid); err == nil && gid != 0 {
				return gid, nil
			}
		}
	}
	if from := entry.String("depotfromapp"); from != "" {
		var src uint32
		fmt.Sscanf(from, "%d", &src)
		if src != 0 && src != appID {
			return sharedManifestGID(ctx, s, depotID, src, branch, depth+1)
		}
	}
	return 0, fmt.Errorf("shared depot %d has no manifest", depotID)
}

func fetchManifest(ctx context.Context, client *depot.Client, hosts []depot.Host, depotID uint32, gid, code uint64) ([]byte, error) {
	var last error
	for _, h := range hosts {
		raw, err := client.DownloadManifest(ctx, h, depotID, gid, code)
		if err != nil {
			last = err
			continue
		}
		return raw, nil
	}
	if last == nil {
		last = fmt.Errorf("no hosts")
	}
	return nil, fmt.Errorf("manifest download failed: %w", last)
}

func progress(total uint64) (func(depot.Progress), *uint64, *uint64) {
	var done, peak uint64
	return func(p depot.Progress) {
		done = p.DoneBytes
		emit(map[string]any{"type": "progress", "bytes": p.DoneBytes, "total": total,
			"speed": p.BytesPerSec, "connections": p.Connections, "hosts": p.Hosts})
	}, &done, &peak
}

// withBase offsets one depot's zero-based progress by the bytes of prior
// depots, so multi-depot installs report monotonically non-decreasing
// bytes (STEAM-11).
func withBase(onProg func(depot.Progress), base uint64) func(depot.Progress) {
	return func(p depot.Progress) {
		p.DoneBytes += base
		onProg(p)
	}
}

// seededInitialConns starts small jobs wide (STEAM-5): min of the
// 32-conn ceiling, host slots and chunks, defaulting to 8 with no hosts.
func seededInitialConns(numHosts, maxPerHost, numChunks int) int {
	if numHosts <= 0 {
		if numChunks < 8 {
			return numChunks
		}
		return 8
	}
	want := numHosts * maxPerHost
	if want > 32 {
		want = 32
	}
	if numChunks < want {
		want = numChunks
	}
	if want < 1 {
		want = 1
	}
	return want
}

func hexChunk(id []byte) string { return hex.EncodeToString(id) }
