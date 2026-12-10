// Package stability judges how stable a device is from the restarts and Wi-Fi samples TasmoFleet
// saw (#325): a boot loop, a weak Wi-Fi link or neither. It is pure: data in, decision out. The
// thresholds are fixed on purpose (maintainer's decision), so every page gives the same answer.
package stability

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Thresholds (approved design of #325).
const (
	BootLoopPerHour = 3   // restarts in 1 h that make a boot loop
	BootLoopPerDay  = 6   // restarts in 24 h that make a boot loop
	WeakDBm         = -75 // an average signal below this is weak
	WeakReconnects  = 10  // Wi-Fi reconnects since boot that make the link weak
	// HealthyRun is the run before a restart that shows the device was not in trouble: a restart that
	// follows a run this long, with a reason that is no fault, is somebody changing something (#1308).
	HealthyRun = 2 * time.Minute
	// bootCountRun is the uptime after which Tasmota raises BootCount: a restart that came sooner repeats the count,
	// and every restart a BootCount step stands for took at least this long (#1671).
	bootCountRun = 10 * time.Second
)

// Level is the verdict shown as a badge.
type Level string

// Levels, worst first when both apply.
const (
	Stable   Level = "stable"
	BootLoop Level = "bootloop"
	WeakWiFi Level = "weakwifi"
)

// Label is the badge text.
func (l Level) Label() string {
	switch l {
	case BootLoop:
		return "Boot loop"
	case WeakWiFi:
		return "Weak Wi-Fi"
	case Stable:
	}
	return "Stable"
}

// Input is everything the verdict is made from.
type Input struct {
	Now     time.Time
	Boots   []model.DeviceBoot // any order
	Samples []model.WifiSample // any order
	// SignalDBm is the current Wifi.Signal (0 = not reported), LinkCount the device's Wifi.LinkCount
	// (0 = not reported; one connect is the normal start), UptimeSec its current uptime.
	SignalDBm int
	LinkCount int
	UptimeSec int64
}

// Result is the verdict with the numbers behind it.
type Result struct {
	Level Level
	// Loop and Weak say which problems apply; Level shows the worse one (a boot loop).
	Loop, Weak bool
	// Restarts counted from the BootCount deltas, so restarts TasmoFleet did not see are included.
	// Restarts of a healthy run that were no fault (deliberate, #1308) and expected ones are left
	// out, so the counts are the ones the boot loop verdict uses, not every stored restart.
	Restarts1h, Restarts24h, Restarts7d int
	LongestUptime                       time.Duration // the longest run in the last 24 h, the current one included
	Last                                *model.DeviceBoot
	LastReason                          Reason
	DominantReason                      Reason // the most frequent reason of the last 24 h (the newest on a tie)
	DominantCount, WindowBoots          int    // how many of the last 24 h's stored restarts have it, and how many there are

	Reconnects int // since boot: LinkCount - 1
	// The signal over the last 24 h: the hourly samples and, when reported, the current reading.
	HasAvg                    bool
	AvgDBm, BestDBm, WorstDBm int
	WeakBySignal              bool
	WeakByReconnects          bool
	Spark                     []int // dBm per sample of the last 24 h, oldest first
}

// Assess judges one device.
func Assess(in Input) Result {
	boots := append([]model.DeviceBoot(nil), in.Boots...)
	sort.SliceStable(boots, func(i, j int) bool { return boots[i].At.Before(boots[j].At) })
	var r Result
	r.Restarts1h = restartsSince(boots, in.Now.Add(-time.Hour))
	r.Restarts24h = restartsSince(boots, in.Now.Add(-24*time.Hour))
	r.Restarts7d = restartsSince(boots, in.Now.Add(-7*24*time.Hour))
	r.Loop = r.Restarts1h >= BootLoopPerHour || r.Restarts24h >= BootLoopPerDay

	r.LongestUptime = time.Duration(min(in.UptimeSec, 24*3600)) * time.Second
	counts, lastSeen := map[string]int{}, map[string]int{}
	byLabel := map[string]Reason{}
	for i, b := range boots {
		if b.At.Before(in.Now.Add(-24 * time.Hour)) {
			continue
		}
		// only the part of the run inside the window: a 27-day run that ended an hour ago is 23 h of the last day (#1671)
		r.LongestUptime = max(r.LongestUptime, min(b.UptimeBefore, b.At.Sub(in.Now.Add(-24*time.Hour))))
		rs := Classify(b.Reason)
		counts[rs.Label]++
		lastSeen[rs.Label], byLabel[rs.Label] = i, rs
	}
	bestLabel := ""
	for l, n := range counts { // most frequent; a tie goes to the one seen last
		if bestLabel == "" || n > counts[bestLabel] || n == counts[bestLabel] && lastSeen[l] > lastSeen[bestLabel] {
			bestLabel = l
		}
	}
	r.DominantReason = byLabel[bestLabel]
	r.DominantCount = counts[bestLabel]
	for _, n := range counts {
		r.WindowBoots += n
	}
	if n := len(boots); n > 0 {
		last := boots[n-1]
		r.Last, r.LastReason = &last, Classify(last.Reason)
	}

	r.Reconnects = max(0, in.LinkCount-1)
	r.WeakByReconnects = r.Reconnects >= WeakReconnects
	var vals []int
	samples := append([]model.WifiSample(nil), in.Samples...)
	sort.SliceStable(samples, func(i, j int) bool { return samples[i].At.Before(samples[j].At) })
	for _, s := range samples {
		if !s.At.Before(in.Now.Add(-24 * time.Hour)) {
			vals = append(vals, s.DBm)
		}
	}
	r.Spark = append([]int(nil), vals...)
	if in.SignalDBm != 0 {
		vals = append(vals, in.SignalDBm)
	}
	if len(vals) > 0 {
		sum := 0
		r.BestDBm, r.WorstDBm = vals[0], vals[0]
		for _, v := range vals {
			sum += v
			r.BestDBm, r.WorstDBm = max(r.BestDBm, v), min(r.WorstDBm, v)
		}
		r.HasAvg, r.AvgDBm = true, int(math.Round(float64(sum)/float64(len(vals))))
		r.WeakBySignal = float64(sum)/float64(len(vals)) < WeakDBm
	}
	r.Weak = r.WeakBySignal || r.WeakByReconnects
	switch {
	case r.Loop:
		r.Level = BootLoop
	case r.Weak:
		r.Level = WeakWiFi
	default:
		r.Level = Stable
	}
	return r
}

// restartsSince counts the restarts at or after from. A row is one restart (Tasmota raises BootCount
// only after 10 s of uptime, so a fast loop repeats a BootCount and every row still counts), plus the
// restarts the BootCount step to the row before it stands for (UnseenBetween), when that row is inside
// the window too: those were restarts TasmoFleet did not see, and both ends being inside the window
// proves they happened inside it. A step the time between the rows cannot hold adds nothing (#1671). A row
// TasmoFleet caused itself (an update and its retry) is not counted, but the restarts missed before
// it are. A row that follows a proven healthy run after a reason that is no fault (deliberate) is
// not counted either (#1308). Boots must be sorted oldest first.
func restartsSince(boots []model.DeviceBoot, from time.Time) int {
	n := 0
	for i, b := range boots {
		if b.At.Before(from) {
			continue
		}
		w := 1
		if i > 0 && !boots[i-1].At.Before(from) {
			if unseen, ok := UnseenBetween(boots[i-1], b); ok {
				w += unseen
			}
		}
		if b.Expected || deliberate(boots, i) {
			w--
		}
		n += w
	}
	return n
}

// UnseenBetween is how many restarts TasmoFleet did not see between two stored rows of a device, prev the earlier: the
// BootCount step minus the restart of cur itself. Nothing is unseen when either BootCount is not known (0) or the count
// did not rise. ok is false when the step is larger than the time between the rows can hold (#1671): every unseen
// restart ran at least bootCountRun to raise the count, and the run cur reports (UptimeBefore, 0 when not known) took
// its time too. Both stored figures err on the safe side (At is when the restart was noticed, UptimeBefore the last
// uptime seen), so a real unseen loop always fits; a step that does not fit came from a stale or foreign BootCount and
// proves nothing.
func UnseenBetween(prev, cur model.DeviceBoot) (unseen int, ok bool) {
	if prev.BootCount <= 0 || cur.BootCount <= prev.BootCount {
		return 0, true
	}
	unseen = cur.BootCount - prev.BootCount - 1
	if cur.UptimeBefore < 0 {
		return unseen, false // no device reports a negative run: a wrapped or foreign uptime proves nothing
	}
	capacity := max(0, int((cur.At.Sub(prev.At)-cur.UptimeBefore)/bootCountRun))
	return unseen, unseen <= capacity
}

// deliberate says whether the stored rows prove that restart i ended a healthy run and was no fault.
// Both must hold: a known reason that points at no fault (a crash, watchdog, brown-out or glitch always
// counts, and so does an empty or unknown text), and a run of at least HealthyRun before it. A reason alone proves nothing: an ESP32 panic
// reads like a command ("Software reset CPU"), and Tasmota's own Wi-Fi restarts read "Software/System
// restart". Nothing else clears a restart: no earlier row, an unknown BootCount, a BootCount that
// dropped, a step that hides restarts we did not see, or a short gap all leave it counted.
func deliberate(boots []model.DeviceBoot, i int) bool {
	b := boots[i]
	if rs := Classify(b.Reason); rs.Attention || !rs.Known {
		return false
	}
	if b.UptimeBefore >= HealthyRun {
		return true
	}
	// Else the gap to the row before it. A step of exactly 1 means one run reached Tasmota's 10 s
	// increment and no restart went unseen between the two rows. The gap overstates the run by the
	// time the device needed to reach Wi-Fi and MQTT (the row is written on connect), which HealthyRun
	// stays well above. A step of 0 proves no run: a frozen BootCount is what a supply that keeps
	// cycling looks like ("Power On" is all an ESP8266 says for a brown-out), so a gap alone never
	// clears it.
	if i == 0 {
		return false
	}
	p := boots[i-1]
	if b.BootCount <= 0 || p.BootCount <= 0 || b.BootCount-p.BootCount != 1 {
		return false
	}
	return b.At.Sub(p.At) >= HealthyRun
}

// Reason is Tasmota's RestartReason in plain words.
type Reason struct {
	Label string // "Crash (exception)"
	Short string // lower case, for a sentence: "crash"
	Raw   string // as the device sent it
	// Attention: a reason that points at a fault (crash, watchdog, brown-out). Known is false for a
	// text the mapping does not know; Label is then the raw text.
	Attention bool
	Known     bool
}

// Classify maps a RestartReason text by keyword. ESP8266 and ESP32 word the same events differently
// ("Software/System restart", "Software reset CPU", "Timer Group0 Watch dog reset digital core") and
// the texts change between Tasmota versions, so matching is by keyword, and a text the mapping does
// not know is shown as it came. The texts are the ones of Tasmota's support.ino (ESP8266 and "Blocked
// Loop") and support_esp32.ino (ESP32). A crash dump arrives as an object whose Reason is one of them.
func Classify(raw string) Reason {
	s := strings.ToLower(strings.TrimSpace(raw))
	mk := func(label, short string, attention bool) Reason {
		return Reason{Label: label, Short: short, Raw: raw, Attention: attention, Known: true}
	}
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(s, w) {
				return true
			}
		}
		return false
	}
	switch {
	case s == "":
		return Reason{Label: "Unknown", Short: "unknown reason", Raw: raw}
	case has("watch dog", "watchdog", "wdt", "blocked loop", "time group", "timer group"):
		// Time Group0/1 reset CPU is the timer group's watchdog; Blocked Loop is Tasmota's own
		return mk("Device hung, watchdog reset", "watchdog reset", true)
	case has("exception", "panic"):
		return mk("Crash (exception)", "crash", true)
	case has("brownout", "brown-out", "brown out", "vdd voltage is not stable"):
		return mk("Supply voltage dropped (brown-out)", "brown-out", true)
	case has("glitch"):
		return mk("Supply glitch", "supply glitch", true)
	case has("power on", "power-on", "poweron"):
		return mk("Power was switched on", "power-on", false)
	case has("deep") && has("sleep"):
		return mk("Woke from deep sleep", "deep sleep wake-up", false)
	case has("external system"):
		return mk("Reset button or pin", "reset button", false)
	case has("software", "system restart"):
		return mk("Restarted by command or update", "restart by command", false)
	}
	return Reason{Label: strings.TrimSpace(raw), Short: strings.TrimSpace(raw), Raw: raw}
}
