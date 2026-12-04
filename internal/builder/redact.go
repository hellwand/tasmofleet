package builder

import (
	"regexp"
	"slices"
	"strings"
)

// hidden replaces a value the build log must not show.
const hidden = "[hidden]" //nolint:gosec // G101: the placeholder that replaces a credential

// minSecretLen is the shortest profile value that is hidden wherever it appears in the log (a literal). A shorter
// one (a port, a flag such as 1, a three-letter password) is hidden only as the value of a secret name: hiding
// "1" or "on" everywhere would shred the log (#895).
const minSecretLen = 4

// secretName is a #define, -D, ini or env name whose value is hidden, whatever its length: it contains PASS, PWD,
// KEY, SECRET, TOKEN, PSK, AUTH or CRED in any letter case (STA_PASS1, MQTT_PASS, WEB_PASSWORD, WIFI_PSK,
// USE_MQTT_AWS_IOT_KEY, ...), or has PW as a whole part between underscores (MQTT_PW, not USE_PWM). The values of
// other names stay readable.
const secretName = `(?:[A-Za-z0-9_]*(?i:PASS|PWD|KEY|SECRET|TOKEN|PSK|AUTH|CRED)[A-Za-z0-9_]*|(?:[A-Za-z0-9_]*_)?(?i:PW)(?:_[A-Za-z0-9_]*)?)` //nolint:gosec // G101: a pattern of names, no credential

// valueToken is the value after the name: a quoted string (with escaped quotes as PlatformIO prints them, with
// double or single quotes), a quote left open up to the end of its line (a typo the compiler then prints), or a run
// of characters up to the next blank. A value never runs past its line end: it would take the next lines, and a
// later value with them, as its value (#895).
const valueToken = `(\\"(?:[^\\\n]|\\[^"\n])*\\"|"(?:[^"\\\n]|\\.)*"|'[^'\n]*'|(?:\\"|["'])[^\n]*|[^\s"']+)` //nolint:gosec // G101: a pattern of quoted values, no credential

// Blanks inside a match are spaces and tabs only: a name without a value at the end of one line must never
// take the start of the next line as its value. keyRe is NAME=value: a -D flag (-DSTA_PASS1=x, where the name
// starts at the D), an ini key (mqtt_password = x) or an env line (TOKEN=x). userinfoRe is the login in an address
// (scheme://user:password@host), up to the last @ before a blank or a slash, so a password with an @ is hidden whole.
var (
	defineRe   = regexp.MustCompile(`(#[ \t]*define[ \t]+` + secretName + `[ \t]+)` + valueToken)
	keyRe      = regexp.MustCompile(`(\b` + secretName + `[ \t]*=[ \t]*)` + valueToken)
	userinfoRe = regexp.MustCompile(`(\b[A-Za-z][A-Za-z0-9+.-]*://)[^\s/]*@`)
)

// unquote strips the quotes around a value, also nested ones such as '"x"' or \"x\", and a quote left open.
func unquote(v string) string {
	for {
		switch {
		case len(v) >= 4 && strings.HasPrefix(v, `\"`) && strings.HasSuffix(v, `\"`):
			v = v[2 : len(v)-2]
		case len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\''):
			v = v[1 : len(v)-1]
		case strings.HasPrefix(v, `\"`):
			v = strings.TrimRight(v[2:], " \t\r") // a quote left open: the value runs to the end of the line
		case len(v) >= 1 && (v[0] == '"' || v[0] == '\''):
			v = strings.TrimRight(v[1:], " \t\r")
		default:
			return v
		}
	}
}

// redactor hides the values of secret names (secretName) in build output, the login in an address, and every
// literal value such a name has in the profile's own files (and the extra literals, the builder token) wherever it
// shows up (a script that echoes it, an error that quotes it). It is best effort: a value that is split, encoded
// or built at compile time passes (docs/security/firmware-builder.md).
type redactor struct {
	literals []string // longest first, so a value that contains another is hidden as a whole
}

func newRedactor(files map[string][]byte, extra ...string) *redactor {
	r := &redactor{}
	add := func(v string) {
		if len(v) >= minSecretLen && !slices.Contains(r.literals, v) {
			r.literals = append(r.literals, v)
		}
	}
	for _, content := range files {
		for _, re := range []*regexp.Regexp{defineRe, keyRe} {
			for _, m := range re.FindAllStringSubmatch(string(content), -1) {
				add(unquote(m[2]))
			}
		}
		// The login of an address in the profile (OTA_URL "http://user:password@host/..."), so output that shows it
		// without its scheme in front hides it too: the whole login and its password part.
		for _, m := range userinfoRe.FindAllStringSubmatch(string(content), -1) {
			login := strings.TrimSuffix(strings.TrimPrefix(m[0], m[1]), "@")
			add(login)
			if _, pass, ok := strings.Cut(login, ":"); ok {
				add(pass)
			}
		}
	}
	for _, v := range extra {
		add(v)
	}
	slices.SortFunc(r.literals, func(a, b string) int { return len(b) - len(a) })
	return r
}

// redact hides the secret values in s.
func (r *redactor) redact(s string) string {
	hide := func(m string, re *regexp.Regexp) string {
		sub := re.FindStringSubmatch(m)
		if unquote(sub[2]) == "" {
			return m
		}
		return sub[1] + hidden
	}
	s = defineRe.ReplaceAllStringFunc(s, func(m string) string { return hide(m, defineRe) })
	s = onLinesWith(s, "=", func(ln string) string {
		return keyRe.ReplaceAllStringFunc(ln, func(m string) string { return hide(m, keyRe) })
	})
	s = onLinesWith(s, "://", func(ln string) string { return userinfoRe.ReplaceAllString(ln, "${1}"+hidden+"@") })
	for _, v := range r.literals {
		s = strings.ReplaceAll(s, v, hidden)
	}
	return s
}

// onLinesWith applies f only to the lines of s that contain marker. keyRe and userinfoRe start without a literal,
// so Go's regexp cannot skip ahead to a candidate and is slow over a whole log; most lines lack the marker.
func onLinesWith(s, marker string, f func(string) string) string {
	if !strings.Contains(s, marker) {
		return s
	}
	lines := strings.SplitAfter(s, "\n")
	for i, ln := range lines {
		if strings.Contains(ln, marker) {
			lines[i] = f(ln)
		}
	}
	return strings.Join(lines, "")
}

// errText is a text of the builder as the page or the log shows it: without control characters, redacted, and
// only then cut to maxErrText runes, so a value across the cut is hidden whole and leaves no half behind.
func (r *redactor) errText(s string) string {
	s = r.redact(cleanText(s))
	if rs := []rune(s); len(rs) > maxErrText {
		s = string(rs[:maxErrText]) + "..."
	}
	return s
}

// maxPartialLine is the longest line the log keeps, in bytes without its end. A longer one is replaced by
// lineTooLong as a whole: cut and redacted in parts, a value across the cut would match on neither side (#895).
const maxPartialLine = 64 << 10

// lineTooLong replaces a line longer than maxPartialLine.
const lineTooLong = "[line hidden: too long]\n"

// lineRedactor redacts the build log as it arrives in chunks (?from=N): only whole lines, because a chunk can end
// in the middle of '#define STA_PASS1 "...'. The rest waits for the next chunk or for flush. A line that grows past
// maxPartialLine before its end arrives is written as lineTooLong at once and its rest dropped up to its end
// (skip), so the log neither holds it back without bound nor stores a part of it.
type lineRedactor struct {
	r       *redactor
	partial string
	skip    bool // the current line went past maxPartialLine: drop up to its end; ends at the next '\n' or flush
}

// write takes the next chunk and returns the redacted whole lines in it. Runs of lines that fit are redacted in one
// call (a log has tens of thousands of short lines).
func (l *lineRedactor) write(chunk []byte) string {
	s := l.partial + string(chunk)
	l.partial = ""
	var out strings.Builder
	for {
		if l.skip {
			i := strings.IndexByte(s, '\n')
			if i < 0 {
				return out.String()
			}
			s, l.skip = s[i+1:], false
		}
		n := 0 // end of the run of whole lines that fit
		for {
			i := strings.IndexByte(s[n:], '\n')
			if i < 0 || i > maxPartialLine {
				break
			}
			n += i + 1
		}
		out.WriteString(l.r.redact(s[:n]))
		s = s[n:]
		if len(s) <= maxPartialLine && strings.IndexByte(s, '\n') < 0 {
			l.partial = s
			return out.String()
		}
		// s starts with a line longer than maxPartialLine, ended or not: hide it whole.
		out.WriteString(lineTooLong)
		l.skip = true
	}
}

// flush returns the redacted rest at the end of the build.
func (l *lineRedactor) flush() string {
	s := l.partial
	l.partial, l.skip = "", false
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
