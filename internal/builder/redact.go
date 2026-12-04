package builder

import (
	"regexp"
	"slices"
	"strings"
)

// hidden replaces a value the build log must not show.
const hidden = "[hidden]" //nolint:gosec // G101: the placeholder that replaces a credential

// minSecretLen: shorter values (a port, a flag such as 1) stay readable; they carry no password.
const minSecretLen = 4

// secretName is a #define or -D name whose value is hidden: it contains PASS, PWD, KEY, SECRET or TOKEN in any
// letter case (STA_PASS1, MQTT_PASS, WEB_PASSWORD, USE_MQTT_AWS_IOT_KEY, ...).
const secretName = `[A-Za-z0-9_]*(?i:PASS|PWD|KEY|SECRET|TOKEN)[A-Za-z0-9_]*` //nolint:gosec // G101: a pattern of names, no credential

// valueToken is the value after the name: a quoted string (with escaped quotes as PlatformIO prints them, with
// double or single quotes) or a run of characters up to the next blank.
const valueToken = `(\\"(?:[^\\]|\\[^"])*\\"|"(?:[^"\\]|\\.)*"|'[^']*'|[^\s"']+)` //nolint:gosec // G101: a pattern of quoted values, no credential

// Blanks inside a match are spaces and tabs only: a name without a value at the end of one line must never
// take the start of the next line as its value.
var (
	defineRe = regexp.MustCompile(`(#[ \t]*define[ \t]+` + secretName + `[ \t]+)` + valueToken)
	flagRe   = regexp.MustCompile(`(-D[ \t]*` + secretName + `=)` + valueToken)
)

// unquote strips the quotes around a value, also nested ones such as '"x"' or \"x\".
func unquote(v string) string {
	for {
		switch {
		case len(v) >= 4 && strings.HasPrefix(v, `\"`) && strings.HasSuffix(v, `\"`):
			v = v[2 : len(v)-2]
		case len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\''):
			v = v[1 : len(v)-1]
		default:
			return v
		}
	}
}

// redactor hides the values of secret #define and -D names in build output, and every literal value such a name
// has in the profile's own files wherever it shows up (a script that echoes it, an error that quotes it). It is
// best effort: a value that is split, encoded or built at compile time passes (docs/security/firmware-builder.md).
type redactor struct {
	literals []string // longest first, so a value that contains another is hidden as a whole
}

func newRedactor(files map[string][]byte) *redactor {
	r := &redactor{}
	for _, content := range files {
		for _, re := range []*regexp.Regexp{defineRe, flagRe} {
			for _, m := range re.FindAllStringSubmatch(string(content), -1) {
				if v := unquote(m[2]); len(v) >= minSecretLen && !slices.Contains(r.literals, v) {
					r.literals = append(r.literals, v)
				}
			}
		}
	}
	slices.SortFunc(r.literals, func(a, b string) int { return len(b) - len(a) })
	return r
}

// redact hides the secret values in s.
func (r *redactor) redact(s string) string {
	hide := func(m string, re *regexp.Regexp) string {
		sub := re.FindStringSubmatch(m)
		if len(unquote(sub[2])) < minSecretLen {
			return m
		}
		return sub[1] + hidden
	}
	s = defineRe.ReplaceAllStringFunc(s, func(m string) string { return hide(m, defineRe) })
	s = flagRe.ReplaceAllStringFunc(s, func(m string) string { return hide(m, flagRe) })
	for _, v := range r.literals {
		s = strings.ReplaceAll(s, v, hidden)
	}
	return s
}

// maxPartialLine bounds how much of a line without its end the log keeps back; past it the part is redacted
// and passed on as it is.
const maxPartialLine = 64 << 10

// lineRedactor redacts the build log as it arrives in chunks (?from=N): only whole lines, because a chunk can end
// in the middle of '#define STA_PASS1 "...'. The rest waits for the next chunk or for flush.
type lineRedactor struct {
	r       *redactor
	partial string
}

// write takes the next chunk and returns the redacted whole lines in it.
func (l *lineRedactor) write(chunk []byte) string {
	s := l.partial + string(chunk)
	i := strings.LastIndexByte(s, '\n')
	if i < 0 && len(s) <= maxPartialLine {
		l.partial = s
		return ""
	}
	if i < 0 {
		i = len(s) - 1
	}
	l.partial = s[i+1:]
	return l.r.redact(s[:i+1])
}

// flush returns the redacted rest at the end of the build.
func (l *lineRedactor) flush() string {
	s := l.partial
	l.partial = ""
	return l.r.redact(s)
}

// logCap is the most of a build log TasmoFleet keeps: the end, where the compiler errors are.
const logCap = 256 << 10

// truncatedMark starts a log whose beginning was dropped.
const truncatedMark = "[earlier output dropped]\n"

// appendTail adds redacted text to the stored log and keeps its last logCap bytes, cut at a line start.
func appendTail(log, add string) string {
	s := log + add
	if len(s) <= logCap {
		return s
	}
	cut := len(s) - (logCap - len(truncatedMark))
	if i := strings.IndexByte(s[cut:], '\n'); i >= 0 {
		cut += i + 1
	}
	return truncatedMark + s[cut:]
}
