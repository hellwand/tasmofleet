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
	got += l.write([]byte("ret-1 more\nnext line\n"))
	got += l.write([]byte(strings.Repeat("y", maxPartialLine+1) + "\nlast\n"))
	got += l.flush()
	if want := tooLongMark + "next line\n" + tooLongMark + "last\n"; got != want {
		t.Fatalf("got %q...%q (%d bytes), want %q", got[:min(40, len(got))], got[max(0, len(got)-60):], len(got), want)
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
