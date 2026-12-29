package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The client's on-disk library state in the prefix (issue #192, written
// clean-room from docs/research/ubisoft-library-format.md): the product
// catalogue `AppData/Local/Ubisoft Game Launcher/cache/configuration/configurations`,
// the account's `cache/ownership/<userId>`, and the install records in
// Wine's `system.reg`
// (`HKLM\Software\Wow6432Node\Ubisoft\Launcher\Installs\<id>\InstallDir`,
// plus the unredirected key). All of it is read-only. Owned, launchable games
// are listed; DLC/add-ons and other stores' copies are filtered out;
// installed ones carry the registry path. When the caches are missing,
// encrypted (the 2026 `.vdat` container) or unreadable, the plugin answers
// one clear status instead of a per-call error.

const (
	maxCacheBytes   = 32 << 20 // a real configurations file is a few MB
	maxRegBytes     = 32 << 20 // system.reg is ~1 MB in a normal prefix
	maxCacheRecords = 50000
)

// layouts are the Wine and Proton prefix layouts, probed in this order.
var layouts = []string{"drive_c", "pfx/drive_c"}

var installsRE = regexp.MustCompile(`(?i)^software\\(wow6432node\\)?ubisoft\\launcher\\installs\\([0-9]+)$`)

var (
	cacheMu sync.Mutex
	// warnedVdat: the .vdat detail is logged once per process, not per
	// library.list call.
	warnedVdat bool
	// Stat-keyed parse caches: the library (a few MB of protobuf/YAML) and
	// the install registry (read by the 2 s clientStatus polls and the job
	// watch).
	libraryCache  = map[string]libraryEntry{}
	installsCache = map[string]installsEntry{}
)

type libraryEntry struct {
	stamp string
	lib   library
}

type installsEntry struct {
	stamp    string
	installs map[string]string
}

// drives are the Wine and Proton drive layouts under the prefix, in probe
// order.
func drives(prefix string) []string {
	out := make([]string, len(layouts))
	for i, lay := range layouts {
		out[i] = pyJoin(prefix, lay)
	}
	return out
}

func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// listDir is the folder's entry names, sorted; none when it can't be read.
func listDir(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

// existingDrive is the first drive layout that exists, else the Wine one.
func existingDrive(prefix string) string {
	for _, d := range drives(prefix) {
		if isDir(d) {
			return d
		}
	}
	return pyJoin(prefix, layouts[0])
}

// The client's caches are protobuf containers of bounded varint/
// length-delimited fields (docs/research/ubisoft-library-format.md §§2-3).
// The walker below refuses truncated or oversized input instead of reading
// past it, and every caller turns a refusal into the one "unreadable" state.

var errMalformed = errors.New("malformed cache")

// pbVarint is one base-128 varint at i and the index after it. A varint
// longer than ten bytes, or past 64 bits, is malformed.
func pbVarint(buf []byte, i int) (uint64, int, error) {
	var value uint64
	for shift := uint(0); ; shift += 7 {
		if i >= len(buf) || shift > 63 {
			return 0, i, errMalformed
		}
		b := buf[i]
		i++
		if shift == 63 && b&0x7f > 1 {
			return 0, i, errMalformed
		}
		value |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return value, i, nil
		}
	}
}

// pbField is one protobuf field: a varint (isInt, val) or length-delimited
// bytes (data).
type pbField struct {
	num   uint64
	isInt bool
	val   uint64
	data  []byte
}

// pbWalk calls fn for each varint and length-delimited field in buf, in
// order, until fn returns false. Fixed-width fields are skipped: the
// client's caches use no packed fixed-width fields. A truncated or malformed
// field met before fn stops is an error.
func pbWalk(buf []byte, fn func(pbField) bool) error {
	i := 0
	for i < len(buf) {
		key, next, err := pbVarint(buf, i)
		if err != nil {
			return err
		}
		i = next
		num, wire := key>>3, key&7
		if num == 0 {
			return errMalformed
		}
		switch wire {
		case 0:
			value, next, err := pbVarint(buf, i)
			if err != nil {
				return err
			}
			i = next
			if !fn(pbField{num: num, isInt: true, val: value}) {
				return nil
			}
		case 2:
			size, next, err := pbVarint(buf, i)
			if err != nil {
				return err
			}
			i = next
			if size > uint64(len(buf)-i) {
				return errMalformed
			}
			data := buf[i : i+int(size)]
			i += int(size)
			if !fn(pbField{num: num, data: data}) {
				return nil
			}
		case 1:
			if len(buf)-i < 8 {
				return errMalformed
			}
			i += 8
		case 5:
			if len(buf)-i < 4 {
				return errMalformed
			}
			i += 4
		default:
			return errMalformed
		}
	}
	return nil
}

// product is one catalogue record: the product id and its YAML config.
type product struct {
	id   uint64
	yaml string
}

// parseConfigurations is the records of a `configurations` payload.
// ConfigurationCache's repeated field 1 holds one Configuration per product:
// field 1 product id, field 2 uplay id, field 3 the YAML blob.
func parseConfigurations(data []byte) ([]product, error) {
	var out []product
	var inner error
	err := pbWalk(data, func(f pbField) bool {
		if f.num != 1 || f.isInt {
			return true
		}
		var id uint64
		text := ""
		inner = pbWalk(f.data, func(s pbField) bool {
			if s.num == 1 && s.isInt {
				id = s.val
			} else if s.num == 3 && !s.isInt {
				text = decodeUTF8(s.data)
			}
			return true
		})
		if inner != nil {
			return false
		}
		if id != 0 && text != "" {
			out = append(out, product{id, text})
			if len(out) >= maxCacheRecords {
				return false
			}
		}
		return true
	})
	if err == nil {
		err = inner
	}
	return out, err
}

// packedIDs adds the non-zero varints of a packed uint32 list to owned.
func packedIDs(buf []byte, owned map[uint64]bool) error {
	for i := 0; i < len(buf); {
		id, next, err := pbVarint(buf, i)
		if err != nil {
			return err
		}
		i = next
		if id != 0 {
			owned[id] = true
		}
	}
	return nil
}

// parseOwnership is the product ids an `ownership/<userId>` payload says the
// account owns. OwnershipCache: field 1 is one OwnedGame per product (product
// id in field 1), field 2 the same set as plain/packed uint32 ids. Field 3
// (visible or installable) is a superset that includes add-ons, so it is not
// read on its own.
func parseOwnership(data []byte) (map[uint64]bool, error) {
	owned := map[uint64]bool{}
	var inner error
	err := pbWalk(data, func(f pbField) bool {
		switch {
		case f.num == 1 && !f.isInt:
			if pbWalk(f.data, func(s pbField) bool {
				if s.num == 1 && s.isInt && s.val != 0 {
					owned[s.val] = true
				}
				return true
			}) == nil {
				return true
			}
			// Not an OwnedGame list: read it as packed ids.
			inner = packedIDs(f.data, owned)
		case f.num == 2 && f.isInt && f.val != 0:
			owned[f.val] = true
		case f.num == 2 && !f.isInt:
			inner = packedIDs(f.data, owned)
		}
		return inner == nil
	})
	if err == nil {
		err = inner
	}
	return owned, err
}

func yamlValue(text string) string {
	text = pyStrip(text)
	if len(text) >= 2 && text[0] == text[len(text)-1] && (text[0] == '"' || text[0] == '\'') {
		return text[1 : len(text)-1]
	}
	if cut := strings.Index(text, " #"); cut >= 0 {
		text = pyRStrip(text[:cut])
	}
	return text
}

// hints is what the library needs from one product's YAML config.
type hints struct {
	title      string
	ulc        bool
	thirdParty bool
	exe        string
	exes       []string // the first executables list, by position ("" for one with no path)
}

// configHints reads one product's YAML config. A deliberately small key
// scanner, not a YAML parser: it follows the `root:` block by indentation
// and reads only the keys the library needs
// (docs/research/ubisoft-library-format.md §2). exe is the basename of the
// first `start_game` executable, exes those of its whole first list (the
// offline one repeats it). -1 is an unset indent.
func configHints(text string) hints {
	var h hints
	identifier := ""
	inRoot := false
	childIndent, installerIndent, startIndent, execIndent := -1, -1, -1, -1
	itemIndent, lists := -1, 0
	for _, raw := range splitLines(text) {
		line := strings.TrimRight(raw, "\r")
		stripped := pyStrip(line)
		if stripped == "" || strings.HasPrefix(stripped, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent == 0 {
			inRoot = stripped == "root:"
			childIndent, installerIndent, startIndent, execIndent = -1, -1, -1, -1
			continue
		}
		if !inRoot {
			continue
		}
		if childIndent < 0 && !strings.HasPrefix(stripped, "-") {
			childIndent = indent
		}
		key, rest, _ := strings.Cut(stripped, ":")
		key = pyStrip(key)
		value := pyStrip(rest)
		if installerIndent >= 0 {
			if indent <= installerIndent {
				installerIndent = -1
			} else if key == "game_identifier" && identifier == "" {
				identifier = yamlValue(value)
			}
		}
		if startIndent >= 0 {
			switch {
			case indent <= startIndent:
				startIndent, execIndent = -1, -1
			case key == "executables":
				execIndent, itemIndent = indent, -1
				lists++
			case execIndent >= 0:
				// The list items sit either below the key or at its own
				// indent ("executables:" then "- path:"); the first
				// relative path in the block is the game executable (an
				// updater entry may follow it).
				if indent <= execIndent && !strings.HasPrefix(stripped, "- ") {
					execIndent = -1
					break
				}
				if lists == 1 && strings.HasPrefix(stripped, "- ") && (itemIndent < 0 || indent == itemIndent) {
					itemIndent = indent
					h.exes = append(h.exes, "")
				}
				if key != "relative" {
					break
				}
				exe := pyBase(strings.ReplaceAll(yamlValue(value), `\`, "/"))
				if h.exe == "" {
					h.exe = exe
				}
				if n := len(h.exes); lists == 1 && n > 0 && h.exes[n-1] == "" {
					h.exes[n-1] = exe
				}
			}
		}
		if indent != childIndent || strings.HasPrefix(stripped, "-") {
			continue
		}
		startIndent, execIndent = -1, -1
		switch key {
		case "name":
			h.title = yamlValue(value)
		case "is_ulc":
			switch strings.ToLower(yamlValue(value)) {
			case "yes", "true", "on", "y", "1":
				h.ulc = true
			default:
				h.ulc = false
			}
		case "third_party_platform":
			h.thirdParty = true
		case "installer":
			installerIndent = indent
		case "start_game":
			startIndent = indent
		}
	}
	if h.title == "" {
		h.title = identifier
	}
	return h
}

// regQuoted is one .reg quoted string at the start of text (\\, \", \n, \r
// and \t unescaped) and the text after its closing quote.
func regQuoted(text string) (string, string, bool) {
	if !strings.HasPrefix(text, `"`) {
		return "", text, false
	}
	var sb strings.Builder
	for i := 1; i < len(text); {
		c := text[i]
		if c == '\\' && i+1 < len(text) {
			switch next := text[i+1]; next {
			case 'n':
				sb.WriteByte('\n')
			case 'r':
				sb.WriteByte('\r')
			case 't':
				sb.WriteByte('\t')
			default:
				sb.WriteByte(next)
			}
			i += 2
			continue
		}
		if c == '"' {
			return sb.String(), text[i+1:], true
		}
		sb.WriteByte(c)
		i++
	}
	return "", text, false
}

// parseInstalls is product id -> Windows install dir from a Wine
// `system.reg`. Only the client's own install keys count:
// HKLM\Software[\Wow6432Node]\Ubisoft\Launcher\Installs\<id>. Keys and
// strings are escaped like any .reg text (\\ and \"); the first view listed
// wins.
func parseInstalls(text string) map[string]string {
	out := map[string]string{}
	current, inKey := "", false
	for _, raw := range splitLines(text) {
		line := pyStrip(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			end := strings.Index(line, "]")
			inKey = false
			if end > 0 {
				key := strings.ReplaceAll(line[1:end], `\\`, `\`)
				if m := installsRE.FindStringSubmatch(key); m != nil {
					current, inKey = m[2], true
				}
			}
			continue
		}
		if !inKey || !strings.HasPrefix(line, `"`) {
			continue
		}
		name, rest, ok := regQuoted(line)
		if !ok {
			continue
		}
		rest = pyLStrip(rest)
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		value, _, ok := regQuoted(pyLStrip(rest[1:]))
		if name == "InstallDir" && ok && value != "" {
			if _, seen := out[current]; !seen {
				out[current] = value
			}
		}
	}
	return out
}

// installs is the client's install registry in this prefix (stat-cached).
func installs(prefix string) map[string]string {
	path := pyJoin(prefix, "system.reg")
	fi, err := os.Stat(path)
	if err != nil {
		return map[string]string{}
	}
	stamp := fmt.Sprintf("%d\x00%d", fi.ModTime().UnixNano(), fi.Size())
	cacheMu.Lock()
	hit, ok := installsCache[prefix]
	cacheMu.Unlock()
	if ok && hit.stamp == stamp {
		return hit.installs
	}
	f, err := os.Open(path)
	if err != nil {
		return map[string]string{}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxRegBytes))
	f.Close()
	if err != nil {
		return map[string]string{}
	}
	parsed := parseInstalls(decodeUTF8(data))
	cacheMu.Lock()
	installsCache[prefix] = installsEntry{stamp, parsed}
	cacheMu.Unlock()
	return parsed
}

// installDir is the Windows install dir the client recorded for app, or "".
func installDir(prefix, app string) string {
	return installs(prefix)[app]
}

// windowsPath is the Linux path of a registry Windows path, or "" if
// unmappable (no drive, a ".." part, or an unmapped drive letter).
func windowsPath(prefix, winpath string) string {
	text := strings.ReplaceAll(winpath, "/", `\`)
	drive, rest, ok := strings.Cut(text, ":")
	if !ok || len([]rune(drive)) != 1 {
		return ""
	}
	var parts []string
	for _, part := range strings.Split(rest, `\`) {
		switch part {
		case "":
		case "..":
			return ""
		case ".":
		default:
			parts = append(parts, part)
		}
	}
	var base string
	if strings.ToUpper(drive) == "C" {
		base = existingDrive(prefix)
	} else {
		// Wine drive letters are the prefix's own dosdevices mappings (Z:
		// is / by default), so the result is a host path outside the
		// prefix: that is where the client really installed the game.
		link, err := filepath.Abs(pyJoin(prefix, "dosdevices", strings.ToLower(drive)+":"))
		if err != nil {
			return ""
		}
		if base, err = filepath.EvalSymlinks(link); err != nil || !isDir(base) {
			return ""
		}
	}
	return pyJoin(base, parts...)
}

// launcherRoots are the `Ubisoft Game Launcher` folders a prefix may hold,
// users first.
func launcherRoots(prefix string) []string {
	var roots []string
	for _, drive := range drives(prefix) {
		users := pyJoin(drive, "users")
		for _, name := range listDir(users) {
			roots = append(roots, pyJoin(users, name, "AppData", "Local", "Ubisoft Game Launcher"))
		}
		roots = append(roots, pyJoin(drive, "Program Files (x86)", "Ubisoft", "Ubisoft Game Launcher"))
	}
	return roots
}

// cacheSet is the cache files of one launcher root; empty when absent.
type cacheSet struct {
	root, config, vdat string
	own, ownVdat       []string
}

func cacheFiles(root string) cacheSet {
	configDir := pyJoin(root, "cache", "configuration")
	set := cacheSet{root: root}
	if p := pyJoin(configDir, "configurations"); isFile(p) {
		set.config = p
	}
	if p := pyJoin(configDir, "configurations.vdat"); isFile(p) {
		set.vdat = p
	}
	ownDir := pyJoin(root, "cache", "ownership")
	for _, name := range listDir(ownDir) {
		path := pyJoin(ownDir, name)
		if !isFile(path) {
			continue
		}
		if strings.HasSuffix(name, ".vdat") {
			set.ownVdat = append(set.ownVdat, path)
		} else {
			set.own = append(set.own, path)
		}
	}
	return set
}

// cacheState is the cache files of the first launcher root that has a
// catalogue.
func cacheState(prefix string) cacheSet {
	for _, root := range launcherRoots(prefix) {
		if set := cacheFiles(root); set.config != "" || set.vdat != "" {
			return set
		}
	}
	return cacheSet{}
}

// cacheStamp is the identity of the cache files now: it changes when the
// client rewrites them, which is what the install watch and the parse cache
// key on.
func cacheStamp(prefix string) string {
	set := cacheState(prefix)
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s\x00%s\x00%s", set.root, set.config, set.vdat)
	paths := append([]string{set.config, set.vdat}, set.own...)
	for _, path := range append(paths, set.ownVdat...) {
		if path == "" {
			continue
		}
		if fi, err := os.Stat(path); err == nil {
			fmt.Fprintf(&sb, "\x00%s\x00%d\x00%d", path, fi.Size(), fi.ModTime().UnixNano())
		} else {
			fmt.Fprintf(&sb, "\x00%s\x00-\x00-", path)
		}
	}
	return sb.String()
}

// readCache is the file's bytes, refusing a file over the cap.
func readCache(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxCacheBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCacheBytes {
		return nil, errors.New("cache file too large")
	}
	return data, nil
}

// vdatInfo is the (version, scheme) of an encrypted `versioned_storage`
// envelope. Detection only, never decryption: the 2026 client wraps the
// cache in this container and keeps the AES-256-GCM key DPAPI-protected
// outside the prefix (docs/research/ubisoft-library-format.md §5).
func vdatInfo(data []byte) (version, scheme string, ok bool) {
	failed := false
	err := pbWalk(data, func(f pbField) bool {
		if f.num != 1 || f.isInt {
			return true
		}
		err := pbWalk(f.data, func(s pbField) bool {
			if s.num != 1 || s.isInt {
				return true
			}
			version, scheme = "0", "-1"
			err := pbWalk(s.data, func(h pbField) bool {
				if h.num == 1 && h.isInt {
					version = strconv.FormatUint(h.val, 10)
				} else if h.num == 2 && !h.isInt {
					if pbWalk(h.data, func(c pbField) bool {
						if c.num == 1 && c.isInt {
							scheme = strconv.FormatUint(c.val, 10)
						}
						return true
					}) != nil {
						failed = true
						return false
					}
				}
				return true
			})
			if err != nil {
				failed = true
			}
			ok = !failed
			return false
		})
		if err != nil {
			failed = true
		}
		return !failed && !ok
	})
	if err != nil || failed {
		return "", "", false
	}
	return version, scheme, ok
}

// warnVdat logs the .vdat detail once (the user-facing state is the same
// hint).
func warnVdat(path string) {
	cacheMu.Lock()
	if warnedVdat {
		cacheMu.Unlock()
		return
	}
	warnedVdat = true
	cacheMu.Unlock()
	detail := ""
	if data, err := readCache(path); err == nil {
		if version, scheme, ok := vdatInfo(data); ok {
			detail = " (envelope version " + version + ", encryption scheme " + scheme + ")"
		}
	}
	logf("warning", "the Ubisoft Connect cache is encrypted (.vdat)"+detail+
		": Platypus can't read the library from it")
}

// game is one library.list entry.
type game struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Installed   bool   `json:"installed"`
	Installable bool   `json:"installable"`
	// ClientLaunch is always true: the client runs its games in its own prefix.
	ClientLaunch bool   `json:"clientLaunch"`
	InstallPath  string `json:"installPath,omitempty"`
	// UpdateAvailable comes from the client backend's library alone.
	UpdateAvailable bool `json:"updateAvailable,omitempty"`
}

// library is what the client's caches say: the owned launchable games, or
// unreadable, and each game's exe names (the launch find).
type library struct {
	games      []game
	unreadable bool
	exes       map[string]gameExes
	// refreshedAt is when a client run read a kept library (Unix seconds);
	// nil for the caches, which the client itself keeps current.
	refreshedAt *int64
}

// gameExes are the exe names of a game in the client's product catalogue:
// the first one, and all of them by their position in its list.
type gameExes struct {
	first string
	list  []string
}

var unreadable = library{games: []game{}, unreadable: true, exes: map[string]gameExes{}}

// readLibrary reads the client's caches (stat-cached). Missing, encrypted or
// garbage caches all answer unreadable; a cache that parses with nothing
// owned answers no games: the account simply has none.
func readLibrary(prefix string) library {
	stamp := cacheStamp(prefix)
	cacheMu.Lock()
	hit, ok := libraryCache[prefix]
	cacheMu.Unlock()
	if ok && hit.stamp == stamp {
		return hit.lib
	}
	lib := parseLibrary(prefix)
	cacheMu.Lock()
	libraryCache[prefix] = libraryEntry{stamp, lib}
	cacheMu.Unlock()
	return lib
}

func parseLibrary(prefix string) library {
	set := cacheState(prefix)
	if set.config == "" {
		if set.vdat != "" {
			warnVdat(set.vdat)
		} else if len(set.ownVdat) > 0 {
			warnVdat(set.ownVdat[0])
		}
		return unreadable
	}
	if len(set.own) == 0 {
		return unreadable
	}
	data, err := readCache(set.config)
	if err != nil {
		return unreadable
	}
	configs, err := parseConfigurations(data)
	if err != nil || len(configs) == 0 {
		return unreadable
	}
	owned := map[uint64]bool{}
	parsed := false
	for _, path := range set.own {
		data, err := readCache(path)
		if err != nil {
			continue
		}
		ids, err := parseOwnership(data)
		if err != nil {
			continue // a stale/garbage sidecar must not hide the others
		}
		for id := range ids {
			owned[id] = true
		}
		parsed = true
	}
	if !parsed {
		return unreadable
	}
	installed := installs(prefix)
	lib := library{games: []game{}, exes: map[string]gameExes{}}
	seen := map[uint64]bool{}
	for _, p := range configs {
		if !owned[p.id] || seen[p.id] {
			continue
		}
		seen[p.id] = true
		h := configHints(p.yaml)
		if h.ulc || h.thirdParty || h.exe == "" {
			continue
		}
		id := strconv.FormatUint(p.id, 10)
		g := game{ID: id, Title: h.title, Installable: true, ClientLaunch: true}
		if g.Title == "" {
			g.Title = "Ubisoft " + id
		}
		if win := installed[id]; win != "" {
			g.Installed = true
			g.InstallPath = windowsPath(prefix, win)
		}
		lib.exes[id] = gameExes{h.exe, h.exes}
		lib.games = append(lib.games, g)
	}
	sort.SliceStable(lib.games, func(i, j int) bool {
		return caseFold(lib.games[i].Title) < caseFold(lib.games[j].Title)
	})
	return lib
}

// The client backend's library (protocol 1.26, #217). The client encrypts
// its caches since October 2026 (.vdat), but its backend answers
// QueryGetConnectGameStateInfo after each stage-1 sign-in with every owned
// PC game (docs/research/ubisoft-light-client.md, "Library enumeration").
// The plugin keeps that answer in PLATYPUS_PLUGIN_DATA, with the install
// state the client's MessageGameStateUpdated pushes report: public
// catalogue data and install state only, no user or profile id.

const stateInstalled = 3 // myState: 1 not installed, 3 installed

// keptGame is one game of the client backend's library.
type keptGame struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	State      int    `json:"state"`
	InstallDir string `json:"installDir,omitempty"` // the client's Windows path
	Update     bool   `json:"update,omitempty"`     // it is installed and has an update to do
	// UpdatedAt is when an update of it finished (Unix seconds), while the
	// client still says that one is pending (updateSettled).
	UpdatedAt int64 `json:"updatedAt,omitempty"`
	// Exes are the client's launch entries, in its order (myExecutableList).
	Exes []keptExe `json:"exes,omitempty"`
	// ExeIndexes is what a file from before 0.7.0 has instead: the indexes
	// alone. readKept turns them into Exes.
	ExeIndexes []int `json:"exeIndexes,omitempty"`
}

// keptExe is one launch entry: the index MessagePlayGame takes and the
// client's own name for it ("Multiplayer"), "" when it isn't known.
type keptExe struct {
	Index int    `json:"index"`
	Name  string `json:"name,omitempty"`
}

// keptLibrary is the kept library of one prefix.
type keptLibrary struct {
	Prefix string `json:"prefix"`
	// RefreshedAt is when the client answered it, in Unix seconds; 0 in a
	// file from before 0.6.0, which reads as old.
	RefreshedAt int64      `json:"refreshedAt"`
	Games       []keptGame `json:"games"`
}

var keptMu sync.Mutex

func keptFile() string { return pyJoin(dataDir(), "library.json") }

// readKept is the library kept for prefix, if any.
func readKept(prefix string) (keptLibrary, bool) {
	var kept keptLibrary
	data, err := os.ReadFile(keptFile())
	if err != nil || json.Unmarshal(data, &kept) != nil || prefix == "" || kept.Prefix != prefix {
		return keptLibrary{}, false
	}
	for i := range kept.Games {
		g := &kept.Games[i]
		for _, index := range g.ExeIndexes {
			g.Exes = append(g.Exes, keptExe{Index: index})
		}
		g.ExeIndexes = nil
	}
	return kept, true
}

func writeKept(kept keptLibrary) error {
	data, err := json.MarshalIndent(kept, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(keptFile(), append(data, '\n'), 0o644)
}

// keepGameStates keeps the client's answer to QueryGetConnectGameStateInfo
// (its myGamesMap, keyed by game id) as prefix's library. An empty map
// keeps the library as it was: the client answers {} until it signed in. A
// game that was installed and needs a download stays so while it is still on
// disk (stillThere): it reads as downloadable while it is repaired, or once
// damage was found and left. The
// client says "pending patch" of games that aren't installed too; those have
// no update here. autoPatch lists the installed games it updates by itself.
func keepGameStates(prefix string, raw json.RawMessage) (n int, autoPatch []string, err error) {
	var games map[string]struct {
		Name   string `json:"myName"`
		State  int    `json:"myState"`
		Folder string `json:"myInstallationFolder"`
		Patch  bool   `json:"myHasPendingPatch"`
		Needed bool   `json:"myIsDownloadNeeded"`
		Auto   bool   `json:"myIsAutoPatchEnabled"`
		Exes   []struct {
			Index int    `json:"myIndex"`
			Name  string `json:"myDescription"`
		} `json:"myExecutableList"`
	}
	if err := json.Unmarshal(raw, &games); err != nil {
		return 0, nil, err
	}
	if prefix == "" {
		return 0, nil, errors.New("no client prefix")
	}
	keptMu.Lock()
	defer keptMu.Unlock()
	was := map[string]keptGame{}
	if before, ok := readKept(prefix); ok {
		for _, g := range before.Games {
			was[g.ID] = g
		}
	}
	kept := keptLibrary{Prefix: prefix, RefreshedAt: time.Now().Unix(), Games: []keptGame{}}
	for id, g := range games {
		if _, err := strconv.ParseUint(id, 10, 64); err != nil {
			continue
		}
		k := keptGame{ID: id, Title: pyStrip(g.Name), State: g.State}
		if k.Title == "" {
			k.Title = "Ubisoft " + id
		}
		if g.State == stateInstalled {
			k.InstallDir = g.Folder
		} else if g.Needed && stillThere(prefix, was[id]) {
			k.State, k.InstallDir = stateInstalled, was[id].InstallDir
		}
		if k.State == stateInstalled || installDir(prefix, id) != "" {
			k.Update = g.Patch
			if old := was[id]; g.Patch && !g.Needed && sameFolder(prefix, old.InstallDir, k.InstallDir) && old.updateSettled() {
				k.Update, k.UpdatedAt = false, old.UpdatedAt
			}
			if g.Auto {
				autoPatch = append(autoPatch, id)
			}
		}
		for _, e := range g.Exes {
			k.Exes = append(k.Exes, keptExe{e.Index, pyStrip(e.Name)})
		}
		kept.Games = append(kept.Games, k)
	}
	if len(kept.Games) == 0 {
		return 0, nil, nil
	}
	sort.SliceStable(kept.Games, func(i, j int) bool {
		if a, b := caseFold(kept.Games[i].Title), caseFold(kept.Games[j].Title); a != b {
			return a < b
		}
		return kept.Games[i].ID < kept.Games[j].ID
	})
	slices.Sort(autoPatch)
	return len(kept.Games), autoPatch, writeKept(kept)
}

// pending says whether the client calls an update of the game pending, done
// (updateSettled) or not.
func (g keptGame) pending() bool { return g.Update || g.UpdatedAt != 0 }

// sameFolder says whether two of the client's Windows paths name one folder:
// its messages don't all spell it alike. Paths the prefix doesn't map are
// compared as they are.
func sameFolder(prefix, a, b string) bool {
	x, y := windowsPath(prefix, a), windowsPath(prefix, b)
	if x == "" || y == "" {
		plain := func(p string) string { return strings.TrimRight(strings.ReplaceAll(p, "/", `\`), `\`) }
		x, y = plain(a), plain(b)
	}
	return strings.EqualFold(x, y)
}

// updateSettled says whether the client's "pending patch" of a game is the one
// that already ran: the flag stayed true after a finished update live, and the
// client gives no version to compare. That holds until the client says
// something else of the game (keepGameStates), or for a week.
func (g keptGame) updateSettled() bool {
	age := time.Since(time.Unix(g.UpdatedAt, 0))
	return g.UpdatedAt != 0 && age > -time.Hour && age < 7*24*time.Hour
}

// stillThere says whether a game kept as installed still is, as far as the
// disk tells: the client's registry has it, or its folder exists. One the user
// uninstalled outside Platypus has neither.
func stillThere(prefix string, g keptGame) bool {
	return g.State == stateInstalled && (installDir(prefix, g.ID) != "" ||
		g.InstallDir != "" && isDir(windowsPath(prefix, g.InstallDir)))
}

// keepUpdates sets which games of prefix's kept library have an update to do,
// for those named. A game that isn't installed has none. One whose update ran
// (false) while the client calls it pending is settled at that time
// (updateSettled), in Unix seconds, or just has none when that is 0.
func keepUpdates(prefix string, updates map[string]bool, at int64) error {
	keptMu.Lock()
	defer keptMu.Unlock()
	kept, ok := readKept(prefix)
	if !ok {
		return nil
	}
	changed := false
	for i, g := range kept.Games {
		due, known := updates[g.ID]
		due = due && keptInstallDir(prefix, g.ID, kept) != ""
		if !known || due && g.Update || !due && !g.pending() {
			continue
		}
		kept.Games[i].Update, kept.Games[i].UpdatedAt, changed = due, 0, true
		if !due {
			kept.Games[i].UpdatedAt = at
		}
	}
	if !changed {
		return nil
	}
	return writeKept(kept)
}

// keepGameState applies one MessageGameStateUpdated push (myState and, once
// installed, myInstallDir) to a game of prefix's kept library. needed is its
// myIsDownloadNeeded: an installed game that needs a download stays installed
// while it is on disk (see keepGameStates).
func keepGameState(prefix, app string, rawState, rawDir json.RawMessage, needed bool) error {
	var state int
	var dir string
	if json.Unmarshal(rawState, &state) != nil {
		return nil
	}
	_ = json.Unmarshal(rawDir, &dir)
	keptMu.Lock()
	defer keptMu.Unlock()
	kept, ok := readKept(prefix)
	if !ok {
		return nil
	}
	for i, g := range kept.Games {
		if g.ID != app {
			continue
		}
		update := g.Update
		if state != stateInstalled {
			if needed && stillThere(prefix, g) {
				return nil
			}
			dir, update, g.UpdatedAt = "", false, 0
		} else if dir == "" {
			dir = g.InstallDir
		}
		if g.State == state && g.InstallDir == dir && g.Update == update {
			return nil
		}
		g.State, g.InstallDir, g.Update = state, dir, update
		kept.Games[i] = g
		return writeKept(kept)
	}
	return nil
}

// keptInstallDir is the Windows install dir of app: the client's install
// registry, else the install the kept library reports.
func keptInstallDir(prefix, app string, kept keptLibrary) string {
	if dir := installDir(prefix, app); dir != "" {
		return dir
	}
	for _, g := range kept.Games {
		if g.ID == app && g.State == stateInstalled {
			return g.InstallDir
		}
	}
	return ""
}

// clientInstallDir is keptInstallDir with prefix's kept library.
func clientInstallDir(prefix, app string) string {
	kept, _ := readKept(prefix)
	return keptInstallDir(prefix, app, kept)
}

// keptGameOf is app in the library kept for prefix, empty when it has none.
func keptGameOf(prefix, app string) keptGame {
	kept, _ := readKept(prefix)
	for _, g := range kept.Games {
		if g.ID == app {
			return g
		}
	}
	return keptGame{}
}

// exeIndex is the index of the launch entry to start app with: the user's
// choice (a launch choice's id) while the client lists it, else def.
func exeIndex(g keptGame, choice string, def int) int {
	for _, e := range g.Exes {
		if strconv.Itoa(e.Index) == choice {
			return e.Index
		}
	}
	return def
}

// firstExe is the index of the first entry the client lists, which its own
// Play starts; 0 when the kept library has none.
func (g keptGame) firstExe() int {
	if len(g.Exes) == 0 {
		return 0
	}
	return g.Exes[0].Index
}

type launchChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type launchChoicesAnswer struct {
	Choices []launchChoice `json:"choices"`
	Default string         `json:"default,omitempty"`
}

// launchChoices lists the client's launch entries of a game (protocol 1.28)
// from the kept library, in its order; the default is the one a launch without
// a choice starts, in the client that launch would use. An entry with no name
// goes by the game's title; when none has one (a library kept before 0.7.0,
// until the client answers it again) there is nothing to tell them apart by,
// and none is listed.
func launchChoices(p params) (any, error) {
	if !negotiatedSince("1.28") {
		return nil, errorf(-32601, "method not found: game.launchChoices")
	}
	app, err := p.required("id")
	if err != nil {
		return nil, err
	}
	prefix := rememberedPrefix()
	g := keptGameOf(prefix, app)
	ans := launchChoicesAnswer{Choices: []launchChoice{}}
	if !slices.ContainsFunc(g.Exes, func(e keptExe) bool { return e.Name != "" }) {
		return ans, nil
	}
	// Without a choice the hidden client gets the first entry, the visible one
	// index 0, listed or not.
	def := 0
	if stage1Why(prefix) == "" {
		def = g.firstExe()
	}
	for _, e := range g.Exes {
		label := e.Name
		if label == "" {
			label = g.Title
		}
		id := strconv.Itoa(e.Index)
		ans.Choices = append(ans.Choices, launchChoice{id, label})
		if e.Index == def {
			ans.Default = id
		}
	}
	return ans, nil
}

// keptGames is the kept library as library.list games; unreadable when
// nothing is kept for prefix.
func keptGames(prefix string) library {
	kept, ok := readKept(prefix)
	if !ok {
		return unreadable
	}
	lib := library{games: []game{}, exes: map[string]gameExes{}, refreshedAt: &kept.RefreshedAt}
	for _, g := range kept.Games {
		e := game{ID: g.ID, Title: g.Title, Installable: true, ClientLaunch: true}
		if win := keptInstallDir(prefix, g.ID, kept); win != "" {
			e.Installed, e.UpdateAvailable = true, g.Update
			e.InstallPath = windowsPath(prefix, win)
		}
		lib.games = append(lib.games, e)
	}
	return lib
}

// knownLibrary is the client's caches, else the kept backend library when
// the caches can't be read (the encrypted .vdat). The caches don't tell which
// games have an update: the kept library does.
func knownLibrary(prefix string) library {
	if lib := readLibrary(prefix); !lib.unreadable {
		lib.games = slices.Clone(lib.games) // the cached one stays as read
		for i, g := range lib.games {
			lib.games[i].UpdateAvailable = g.Installed && keptGameOf(prefix, g.ID).Update
		}
		return lib
	}
	return keptGames(prefix)
}

// gameTitle is app's title in the library, the one library.list gives.
func gameTitle(prefix, app string) string {
	for _, g := range knownLibrary(prefix).games {
		if g.ID == app {
			return g.Title
		}
	}
	return "Ubisoft " + app
}

// libraryList answers the owned games from the client's caches (issue
// #192), else from the library the client's backend answered in the last
// stage-1 run, with when that was (protocol 1.27: the core has an old one
// refreshed, see refreshSpec). Neither answers the one localized status the
// library shows, not a per-call error; the core then has a refresh run too.
func libraryList(params) (any, error) {
	prefix := rememberedPrefix()
	if prefix == "" {
		return nil, needsClient()
	}
	lib := knownLibrary(prefix)
	if lib.unreadable {
		return nil, needsClient()
	}
	res := map[string]any{"games": lib.games}
	if lib.refreshedAt != nil && negotiatedSince("1.27") {
		res["refreshedAt"] = *lib.refreshedAt
	}
	return res, nil
}

// gameDetails has no metadata source: a known game answers {}, an unknown
// id errors.
func gameDetails(p params) (any, error) {
	app, err := p.required("id")
	if err != nil {
		return nil, err
	}
	prefix := rememberedPrefix()
	if prefix == "" {
		return nil, needsClient()
	}
	lib := knownLibrary(prefix)
	if lib.unreadable {
		return nil, needsClient()
	}
	for _, g := range lib.games {
		if g.ID == app {
			return struct{}{}, nil
		}
	}
	return nil, errorf(-32000, app+" is unknown to the Ubisoft library")
}
