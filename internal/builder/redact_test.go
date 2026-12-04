package builder

import (
	"strings"
	"testing"
)

const overrideH = `#undef STA_PASS1
#define STA_PASS1 "wifi-secret-1"
#define MQTT_PASS "mqtt pass 2"
#define USE_KEYBOARD
#define KEY_HOLD_TIME 40
#define MQTT_HOST "broker.lan"
`

const cenvIni = `[env:tasmota-own]
build_flags = ${env.build_flags} -DWEB_PASSWORD=\"web-secret-3\" -DTOKEN_X='"tok-secret-4"' -DUSE_SHORT=1
`

// tooLongMark replaces a line longer than maxPartialLine.
const tooLongMark = "[line hidden: too long]\n"

func testRedactor() *redactor {
	return newRedactor(map[string][]byte{"user_config_override.h": []byte(overrideH), "platformio_tasmota_cenv.ini": []byte(cenvIni)})
}

// Why (CLAUDE.md safety rule 4, #896): the build log reaches the browser. Compiler command lines echo every -D
// value and a failing header is printed with its #define lines, so the values of PASS, PWD, KEY, SECRET and TOKEN
// names must be hidden, short ones too (#895); other names and their values stay, they help to read the log.
func TestRedactHidesSecretDefinesAndFlags(t *testing.T) {
	r := testRedactor()
	in := `In file included from tasmota/my_user_config.h:12:
tasmota/user_config_override.h:2: #define STA_PASS1 "wifi-secret-1"
#define MQTT_PASS "mqtt pass 2"
#define mqtt_pwd othersecret5
xtensa-gcc -DSTA_PASS1=\"wifi-secret-1\" -DWEB_PASSWORD=\"web-secret-3\" -D API_SECRET=abcdef -DUSE_SHORT=1 -DMY_KEY=abc -o x.o
#define KEY_HOLD_TIME 40
#define USE_KEYBOARD
#define MQTT_HOST "broker.lan"
script: connecting with tok-secret-4 and mqtt pass 2
`
	out := r.redact(in)
	for _, secret := range []string{"wifi-secret-1", "web-secret-3", "abcdef", "othersecret5", "tok-secret-4", "mqtt pass 2"} {
		if strings.Contains(out, secret) {
			t.Errorf("%q is still in the log:\n%s", secret, out)
		}
	}
	for _, keep := range []string{"-DUSE_SHORT=1", "-DMY_KEY=[hidden]", "#define KEY_HOLD_TIME [hidden]", "#define USE_KEYBOARD\n#define MQTT_HOST", `"broker.lan"`, "#define STA_PASS1 [hidden]", "-D API_SECRET=[hidden]"} {
		if !strings.Contains(out, keep) {
			t.Errorf("%q is missing; other names stay readable:\n%s", keep, out)
		}
	}
}

// Why: the log arrives in chunks of whatever size the builder had written. A chunk that ends inside a
// '#define STA_PASS1 "...' line would leave half a password on each side, where neither half matches; only whole
// lines may be redacted, the rest waits for the next chunk or the end of the build.
func TestLineRedactorNeverRedactsHalfALine(t *testing.T) {
	r := newRedactor(nil)
	l := &lineRedactor{r: r}
	if out := l.write([]byte("#define STA_PA")); out != "" {
		t.Fatalf("a chunk without a line end was passed on: %q", out)
	}
	got := l.write([]byte("SS0 \"x\"\ncompiling\n"))
	got += l.write([]byte("#define STA_PASS1 \"split-sec"))
	got += l.write([]byte("ret-value\"\n#define WIFI_KEY trail"))
	if !strings.HasPrefix(got, "#define STA_PASS0 [hidden]\ncompiling\n") || strings.Contains(got, "split-sec") || strings.Contains(got, "ret-value") || !strings.Contains(got, "#define STA_PASS1 [hidden]\n") {
		t.Fatalf("a value split across two chunks leaked: %q", got)
	}
	if strings.Contains(got, "WIFI_KEY") {
		t.Fatalf("an unfinished line was passed on: %q", got)
	}
	if rest := l.flush(); rest != "#define WIFI_KEY [hidden]" {
		t.Fatalf("flush = %q, want the last line redacted", rest)
	}

	long := strings.Repeat("x", maxPartialLine+10)
	if out := l.write([]byte(long)); out != tooLongMark {
		t.Fatalf("a line longer than %d bytes without an end is held forever: %q passed", maxPartialLine, out[:min(40, len(out))])
	}
}

// Why (CLAUDE.md safety rule 4, #895): a password of one to three characters is still a password. As the value of
// a secret name (a #define, a -D flag, an ini or env key) it is hidden whatever its length; the same short text
// elsewhere in the log stays, because hiding "1" or "on" wherever it appears would shred the log.
func TestRedactHidesShortValuesOfSecretNames(t *testing.T) {
	r := newRedactor(map[string][]byte{"user_config_override.h": []byte("#define MQTT_PASS \"abc\"\n")})
	in := "#define MQTT_PASS \"abc\"\n" +
		"xtensa-gcc -DSTA_PASS1=\\\"q1\\\" -o x.o\n" +
		"mqtt_password = zz9\n" +
		"TOKEN=k\n" +
		"abc, q1 and zz9 in free text stay\n"
	want := "#define MQTT_PASS [hidden]\n" +
		"xtensa-gcc -DSTA_PASS1=[hidden] -o x.o\n" +
		"mqtt_password = [hidden]\n" +
		"TOKEN=[hidden]\n" +
		"abc, q1 and zz9 in free text stay\n"
	if out := r.redact(in); out != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
}

// Why (#895): Tasmota and its libraries also name secrets PW (MQTT_PW), PSK (WIFI_PSK), AUTH and CRED; their values
// in output that is not in the profile files (a library default, a generated header) must be hidden too. PW counts
// only as a whole part of the name, so PWM settings stay readable.
func TestRedactKnowsMoreSecretNames(t *testing.T) {
	in := "#define MQTT_PW pw-secret-1\n-DWIFI_PSK=psk-secret-2 -DOTA_AUTH=auth-secret-3 -DAWS_CRED=cred-secret-4 -DUSE_PWM=1 -DPWM_FREQ=977\n"
	out := newRedactor(nil).redact(in)
	for _, secret := range []string{"pw-secret-1", "psk-secret-2", "auth-secret-3", "cred-secret-4"} {
		if strings.Contains(out, secret) {
			t.Errorf("%q is still in the log:\n%s", secret, out)
		}
	}
	for _, keep := range []string{"-DUSE_PWM=1", "-DPWM_FREQ=977"} {
		if !strings.Contains(out, keep) {
			t.Errorf("%q is missing; PWM is not a password:\n%s", keep, out)
		}
	}
}

// Why (#895): a script or a library that prints a broker or a git address prints its login with it
// (mqtt://user:password@host). The login is hidden, also when the password holds an @; the host stays, it explains
// the error.
func TestRedactMasksTheLoginInAnAddress(t *testing.T) {
	in := "connect mqtt://fleet:p@ss-w0rd@broker.lan:1883/x failed; fetch https://user@git.lan/repo; see http://host.lan/a@b\n"
	want := "connect mqtt://[hidden]@broker.lan:1883/x failed; fetch https://[hidden]@git.lan/repo; see http://host.lan/a@b\n"
	if out := newRedactor(nil).redact(in); out != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
}

// Why (CLAUDE.md safety rule 4, #895): a line longer than the log holds back is never cut in two and redacted in
// halves: a profile literal across the cut would match on neither side and half of it would be stored. Such a line
// is hidden as a whole, whether it arrives in one chunk or in several, and the lines after it are kept.
func TestLineRedactorHidesAnOverlongLineWhole(t *testing.T) {
	r := newRedactor(map[string][]byte{"user_config_override.h": []byte(`#define STA_PASS1 "wifi-secret-1"` + "\n")})
	l := &lineRedactor{r: r}
	got := l.write([]byte(strings.Repeat("x", maxPartialLine-5) + "wifi-sec"))
	got += l.write([]byte("ret-1 more"))
	got += l.write([]byte(" and more\nnext line\n"))
	got += l.write([]byte(strings.Repeat("y", maxPartialLine+1) + "\nlast\n"))
	got += l.flush()
	if want := tooLongMark + "next line\n" + tooLongMark + "last\n"; got != want {
		t.Fatalf("got %q...%q (%d bytes), want %q", got[:min(40, len(got))], got[max(0, len(got)-60):], len(got), want)
	}
}

// Why (CLAUDE.md safety rule 4, #895): a quote left open in a profile file is a common typo, and the compiler then
// prints exactly that line ('missing terminating " character'), twice for its warning and its error. A value runs
// to the end of its line and no further: read across the line end, the file gives a junk literal instead of the
// password, and the printed line, which has no closing quote, matches nothing and shows the password in clear. The
// result must not depend on how the log arrives (one chunk or line by line).
func TestRedactHidesAValueWithAnUnclosedQuote(t *testing.T) {
	r := newRedactor(map[string][]byte{"user_config_override.h": []byte("#define MQTT_PASS \"abcdefgh\n#define STA_SSID1 \"MyNet\"\n")})
	log := "x.h:1:19: warning: missing terminating \" character\n    1 | #define MQTT_PASS \"abcdefgh\n      |   ^\n" +
		"x.h:1:19: error: missing terminating \" character\n    1 | #define MQTT_PASS \"abcdefgh\n      |   ^~~~\n*** [a.o] Error 1\n"
	outs := map[string]string{"redact": r.redact(log)}
	whole := &lineRedactor{r: r}
	outs["one chunk"] = whole.write([]byte(log)) + whole.flush()
	byLine := &lineRedactor{r: r}
	outs["line by line"] = ""
	for _, ln := range strings.SplitAfter(log, "\n") {
		outs["line by line"] += byLine.write([]byte(ln))
	}
	outs["line by line"] += byLine.flush()
	for name, out := range outs {
		if strings.Contains(out, "abcdefgh") || strings.Count(out, "\n") != strings.Count(log, "\n") {
			t.Errorf("%s: the password of an unclosed quote is in the log:\n%s", name, out)
		}
	}

	// The same typo in a build flag, with the escaped quote PlatformIO uses: the file and the command line it prints.
	ini := newRedactor(map[string][]byte{"platformio_tasmota_cenv.ini": []byte("build_flags = -DMQTT_PASS=\\\"abcdefgh\n")})
	for _, in := range []string{"xtensa-gcc -DMQTT_PASS=\\\"abcdefgh -o x.o\n", "echo abcdefgh\n"} {
		if out := ini.redact(in); strings.Contains(out, "abcdefgh") {
			t.Errorf("the password of an open escaped quote is in the log: %q", out)
		}
	}

	// An open quote must not take the next lines, and with them a later short password, as its value.
	in := "#define FOO_KEY \"x\nfoo\n#define MQTT_PASS \"ab\"\n"
	want := "#define FOO_KEY [hidden]\nfoo\n#define MQTT_PASS [hidden]\n"
	if out := newRedactor(map[string][]byte{"user_config_override.h": []byte(in)}).redact(in); out != want {
		t.Errorf("an open quote ran into the next lines:\ngot  %q\nwant %q", out, want)
	}
}

// Why (CLAUDE.md safety rule 4, #895): an address in a profile file can carry a login
// (#define OTA_URL "http://admin:hunter22@ota.lan/x.bin"). Output that shows the login without its scheme in front
// must not show the password either, so the login and its password are literals of the profile like any other value.
func TestRedactHidesTheLoginOfAnAddressInTheProfile(t *testing.T) {
	r := newRedactor(map[string][]byte{"user_config_override.h": []byte("#define OTA_URL \"http://admin:hunter22@ota.lan/x.bin\"\n")})
	for _, in := range []string{"OTA host admin:hunter22\n", "password hunter22 refused\n"} {
		if out := r.redact(in); strings.Contains(out, "hunter22") {
			t.Errorf("the password of a profile address is in the log: %q", out)
		}
	}
	if out := r.redact("OTA host ota.lan\n"); out != "OTA host ota.lan\n" {
		t.Errorf("the host is not a secret: %q", out)
	}
}

// Why: the compiler error that explains a failed build is at the end of the log, so a log over the cap keeps its
// tail (cut at a line start, marked) and stays within 256 KiB in the database.
func TestStoredLogKeepsTheTail(t *testing.T) {
	line := strings.Repeat("a", 99) + "\n"
	log := ""
	for range (logCap / len(line)) + 50 {
		log = appendTail(log, line)
	}
	log = appendTail(log, "error: STA_PASS1 undeclared\n")
	if len(log) > logCap || !strings.HasPrefix(log, truncatedMark+"a") || !strings.HasSuffix(log, "error: STA_PASS1 undeclared\n") {
		t.Fatalf("len %d, head %q, tail %q", len(log), log[:min(40, len(log))], log[max(0, len(log)-40):])
	}
	if appendTail("x\n", "y\n") != "x\ny\n" {
		t.Error("a short log changed")
	}
	if got := appendTail("", strings.Repeat("b", logCap+5)); len(got) != logCap {
		t.Errorf("one line over the cap: %d bytes", len(got))
	}
}
