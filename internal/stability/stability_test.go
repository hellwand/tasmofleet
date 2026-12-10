package stability

import (
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

var now = time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)

func boot(ago time.Duration, count int, reason string) model.DeviceBoot {
	return model.DeviceBoot{At: now.Add(-ago), BootCount: count, Reason: reason}
}

// Why: a boot loop is the reason the page exists. Three restarts in the last hour must flag it, and
// two must not (a person restarting a device twice while testing is not a fault).
func TestBootLoopNeedsThreeRestartsInAnHour(t *testing.T) {
	two := Assess(Input{Now: now, Boots: []model.DeviceBoot{boot(10*time.Minute, 11, "Exception"), boot(20*time.Minute, 10, "Exception")}})
	if two.Loop || two.Level != Stable {
		t.Fatalf("2 restarts in 1 h: loop %v level %s, want stable", two.Loop, two.Level)
	}
	three := Assess(Input{Now: now, Boots: []model.DeviceBoot{boot(10*time.Minute, 12, "Exception"), boot(20*time.Minute, 11, "Exception"), boot(30*time.Minute, 10, "Exception")}})
	if !three.Loop || three.Level != BootLoop || three.Restarts1h != 3 {
		t.Fatalf("3 restarts in 1 h: %+v", three)
	}
}

// Why: a device that restarts every four hours never reaches 3 per hour but is just as sick; six in
// 24 h catches it. Five must not.
func TestBootLoopOverADayNeedsSixRestarts(t *testing.T) {
	var five, six []model.DeviceBoot
	for i := 1; i <= 6; i++ {
		b := boot(time.Duration(i)*3*time.Hour, i, "Software watchdog")
		if i <= 5 {
			five = append(five, b)
		}
		six = append(six, b)
	}
	if r := Assess(Input{Now: now, Boots: five}); r.Loop || r.Restarts24h != 5 {
		t.Fatalf("5 in 24 h: loop %v, restarts %d", r.Loop, r.Restarts24h)
	}
	if r := Assess(Input{Now: now, Boots: six}); !r.Loop || r.Restarts24h != 6 || r.Restarts1h != 0 {
		t.Fatalf("6 in 24 h: loop %v, 24h %d, 1h %d", r.Loop, r.Restarts24h, r.Restarts1h)
	}
}

// Why: TasmoFleet is not always listening (it restarts, MQTT drops). BootCount keeps counting on the
// device, so a jump from 10 to 14 between two rows we saw means three restarts we missed: the
// count must include them or a real loop looks like one restart.
func TestMissedRestartsAreCountedFromBootCountSteps(t *testing.T) {
	r := Assess(Input{Now: now, Boots: []model.DeviceBoot{boot(50*time.Minute, 10, "Power on"), boot(5*time.Minute, 14, "Exception")}})
	if r.Restarts1h != 5 || !r.Loop {
		t.Fatalf("restarts in 1 h = %d (loop %v), want 1 + 4 steps = 5", r.Restarts1h, r.Loop)
	}
}

// Why: after weeks offline BootCount may have moved by hundreds. Those restarts happened somewhere
// in the gap, not necessarily in the window, so a step from a row outside the window must count as
// one restart, or a healthy device would show a boot loop on its first sighting.
func TestBootCountStepFromOutsideTheWindowCountsOnce(t *testing.T) {
	r := Assess(Input{Now: now, Boots: []model.DeviceBoot{boot(30*24*time.Hour, 10, "Power on"), boot(5*time.Minute, 510, "Software/System restart")}})
	if r.Restarts1h != 1 || r.Restarts24h != 1 || r.Loop {
		t.Fatalf("1h %d 24h %d loop %v, want 1, 1, false", r.Restarts1h, r.Restarts24h, r.Loop)
	}
}

// Why: a BootCount that goes down or restarts at 1 (settings reset, a replaced board with the same
// topic) is no negative or zero step; each row still is one restart.
func TestBootCountThatDropsCountsEveryRowOnce(t *testing.T) {
	r := Assess(Input{Now: now, Boots: []model.DeviceBoot{boot(30*time.Minute, 90, ""), boot(5*time.Minute, 2, ""), boot(2*time.Minute, 0, "")}})
	if r.Restarts1h != 3 {
		t.Fatalf("restarts = %d, want 3", r.Restarts1h)
	}
}

func TestWeakWifiBySignalNeedsAnAverageBelowTheThreshold(t *testing.T) {
	samples := []model.WifiSample{{At: now.Add(-3 * time.Hour), DBm: -85}, {At: now.Add(-2 * time.Hour), DBm: -80}, {At: now.Add(-time.Hour), DBm: -90}}
	r := Assess(Input{Now: now, Samples: samples, SignalDBm: -82})
	if !r.Weak || !r.WeakBySignal || r.Level != WeakWiFi || r.AvgDBm != -84 || r.BestDBm != -80 || r.WorstDBm != -90 {
		t.Fatalf("%+v", r)
	}
	// Why: one dip to -78 in an otherwise good hour is not a weak link, only the average counts.
	ok := Assess(Input{Now: now, Samples: []model.WifiSample{{At: now.Add(-time.Hour), DBm: -60}, {At: now.Add(-2 * time.Hour), DBm: -62}}, SignalDBm: -78})
	if ok.Weak {
		t.Fatalf("average %d reported weak", ok.AvgDBm)
	}
}

// Why: the boundary is "below -75": exactly -75 dBm is still acceptable (some fixtures sit there).
func TestMinusSeventyFiveIsNotWeak(t *testing.T) {
	if Assess(Input{Now: now, SignalDBm: -75}).Weak {
		t.Fatal("-75 dBm is weak, want not weak")
	}
	if !Assess(Input{Now: now, SignalDBm: -76}).Weak {
		t.Fatal("-76 dBm is not weak, want weak")
	}
}

// Why: samples older than a day describe a link that may have been fixed since.
func TestOldSamplesDoNotCount(t *testing.T) {
	r := Assess(Input{Now: now, SignalDBm: -60, Samples: []model.WifiSample{{At: now.Add(-30 * time.Hour), DBm: -95}}})
	if r.Weak || len(r.Spark) != 0 {
		t.Fatalf("old sample counted: %+v", r)
	}
}

// Why: Tasmota's LinkCount starts at 1 (the first connect after boot is normal), so 10 reconnects
// means LinkCount 11, and a device that reports no LinkCount must never be called weak.
func TestWeakByReconnectsCountsFromLinkCountMinusOne(t *testing.T) {
	if r := Assess(Input{Now: now, LinkCount: 10}); r.Weak || r.Reconnects != 9 {
		t.Fatalf("LinkCount 10: weak %v reconnects %d", r.Weak, r.Reconnects)
	}
	if r := Assess(Input{Now: now, LinkCount: 11}); !r.Weak || !r.WeakByReconnects || r.Reconnects != 10 {
		t.Fatalf("LinkCount 11: %+v", r)
	}
	if r := Assess(Input{Now: now}); r.Weak || r.Reconnects != 0 {
		t.Fatalf("no data: %+v", r)
	}
}

// Why: when both apply the badge must show the worse one, a boot loop, while Weak stays visible
// for the notice.
func TestBootLoopOutranksWeakWifi(t *testing.T) {
	r := Assess(Input{Now: now, SignalDBm: -90, Boots: []model.DeviceBoot{boot(time.Minute, 3, ""), boot(2*time.Minute, 2, ""), boot(3*time.Minute, 1, "")}})
	if r.Level != BootLoop || !r.Weak {
		t.Fatalf("level %s weak %v", r.Level, r.Weak)
	}
}

func TestLongestUptimeAndDominantReason(t *testing.T) {
	b := []model.DeviceBoot{boot(3*time.Hour, 1, "Power on"), boot(2*time.Hour, 2, "Exception"), boot(time.Hour, 3, "Exception")}
	b[1].UptimeBefore, b[2].UptimeBefore = 12*time.Minute, 9*time.Minute
	r := Assess(Input{Now: now, Boots: b, UptimeSec: 300})
	if r.LongestUptime != 12*time.Minute {
		t.Fatalf("longest %v", r.LongestUptime)
	}
	if r.DominantReason.Label != "Crash (exception)" || r.LastReason.Label != "Crash (exception)" {
		t.Fatalf("dominant %q last %q", r.DominantReason.Label, r.LastReason.Label)
	}
}

// Why: both chip families word the same events differently, and the maintainer wants unknown texts
// shown raw rather than guessed. The texts are the ones in Tasmota's support.ino and support_esp32.ino.
func TestClassifyMapsTheRealEsp8266AndEsp32Strings(t *testing.T) {
	const (
		power   = "Power was switched on"
		soft    = "Restarted by command or update"
		sleep   = "Woke from deep sleep"
		button  = "Reset button or pin"
		hung    = "Device hung, watchdog reset"
		crash   = "Crash (exception)"
		brown   = "Supply voltage dropped (brown-out)"
		glitch  = "Supply glitch"
		unknown = ""
	)
	for _, c := range []struct {
		raw, label string
		attention  bool
	}{
		// ESP8266 (ESP.getResetReason) and Tasmota's own
		{"Power on", power, false},
		{"Hardware Watchdog", hung, true},
		{"Exception", crash, true},
		{"Software Watchdog", hung, true}, // not "software restart": the watchdog wins
		{"Software/System restart", soft, false},
		{"Deep-Sleep Wake", sleep, false},
		{"External System", button, false},
		{"Blocked Loop", hung, true},
		// ESP32 (ESP32GetResetReason)
		{"Vbat power on reset", power, false},
		{"Software reset digital core", soft, false},
		{"Legacy watch dog reset digital core", hung, true},
		{"Deep Sleep reset digital core", sleep, false},
		{"Timer Group0 Watch dog reset digital core", hung, true},
		{"Timer Group1 Watch dog reset digital core", hung, true},
		{"RTC Watch dog Reset digital core", hung, true},
		{"Time Group0 reset CPU", hung, true},
		{"Software reset CPU", soft, false},
		{"RTC Watch dog Reset CPU", hung, true},
		{"Reset when the vdd voltage is not stable", brown, true},
		{"RTC Watch dog reset digital core and rtc module", hung, true},
		{"Time Group1 reset CPU", hung, true},
		{"Super watchdog reset digital core and rtc module", hung, true},
		{"Glitch reset digital core and rtc module", glitch, true},
		{"Power glitch reset digital core and rtc module", glitch, true},
		// no useful words: shown as they came
		{"or APP CPU, reseted by PRO CPU", unknown, false},
		{"Efuse reset digital core", unknown, false},
		{"Flux capacitor", unknown, false},
	} {
		r := Classify(c.raw)
		want := c.label
		if want == unknown {
			want = c.raw
		}
		if r.Label != want || r.Attention != c.attention || r.Known != (c.label != unknown) {
			t.Errorf("%q -> %+v, want %q attention %v", c.raw, r, want, c.attention)
		}
	}
	if r := Classify(""); r.Known || r.Label != "Unknown" {
		t.Errorf("empty: %+v", r)
	}
}

// Why: Tasmota raises BootCount only after 10 s of uptime, so a loop of faster boots repeats the same
// BootCount. Every stored row is a restart whatever its BootCount says, or the worst loops are invisible.
func TestFastBootLoopWithAFrozenBootCountIsStillALoop(t *testing.T) {
	var b []model.DeviceBoot
	for i := 1; i <= 4; i++ {
		b = append(b, boot(time.Duration(i)*5*time.Minute, 77, "Exception"))
	}
	if r := Assess(Input{Now: now, Boots: b}); r.Restarts1h != 4 || !r.Loop {
		t.Fatalf("restarts %d loop %v, want 4 and a loop", r.Restarts1h, r.Loop)
	}
}

// Why: an update restarts the device twice (through the minimal image) and a retry again; three
// restarts in an hour that TasmoFleet caused itself are no boot loop. The thresholds stay as they are:
// the same three restarts without that cause are one. They are 40 s apart here: it is Expected that
// clears them, not a healthy run in between (that is #1308's rule, tested below).
func TestRestartsTasmoFleetCausedDoNotCountTowardsABootLoop(t *testing.T) {
	var caused, own []model.DeviceBoot
	for i := 1; i <= 3; i++ {
		b := boot(time.Duration(i)*40*time.Second, 40-i, "Software/System restart")
		own = append(own, b)
		b.Expected = true
		caused = append(caused, b)
	}
	r := Assess(Input{Now: now, Boots: caused})
	if r.Loop || r.Restarts1h != 0 || r.Last == nil {
		t.Fatalf("update restarts: loop %v, 1h %d (last restart must still show)", r.Loop, r.Restarts1h)
	}
	if !Assess(Input{Now: now, Boots: own}).Loop {
		t.Fatal("the same restarts with no known cause are a loop")
	}
	// Restarts missed before an expected one still count: BootCount went 10 -> 14 across it.
	m := []model.DeviceBoot{boot(50*time.Minute, 10, "Exception"), boot(5*time.Minute, 14, "Software/System restart")}
	m[1].Expected = true
	if r := Assess(Input{Now: now, Boots: m}); r.Restarts1h != 1+3 {
		t.Fatalf("restarts %d, want the first row plus 3 missed ones", r.Restarts1h)
	}
}

// row is a stored restart: ago, BootCount, reason and the uptime the device reported before it.
func row(ago time.Duration, count int, reason string, uptimeBefore time.Duration) model.DeviceBoot {
	b := boot(ago, count, reason)
	b.UptimeBefore = uptimeBefore
	return b
}

// Why (#1308): a device that is set up (plugged in, MQTT settings sent over HTTP, a template changed)
// restarts three times within an hour and runs normally between them. That is no boot loop: the
// warning on a new device is a false alarm that teaches people to ignore it. The shapes are the ones
// seen on 2026-11-26 on four seasonal plugs. Literal durations are used so the test pins the rule,
// not the constant.
func TestDeliberateRestartsWithHealthyRunsAreNoBootLoop(t *testing.T) {
	const sw = "Software/System restart"
	min := time.Minute
	cases := map[string][]model.DeviceBoot{
		// Added (first row), two restarts of TasmoFleet's own, then two restarts after short-ish runs.
		"balcony": {
			row(14*min, 3, "Power On", 0),
			func() model.DeviceBoot { b := row(10*min, 4, sw, 9*time.Second); b.Expected = true; return b }(),
			func() model.DeviceBoot { b := row(9*min, 5, sw, 9*time.Second); b.Expected = true; return b }(),
			row(6*min, 6, sw, 9*time.Second),
			row(4*min+10*time.Second, 7, sw, 114*time.Second),
		},
		"kitchen": {row(40*min, 3, "Power On", 0), row(39*min-50*time.Second, 4, sw, 5*time.Second), row(10*min, 5, sw, 5*time.Second)},
		"office":  {row(30*min, 3, "Power On", 0), row(18*min, 4, sw, 5*time.Second), row(17*min+21*time.Second, 5, sw, 5*time.Second)},
	}
	for name, boots := range cases {
		r := Assess(Input{Now: now, Boots: boots})
		if r.Loop || r.Level != Stable || r.Restarts1h != 2 {
			t.Errorf("%s: loop %v level %s restarts in 1 h %d, want stable and 2 (the add and the one after a short run)", name, r.Loop, r.Level, r.Restarts1h)
		}
		if r.Last == nil {
			t.Errorf("%s: the last restart must still show", name)
		}
	}
}

// Why (#1308): a reason alone cannot clear a restart (an ESP32 panic reads "Software reset CPU", the
// Wi-Fi restarts of Tasmota read "Software/System restart"), and a run alone cannot either (a crash
// after a long run is still a crash). Only a reason that is no fault together with a proven healthy
// run does. The guard rows pin the safe side: real loops stay flagged.
func TestABootLoopNeedsAFaultOrShortRuns(t *testing.T) {
	const sw = "Software/System restart"
	min := time.Minute
	cases := []struct {
		name     string
		boots    []model.DeviceBoot
		loop     bool
		restarts int // in the last hour
	}{
		{"restarts 10 min apart after a healthy run each", []model.DeviceBoot{row(30*min, 10, sw, 0), row(20*min, 11, sw, 0), row(10*min, 12, sw, 0)}, false, 1},
		{"wall switch flicked, power-ons 20 min apart", []model.DeviceBoot{row(50*min, 10, "Power On", 0), row(30*min, 11, "Power On", 0), row(10*min, 12, "Power On", 0)}, false, 1},
		{"uptime before says 3 h, even with no row before", []model.DeviceBoot{row(30*min, 10, sw, 3*time.Hour), row(20*min, 11, sw, 3*time.Hour), row(10*min, 12, sw, 3*time.Hour)}, false, 0},
		// The run before the second row must fit the 10 minutes since the first (#1671): a 3 h run there would make the
		// step implausible, and an implausible step proves nothing.
		{"uptime before says 3 min but BootCount steps hide restarts", []model.DeviceBoot{row(30*min, 10, sw, 3*time.Hour), row(20*min, 14, sw, 3*min)}, true, 3},
		{"crash every 20 min is a fault whatever the run", []model.DeviceBoot{row(50*min, 10, "Exception", 15*min), row(30*min, 11, "Exception", 15*min), row(10*min, 12, "Exception", 15*min)}, true, 3},
		{"ESP32 software reset 40 s apart", []model.DeviceBoot{row(2*min, 10, "Software reset CPU", 0), row(80*time.Second, 11, "Software reset CPU", 0), row(40*time.Second, 12, "Software reset CPU", 0)}, true, 3},
		{"power-on cycling 30 s apart", []model.DeviceBoot{row(90*time.Second, 10, "Power On", 0), row(60*time.Second, 11, "Power On", 0), row(30*time.Second, 12, "Power On", 0)}, true, 3},
		{"brown-out 10 min apart", []model.DeviceBoot{row(30*min, 10, "Brownout reset", 5*min), row(20*min, 11, "Brownout reset", 5*min), row(10*min, 12, "Brownout reset", 5*min)}, true, 3},
		{"unknown BootCount proves no run", []model.DeviceBoot{row(30*min, 0, sw, 0), row(20*min, 0, sw, 0), row(10*min, 0, sw, 0)}, true, 3},
		// Unknown or empty reasons are not "no fault": a text the mapping does not know (ESP32-C3/S3
		// eFuse or USB resets) may be a fault, so the safe side keeps counting.
		{"empty reason 10 min apart", []model.DeviceBoot{row(30*min, 10, "", 0), row(20*min, 11, "", 0), row(10*min, 12, "", 0)}, true, 3},
		{"unknown reason 10 min apart", []model.DeviceBoot{row(30*min, 10, "Reset by SLC module, reset digital core", 0), row(20*min, 11, "Reset by SLC module, reset digital core", 0), row(10*min, 12, "Reset by SLC module, reset digital core", 0)}, true, 3},
		// A frozen BootCount means no run reached the 10 s increment: on ESP8266 a supply that keeps
		// cycling reads "Power On", so rows 5 min apart with the count stuck are no healthy runs.
		{"power-on with a frozen BootCount 5 min apart", []model.DeviceBoot{row(20*min, 10, "Power On", 0), row(15*min, 10, "Power On", 0), row(10*min, 10, "Power On", 0), row(5*min, 10, "Power On", 0)}, true, 4},
		// The Wi-Fi config cycle reboots every 180 s off the network: TasmoFleet sees only the BootCount
		// step when the device returns. Six restarts in between are not a healthy run.
		{"WifiConfig cycle seen as a BootCount step", []model.DeviceBoot{row(55*min, 30, sw, 0), row(5*min, 36, sw, 0)}, true, 1 + 6},
		// Accepted: a panic reads like a command on ESP32, so one that comes after runs of 2 min or more
		// is not told from a deliberate restart by these rows. Flagged by the reason when it reads as
		// one (Exception, watchdog, brown-out), not by this text.
		{"ESP32 software reset every 7 min (accepted)", []model.DeviceBoot{row(56*min, 10, "Software reset CPU", 0), row(49*min, 11, "Software reset CPU", 0), row(42*min, 12, "Software reset CPU", 0), row(35*min, 13, "Software reset CPU", 0)}, false, 1},
	}
	for _, c := range cases {
		r := Assess(Input{Now: now, Boots: c.boots})
		if r.Loop != c.loop || r.Restarts1h != c.restarts {
			t.Errorf("%s: loop %v restarts in 1 h %d, want %v and %d", c.name, r.Loop, r.Restarts1h, c.loop, c.restarts)
		}
	}
}

// Why (#1671): a BootCount step only stands for restarts TasmoFleet did not see when the time between the two rows
// could hold them: Tasmota raises BootCount after 10 s of uptime, so every unseen restart needs at least 10 s, and the
// run the later row reports (UptimeBefore) was part of that time too. A step the gap cannot hold (a stale or foreign
// BootCount) made 4 restarts read as 39 and showed a boot loop on a device that was updated twice. The first case is
// that shape: all four rows read "Software reset CPU" (known, no fault); 9:36 ended a 27-day run and 10:09 a 30-minute
// run, so both are deliberate (#1308), which is why only 9:37 and 10:10 (runs of 39 s and 8 s) count. The other cases
// pin the safe side: a step that fits its gap, also one exactly at the limit, still counts, and a fast loop that
// repeats its BootCount stays a loop.
func TestBootCountStepThatTheGapCannotHoldIsNoBootLoop(t *testing.T) {
	const sw = "Software reset CPU" // ESP32's text for a restart by command or update
	min := time.Minute
	cases := []struct {
		name     string
		boots    []model.DeviceBoot
		loop     bool
		restarts int // in the last hour
	}{
		{"#1671: step 35 across a 30-minute run is no boot loop", []model.DeviceBoot{
			row(59*min, 100, sw, 27*24*time.Hour), // 9:36, after 27 days
			row(58*min, 101, sw, 39*time.Second),  // 9:37, after 39 s
			row(26*min, 136, sw, 30*min),          // 10:09, after 30 min: the gap since 9:37 is 32 min, room for 12
			row(25*min, 137, sw, 8*time.Second),   // 10:10, after 8 s
		}, false, 2},
		{"a step of 5 over 10 minutes is a real unseen loop", []model.DeviceBoot{row(15*min, 10, "Exception", 0), row(5*min, 15, "Exception", 0)}, true, 1 + 5},
		{"a step exactly as large as the gap allows counts", []model.DeviceBoot{row(15*min, 10, "Exception", 0), row(5*min, 71, "Exception", 0)}, true, 1 + 61},
		{"a fast loop that repeats its BootCount is a loop", []model.DeviceBoot{row(80*time.Second, 77, "Exception", 0), row(60*time.Second, 77, "Exception", 0), row(40*time.Second, 77, "Exception", 0), row(20*time.Second, 77, "Exception", 0)}, true, 4},
	}
	for _, c := range cases {
		r := Assess(Input{Now: now, Boots: c.boots})
		if r.Loop != c.loop || r.Restarts1h != c.restarts {
			t.Errorf("%s: loop %v restarts in 1 h %d, want %v and %d", c.name, r.Loop, r.Restarts1h, c.loop, c.restarts)
		}
	}
}

// Why (#1671): a step the gap cannot hold is no proof of unseen restarts, but the row itself is still a restart
// TasmoFleet saw, so it counts once: dropping it would hide a crash whose reply carried a wrong BootCount. One step
// past the limit is enough to stop the step from counting, and a row after one stored without a BootCount (0, not
// known) adds no step either.
func TestImplausibleStepStillCountsTheRowItself(t *testing.T) {
	min := time.Minute
	cases := []struct {
		name     string
		boots    []model.DeviceBoot
		restarts int
	}{
		{"step 35 after a 30 s run 1 min later", []model.DeviceBoot{row(20*min, 10, "Exception", 0), row(19*min, 45, "Exception", 30*time.Second)}, 1 + 1},
		{"one unseen restart more than 10 minutes can hold", []model.DeviceBoot{row(15*min, 10, "Exception", 0), row(5*min, 72, "Exception", 0)}, 1 + 1},
		{"a row after one without a BootCount", []model.DeviceBoot{row(30*min, 10, "Exception", 0), row(20*min, 0, "Exception", 0), row(10*min, 20, "Exception", 0)}, 3},
	}
	for _, c := range cases {
		if r := Assess(Input{Now: now, Boots: c.boots}); r.Restarts1h != c.restarts {
			t.Errorf("%s: restarts in 1 h %d, want %d", c.name, r.Restarts1h, c.restarts)
		}
	}
	if unseen, ok := UnseenBetween(row(20*min, 10, "Exception", 0), row(19*min, 45, "Exception", 30*time.Second)); ok || unseen != 34 {
		t.Errorf("UnseenBetween = %d, %v; want 34 not plausible (the log names the step)", unseen, ok)
	}
}

// Why (#1671): "Longest uptime" is labelled "in the last 24 hours", so a run that started before the window counts only
// with the part inside it: a 27-day run that ended an hour ago is 23 hours of the last day, not 27 days. The clamp is
// for this figure only: the stored run still proves a healthy run before the restart, so the restart one minute inside
// the window stays deliberate and does not count.
func TestLongestUptimeCountsOnlyThePartInsideTheWindow(t *testing.T) {
	r := Assess(Input{Now: now, Boots: []model.DeviceBoot{row(time.Hour, 100, "Software reset CPU", 27*24*time.Hour)}, UptimeSec: 3600})
	if r.LongestUptime != 23*time.Hour {
		t.Errorf("longest uptime %v, want the 23 h of the run inside the window", r.LongestUptime)
	}
	r = Assess(Input{Now: now, Boots: []model.DeviceBoot{row(24*time.Hour-time.Minute, 100, "Software reset CPU", 2*time.Minute+time.Second)}})
	if r.LongestUptime != time.Minute || r.Restarts24h != 0 {
		t.Errorf("longest uptime %v, restarts in 24 h %d; want 1 min and 0 (the run before it was healthy)", r.LongestUptime, r.Restarts24h)
	}
}

// Why (#1671): the capacity bound is the defence against a stale or foreign BootCount, so it must not open on a run no
// device can report. A negative UptimeBefore (a negative UptimeSec from a foreign source, or one so large that the
// conversion to a Duration wrapped) would make the gap look endless and turn a step of 4990 into a boot loop of 4991
// restarts. No device runs for a negative time, so the step proves nothing and both rows count once.
func TestUnseenBetweenRefusesANegativeRun(t *testing.T) {
	t0 := now.Add(-40 * time.Minute)
	wraps := int64(9_300_000_000) // seconds; times time.Second it wraps below zero, as the conversion in health does
	for _, before := range []time.Duration{-time.Duration(1e8) * time.Second, time.Duration(wraps) * time.Second} {
		prev := model.DeviceBoot{At: t0, BootCount: 10}
		cur := model.DeviceBoot{At: t0.Add(30 * time.Minute), BootCount: 5000, UptimeBefore: before}
		if unseen, ok := UnseenBetween(prev, cur); ok {
			t.Errorf("UptimeBefore %v: UnseenBetween = %d, ok; want the step refused", before, unseen)
		}
		if r := Assess(Input{Now: now, Boots: []model.DeviceBoot{prev, cur}}); r.Restarts1h != 2 {
			t.Errorf("UptimeBefore %v: restarts in 1 h %d, want 2 (both rows once)", before, r.Restarts1h)
		}
	}
}
