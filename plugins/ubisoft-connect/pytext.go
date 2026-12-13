package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The reader keeps the string semantics of the plugin's first (Python)
// version, so the same caches answer the same library: whitespace is
// Unicode whitespace, lines split on every Unicode line boundary, paths join
// without cleaning, and titles sort case-folded.

// isPySpace is Python's str.isspace for one rune: Unicode whitespace plus the
// ASCII information separators U+001C..U+001F.
func isPySpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func pyStrip(s string) string  { return strings.TrimFunc(s, isPySpace) }
func pyLStrip(s string) string { return strings.TrimLeftFunc(s, isPySpace) }
func pyRStrip(s string) string { return strings.TrimRightFunc(s, isPySpace) }

// splitLines is Python's str.splitlines(): \n, \r, \r\n, \v, \f, \x1c,
// \x1d, \x1e, \x85, U+2028 and U+2029 end a line; no trailing empty line.
func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			lines = append(lines, s[start:i])
			i += size
			start = i
			continue
		case '\r':
			lines = append(lines, s[start:i])
			i += size
			if i < len(s) && s[i] == '\n' {
				i++
			}
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// decodeUTF8 is bytes.decode("utf-8", "replace"): each invalid byte becomes
// U+FFFD.
func decodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		sb.WriteRune(r)
		b = b[size:]
	}
	return sb.String()
}

// pyJoin is os.path.join on POSIX: no cleaning, an absolute part restarts
// the path.
func pyJoin(base string, parts ...string) string {
	path := base
	for _, part := range parts {
		switch {
		case strings.HasPrefix(part, "/"):
			path = part
		case path == "" || strings.HasSuffix(path, "/"):
			path += part
		default:
			path += "/" + part
		}
	}
	return path
}

// pyBase is os.path.basename on POSIX: everything after the last slash
// ("" for a trailing slash).
func pyBase(path string) string {
	return path[strings.LastIndex(path, "/")+1:]
}

// caseFold approximates str.casefold(): lower case plus the full folds a
// game title can plausibly carry (ß and ẞ to ss, final sigma, long s).
func caseFold(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch r {
		case 'ß', 'ẞ':
			sb.WriteString("ss")
		case 'ς':
			sb.WriteRune('σ')
		case 'ſ':
			sb.WriteRune('s')
		default:
			sb.WriteRune(unicode.ToLower(r))
		}
	}
	return sb.String()
}
