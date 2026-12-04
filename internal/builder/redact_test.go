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

func testRedactor() *redactor {
	return newRedactor(map[string][]byte{"user_config_override.h": []byte(overrideH), "platformio_tasmota_cenv.ini": []byte(cenvIni)})
}

// Why (CLAUDE.md safety rule 4, #896): the build log reaches the browser. Compiler command lines echo every -D
// value and a failing header is printed with its #define lines, so the values of PASS, PWD, KEY, SECRET and TOKEN
// names must be hidden; short values (a port, a flag) stay, because they carry no password and help to read the log.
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
	for _, keep := range []string{"-DUSE_SHORT=1", "-DMY_KEY=abc", "#define KEY_HOLD_TIME 40", "#define USE_KEYBOARD\n#define MQTT_HOST", `"broker.lan"`, "#define STA_PASS1 [hidden]", "-D API_SECRET=[hidden]"} {
		if !strings.Contains(out, keep) {
			t.Errorf("%q is missing; short values and other names stay readable:\n%s", keep, out)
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
	got := l.write([]byte("SS0 \"x\"\ncompiling\n")) // short value: stays
	got += l.write([]byte("#define STA_PASS1 \"split-sec"))
	got += l.write([]byte("ret-value\"\n#define WIFI_KEY trail"))
	if !strings.HasPrefix(got, "#define STA_PASS0 \"x\"\ncompiling\n") || strings.Contains(got, "split-sec") || strings.Contains(got, "ret-value") || !strings.Contains(got, "#define STA_PASS1 [hidden]\n") {
		t.Fatalf("a value split across two chunks leaked: %q", got)
	}
	if strings.Contains(got, "WIFI_KEY") {
		t.Fatalf("an unfinished line was passed on: %q", got)
	}
	if rest := l.flush(); rest != "#define WIFI_KEY [hidden]" {
		t.Fatalf("flush = %q, want the last line redacted", rest)
	}

	long := strings.Repeat("x", maxPartialLine+10)
	if out := l.write([]byte(long)); len(out) != len(long) {
		t.Fatalf("a line longer than %d bytes without an end is held forever: %d bytes passed", maxPartialLine, len(out))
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
