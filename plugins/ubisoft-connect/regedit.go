package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The stage-1 per-exe Wine settings (docs/research/ubisoft-light-client.md
// §5) live in the prefix's user.reg. Platypus's core has no registry step
// (no runner action, setup spec or winetricks verb writes a key), and this
// plugin never starts Wine itself, so it edits user.reg directly: only
// while no wineserver runs for the prefix (a running one would write its
// own copy over the edit), with a strict parser that refuses anything it
// doesn't recognise, a backup next to the file and an atomic rename.

// regHeader is the first line of every registry file Wine writes.
const regHeader = "WINE REGISTRY Version 2"

// regFile is a parsed Wine registry file: the lines before the first key,
// then one block per key. Lines keep their original bytes, so an unchanged
// file writes back byte for byte.
type regFile struct {
	preamble []string
	keys     []*regKey
	// final says the text ended with a newline.
	final bool
}

// regKey is one `[name] stamp` block: its unescaped name, its raw lines (the
// key line first) and where its values sit among them.
type regKey struct {
	name   string
	lines  []string
	values []regValue
}

// regValue is one value of a key: its unescaped name ("" for @) and the
// span of its lines (a hex value continues over several).
type regValue struct {
	name       string
	start, end int // lines[start:end]
}

var errRegFormat = errors.New("not a Wine registry file this plugin understands")

func regError(line int, why string) error {
	return fmt.Errorf("%w (line %d: %s)", errRegFormat, line, why)
}

// parseReg parses a Wine registry file strictly: the version-2 header,
// comments (;), options (#), key lines ([name] stamp), values ("name"= or
// @= followed by a string, str(n):, hex:, hex(n): or dword: value) and
// hex continuations. Anything else is refused, never guessed at.
func parseReg(text string) (*regFile, error) {
	if strings.ContainsRune(text, '\r') || strings.ContainsRune(text, 0) {
		return nil, regError(0, "carriage return or NUL")
	}
	f := &regFile{final: strings.HasSuffix(text, "\n")}
	body := strings.TrimSuffix(text, "\n")
	lines := strings.Split(body, "\n")
	if len(lines) == 0 || lines[0] != regHeader {
		return nil, regError(1, "missing the version-2 header")
	}
	var cur *regKey
	continued := false
	for i, line := range lines {
		n := i + 1
		if i == 0 {
			f.preamble = append(f.preamble, line)
			continue
		}
		if continued {
			// A hex value goes on: hex bytes, commas, a final backslash.
			continued = strings.HasSuffix(line, `\`)
			if !hexContinuation(strings.TrimSuffix(line, `\`)) {
				return nil, regError(n, "bad hex continuation")
			}
			cur.lines = append(cur.lines, line)
			cur.values[len(cur.values)-1].end = len(cur.lines)
			continue
		}
		trimmed := strings.TrimLeft(line, " \t")
		switch {
		case trimmed == "" || trimmed[0] == ';' || trimmed[0] == '#':
			if cur == nil {
				f.preamble = append(f.preamble, line)
			} else {
				cur.lines = append(cur.lines, line)
			}
		case trimmed[0] == '[':
			name, err := parseKeyLine(trimmed)
			if err != nil {
				return nil, regError(n, err.Error())
			}
			cur = &regKey{name: name, lines: []string{line}}
			f.keys = append(f.keys, cur)
		case trimmed[0] == '"' || trimmed[0] == '@':
			if cur == nil {
				return nil, regError(n, "value outside a key")
			}
			name, more, err := parseValueLine(trimmed)
			if err != nil {
				return nil, regError(n, err.Error())
			}
			cur.lines = append(cur.lines, line)
			cur.values = append(cur.values, regValue{name: name, start: len(cur.lines) - 1, end: len(cur.lines)})
			continued = more
		default:
			return nil, regError(n, "unrecognised line")
		}
	}
	if continued {
		return nil, regError(len(lines), "hex value cut off")
	}
	return f, nil
}

// String writes the file back.
func (f *regFile) String() string {
	var b strings.Builder
	all := append([]string{}, f.preamble...)
	for _, k := range f.keys {
		all = append(all, k.lines...)
	}
	b.WriteString(strings.Join(all, "\n"))
	if f.final {
		b.WriteByte('\n')
	}
	return b.String()
}

// parseKeyLine reads `[escaped name]` with an optional ` <decimal stamp>`.
func parseKeyLine(line string) (string, error) {
	name, rest, err := regUnescape(line[1:], ']')
	if err != nil {
		return "", err
	}
	rest = strings.TrimRight(rest, " \t")
	if rest != "" {
		stamp := strings.TrimLeft(rest, " \t")
		if stamp == rest || strings.Trim(stamp, "0123456789") != "" {
			return "", errors.New("bad key stamp")
		}
	}
	if name == "" {
		return "", errors.New("empty key name")
	}
	return name, nil
}

// parseValueLine reads a value line's name and checks its data; more says
// a hex value continues on the next line.
func parseValueLine(line string) (name string, more bool, err error) {
	rest := ""
	if line[0] == '@' {
		rest = line[1:]
	} else {
		if name, rest, err = regUnescape(line[1:], '"'); err != nil {
			return "", false, err
		}
	}
	rest = strings.TrimLeft(rest, " \t")
	if !strings.HasPrefix(rest, "=") {
		return "", false, errors.New("value without =")
	}
	data := strings.TrimLeft(rest[1:], " \t")
	switch {
	case strings.HasPrefix(data, `"`):
		return name, false, quotedData(data[1:])
	case strings.HasPrefix(data, "str("):
		kind, after, ok := strings.Cut(data[4:], `):"`)
		if !ok || !isDecimal(kind) {
			return "", false, errors.New("bad str() value")
		}
		return name, false, quotedData(after)
	case strings.HasPrefix(data, "dword:"):
		hex := strings.TrimRight(data[6:], " \t")
		if len(hex) != 8 || !isHex(hex) {
			return "", false, errors.New("bad dword value")
		}
		return name, false, nil
	case strings.HasPrefix(data, "hex:") || strings.HasPrefix(data, "hex("):
		bytes := ""
		if strings.HasPrefix(data, "hex:") {
			bytes = data[4:]
		} else {
			kind, after, ok := strings.Cut(data[4:], "):")
			if !ok || !isHex(kind) {
				return "", false, errors.New("bad hex() value")
			}
			bytes = after
		}
		more = strings.HasSuffix(bytes, `\`)
		if !hexContinuation(strings.TrimSuffix(bytes, `\`)) {
			return "", false, errors.New("bad hex value")
		}
		return name, more, nil
	}
	return "", false, errors.New("unknown value type")
}

// quotedData checks the rest of a quoted string: escapes, then the closing
// quote and nothing else.
func quotedData(text string) error {
	_, rest, err := regUnescape(text, '"')
	if err != nil {
		return err
	}
	if strings.TrimRight(rest, " \t") != "" {
		return errors.New("text after a string value")
	}
	return nil
}

// hexContinuation checks comma-separated hex bytes (spaces allowed, a
// trailing comma before a continuation included).
func hexContinuation(text string) bool {
	for _, part := range strings.Split(strings.TrimSpace(text), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if len(part) > 2 || !isHex(part) {
			return false
		}
	}
	return true
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

func isDecimal(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }

// regUnescape reads an escaped Wine string up to the unescaped end
// character and returns it with the text after the end. Escapes follow
// Wine's parser: \a \b \e \f \n \r \t \v, \xHHHH (up to four hex digits),
// \NNN octal (up to three), any other character as itself.
func regUnescape(text string, end byte) (string, string, error) {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == end {
			return b.String(), text[i+1:], nil
		}
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(text) {
			return "", "", errors.New("dangling escape")
		}
		switch e := text[i]; e {
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 'e':
			b.WriteByte(0x1b)
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'v':
			b.WriteByte('\v')
		case 'x':
			j := i + 1
			for j < len(text) && j < i+5 && isHex(text[j:j+1]) {
				j++
			}
			if j == i+1 {
				return "", "", errors.New("bad \\x escape")
			}
			v, _ := strconv.ParseUint(text[i+1:j], 16, 32)
			b.WriteRune(rune(v))
			i = j - 1
		default:
			if e >= '0' && e <= '7' {
				j := i
				for j < len(text) && j < i+3 && text[j] >= '0' && text[j] <= '7' {
					j++
				}
				v, _ := strconv.ParseUint(text[i:j], 8, 32)
				b.WriteRune(rune(v))
				i = j - 1
			} else {
				b.WriteByte(e)
			}
		}
	}
	return "", "", fmt.Errorf("missing closing %q", end)
}

// regEscape escapes a name or string for a .reg file: backslash and quote,
// controls and anything outside printable ASCII as \xHHHH.
func regEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\' || r == '"':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r > 0x7e:
			fmt.Fprintf(&b, `\x%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// regSetting is one string value to hold under a key (relative to HKCU).
type regSetting struct {
	key, name, value string
}

// set makes the key hold name = value (a REG_SZ), adding the key or the
// value as needed. It reports whether anything changed.
func (f *regFile) set(s regSetting, now time.Time) bool {
	line := `"` + regEscape(s.name) + `"="` + regEscape(s.value) + `"`
	var k *regKey
	for _, cand := range f.keys {
		if strings.EqualFold(cand.name, s.key) {
			k = cand
			break
		}
	}
	if k == nil {
		// Wine writes a blank line before each key; the stamp is Unix
		// seconds and #time a FILETIME (100 ns since 1601), as it does.
		filetime := uint64(now.UnixNano()/100) + 116444736000000000
		if n := len(f.keys); n > 0 {
			f.keys[n-1].lines = append(f.keys[n-1].lines, "")
		} else {
			f.preamble = append(f.preamble, "")
		}
		f.keys = append(f.keys, &regKey{
			name:   s.key,
			lines:  []string{"[" + regEscape(s.key) + "] " + strconv.FormatInt(now.Unix(), 10), fmt.Sprintf("#time=%x", filetime), line},
			values: []regValue{{name: s.name, start: 2, end: 3}},
		})
		f.final = true
		return true
	}
	for i, v := range k.values {
		if !strings.EqualFold(v.name, s.name) {
			continue
		}
		// The value keeps the spelling of its name in the file.
		line = `"` + regEscape(v.name) + `"="` + regEscape(s.value) + `"`
		if v.name == "" {
			line = `@="` + regEscape(s.value) + `"`
		}
		if v.end-v.start == 1 && k.lines[v.start] == line {
			return false
		}
		k.replace(i, line)
		return true
	}
	// A new value goes after the key's last non-blank line.
	at := len(k.lines)
	for at > 1 && strings.TrimSpace(k.lines[at-1]) == "" {
		at--
	}
	k.lines = append(k.lines[:at], append([]string{line}, k.lines[at:]...)...)
	for i := range k.values {
		if k.values[i].start >= at {
			k.values[i].start++
			k.values[i].end++
		}
	}
	k.values = append(k.values, regValue{name: s.name, start: at, end: at + 1})
	return true
}

// regName names one value under a key (relative to HKCU).
type regName struct {
	key, name string
}

// unset drops a value from its key, when it is there. It reports whether
// anything changed.
func (f *regFile) unset(n regName) bool {
	for _, k := range f.keys {
		if !strings.EqualFold(k.name, n.key) {
			continue
		}
		for i, v := range k.values {
			if !strings.EqualFold(v.name, n.name) {
				continue
			}
			k.lines = append(k.lines[:v.start], k.lines[v.end:]...)
			k.values = append(k.values[:i], k.values[i+1:]...)
			for j := range k.values {
				if k.values[j].start > v.start {
					k.values[j].start -= v.end - v.start
					k.values[j].end -= v.end - v.start
				}
			}
			return true
		}
	}
	return false
}

// replace swaps value i's lines for one line.
func (k *regKey) replace(i int, line string) {
	v := k.values[i]
	removed := v.end - v.start - 1
	k.lines = append(k.lines[:v.start], append([]string{line}, k.lines[v.end:]...)...)
	k.values[i].end = v.start + 1
	for j := range k.values {
		if j != i && k.values[j].start > v.start {
			k.values[j].start -= removed
			k.values[j].end -= removed
		}
	}
}

// get is the raw value line of name under key, or "" (tests and checks).
func (f *regFile) get(key, name string) string {
	for _, k := range f.keys {
		if !strings.EqualFold(k.name, key) {
			continue
		}
		for _, v := range k.values {
			if strings.EqualFold(v.name, name) {
				return strings.Join(k.lines[v.start:v.end], "\n")
			}
		}
	}
	return ""
}

// regMu is held over each edit of user.reg, its wineserver check included:
// requests run side by side, and one must not write back what it read before
// another's edit.
var regMu sync.Mutex

var errWineserver = errors.New("a wineserver runs for the prefix")

// applyRegSettings makes user.reg hold every setting, and none of the values
// to drop. It refuses while a wineserver runs for the prefix, writes nothing
// when the file is already right, and otherwise replaces the file atomically.
// The file as it was before the first edit stays as user.reg.platypus-bak, for
// the user: nothing restores it. It reports whether the file changed.
func applyRegSettings(winePrefix string, settings []regSetting, drop ...regName) (bool, error) {
	regMu.Lock()
	defer regMu.Unlock()
	if running, err := wineserverRunning(winePrefix); err != nil || running {
		if err == nil {
			err = errWineserver
		}
		return false, err
	}
	path := pyJoin(winePrefix, "user.reg")
	fi, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	f, err := parseReg(string(data))
	if err != nil {
		return false, err
	}
	now := time.Now()
	changed := false
	for _, s := range settings {
		if f.set(s, now) {
			changed = true
		}
	}
	for _, n := range drop {
		if f.unset(n) {
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	out := f.String()
	if _, err := parseReg(out); err != nil {
		return false, fmt.Errorf("the edited registry doesn't parse back: %w", err)
	}
	if _, err := os.Lstat(path + ".platypus-bak"); errors.Is(err, os.ErrNotExist) {
		if err := writeAtomic(path+".platypus-bak", data, fi.Mode().Perm()); err != nil {
			return false, err
		}
	}
	if err := writeAtomic(path, []byte(out), fi.Mode().Perm()); err != nil {
		return false, err
	}
	return true, nil
}

// writeAtomic writes data to a temp file next to path, syncs it and renames
// it over path.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(pyDir(path), pyBase(path)+".platypus-tmp.*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		os.Remove(name)
	}
	return err
}

// pyDir is the path's folder ("." when it has none).
func pyDir(path string) string {
	i := strings.LastIndex(path, "/")
	switch {
	case i < 0:
		return "."
	case i == 0:
		return "/"
	}
	return path[:i]
}
