package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/events"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
)

// sessionChecker is implemented by *auth.Service: Recheck re-resolves the principal of an open stream
// from the stored session, so logout, revocation, a password change or a removed group are seen. A stream
// without a stored session (a Home Assistant user on ingress, a header principal behind TRUSTED_PROXIES)
// always gets an error there and ends (auth.ErrIngressRecheck, auth.ErrHeaderRecheck); the browser
// reconnects through the Supervisor or the proxy, which checks the user again.
type sessionChecker interface {
	Recheck(r *http.Request) (model.Principal, error)
}

// adminStreamOpen is the re-check of a stream of an admin-only route (network scan, firmware
// prefetch), run every SSERecheck: the session must still be valid and still an admin. A route's
// role is checked once when the stream opens, so without this a demoted admin keeps receiving data a
// fresh request would be refused (GHSA-wq89-cqcx-3h3h). A stream of a new admin-only route calls it too.
func adminStreamOpen(r *http.Request, checker sessionChecker) bool {
	if checker == nil {
		return true
	}
	p, err := checker.Recheck(r)
	return err == nil && p.Role >= model.RoleAdmin
}

// acquireStream reserves a stream slot for the user.
func (h *handler) acquireStream(user string) bool {
	h.sseMu.Lock()
	defer h.sseMu.Unlock()
	if h.sseTotal >= h.d.MaxStreams || h.sseUsers[user] >= h.d.MaxStreamsPerUser {
		return false
	}
	h.sseTotal++
	h.sseUsers[user]++
	return true
}

func (h *handler) releaseStream(user string) {
	h.sseMu.Lock()
	defer h.sseMu.Unlock()
	h.sseTotal--
	if h.sseUsers[user]--; h.sseUsers[user] <= 0 {
		delete(h.sseUsers, user)
	}
}

// sseRetry is the reconnect delay the event stream asks browsers for.
const sseRetry = 4 * time.Second

// sseRetryPlanned is the reconnect delay of a planned end at the re-check (a stream without a stored
// session, see sessionChecker). The hub keeps no backlog, so a notice published while the tab is between
// two streams is lost to it; asking for sseRetry here would leave the tab blind 4 s of every re-check
// interval (#1599). The next stream sends sseRetry again, and a refused reconnect falls back to the
// client's backoff.
const sseRetryPlanned = 250 * time.Millisecond

// events streams hub events as SSE. Health changes carry ready-made HTML
// fragments (htmx-ext-sse swaps them into the row cells named
// "health-<id>" / "uptime-<id>" / "wifi-<id>"), so the device table updates in place and
// keeps the user's row selection. Inventory changes and dropped events ask
// the table to reload.
func (h *handler) events(w http.ResponseWriter, r *http.Request) {
	user := actor(r)
	base := httpx.BasePath(r.Context())
	// Browser notifications (#540) are for admins: only they can turn them on (Settings is theirs),
	// and a failed snapshot is theirs to see. A page without live data asks for the notices alone
	// (?only=notice, notify.js), so a tab on such a page shows them too.
	p, _ := auth.FromContext(r.Context())
	admin := p.Role >= model.RoleAdmin
	topics := []events.Topic{events.TopicHealth, events.TopicDevice, events.TopicJob, events.TopicBackup, events.TopicBroker}
	if r.URL.Query().Get("only") == "notice" {
		if !admin {
			http.Error(w, "browser notifications are for admins", http.StatusForbidden)
			return
		}
		topics = nil
	}
	if admin {
		topics = append(topics, events.TopicNotice)
	}
	if !h.acquireStream(user) {
		http.Error(w, "too many open event streams", http.StatusTooManyRequests)
		return
	}
	defer h.releaseStream(user)
	checker, _ := h.d.Guard.(sessionChecker)
	rc := http.NewResponseController(w)
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// The browser reconnects a dropped stream after this many milliseconds; live.js shows the
	// same delay in the "Reconnecting" banner (sseRetryMs there).
	if _, err := fmt.Fprintf(w, "retry: %d\n\n", sseRetry.Milliseconds()); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		return
	}
	ch, cancel := h.d.Hub.Subscribe(topics...)
	defer cancel()
	// The page was built from what the hub had published up to "since" (view.EventSeq). Anything
	// published after that and before this subscription is lost to this stream, and so is
	// everything of a stream outage: the browser reconnects with the same URL. Say so right away,
	// so every live region reloads itself (#160). Subscribing first leaves no gap.
	if since, err := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64); err == nil && h.d.Hub.Seq() > since {
		var buf bytes.Buffer
		writeSSE(&buf, "resync", "")
		if _, err := buf.WriteTo(w); err != nil {
			return
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
	// states is what this stream last said about each device's state. Health messages arrive with
	// every telemetry; "state" goes out only when the state really changed (the dashboard reloads on it).
	states := map[model.DeviceID]model.HealthState{}
	powers := map[model.DeviceID]string{} // relay states as this stream last said them (devstate)
	if h.d.Health != nil {
		for id, hl := range h.d.Health.All() {
			states[id] = hl.State
			powers[id] = powerSig(hl)
		}
	}
	tick := time.NewTicker(h.d.SSERecheck)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if checker != nil {
				again, err := checker.Recheck(r)
				if errors.Is(err, auth.ErrHeaderRecheck) || errors.Is(err, auth.ErrIngressRecheck) {
					if _, err := fmt.Fprintf(w, "retry: %d\n\n", sseRetryPlanned.Milliseconds()); err == nil {
						_ = rc.Flush()
					}
					return
				}
				if err != nil {
					return
				}
				admin = again.Role >= model.RoleAdmin // a demoted admin hears no more notices
			}
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if _, notice := ev.Payload.(events.Notice); notice && !admin {
				continue
			}
			var buf bytes.Buffer
			h.encodeEvent(&buf, ev, base)
			if hl, ok := ev.Payload.(model.Health); ok && !ev.Resync {
				changed := false
				if prev, seen := states[hl.DeviceID]; !seen || prev != hl.State {
					states[hl.DeviceID] = hl.State
					writeSSE(&buf, "state", fmt.Sprint(hl.DeviceID))
					changed = true
				}
				if sig := powerSig(hl); powers[hl.DeviceID] != sig {
					powers[hl.DeviceID] = sig
					changed = true
				}
				if changed {
					// the device page reloads its tiles and header, and only that device's does
					writeSSE(&buf, "devstate-"+devID(hl.DeviceID), "")
				}
			}
			if buf.Len() == 0 {
				continue
			}
			if _, err := buf.WriteTo(w); err != nil {
				return
			}
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}

func (h *handler) encodeEvent(buf *bytes.Buffer, ev events.Event, base string) {
	if ev.Resync {
		writeSSE(buf, "resync", "")
		return
	}
	switch p := ev.Payload.(type) {
	case model.Health:
		if p.State == model.HealthOffline && p.LastSeen.IsZero() && h.d.Inventory != nil {
			// the list shows a device that never answered as Unknown (shownHealth)
			if d, err := h.d.Inventory.Get(context.Background(), p.DeviceID); err == nil {
				p = shownHealth(d, p)
			}
		}
		ctx := context.Background()
		id := devID(p.DeviceID)
		cells := []struct {
			name string
			c    templ.Component
		}{
			{"health", h.statusCell(p)}, {"reach", h.reachCell(p)},
			{"uptime", h.uptimeCell(vitalsOf(p))}, {"wifi", wifiCell(vitalsOf(p))}, {"restart", restartCell(vitalsOf(p))},
			{"power", powerCellView(h.powerCellOf(base, p.DeviceID, p))},
		}
		var frag bytes.Buffer
		for _, c := range cells {
			frag.Reset()
			if err := c.c.Render(ctx, &frag); err == nil {
				writeSSE(buf, c.name+"-"+id, frag.String())
			}
		}
	case model.Device:
		writeSSE(buf, "device", "")
		writeSSE(buf, "devstate-"+devID(p.ID), "") // the device page's header and facts follow the inventory
	case model.Job:
		writeSSE(buf, "job", fmt.Sprint(p.ID))
		writeSSE(buf, fmt.Sprintf("job-%d", p.ID), "") // the batch page refreshes just this job
		writeSSE(buf, "devjob-"+devID(p.DeviceID), "") // the device page's Activity and header
	case model.Backup:
		writeSSE(buf, "backup", "")
	case events.BrokerState:
		writeSSE(buf, "broker", "")
	case events.Notice:
		// One JSON line; notify.js shows it as a desktop notification. The path gets the base path
		// here, where it is known.
		if b, err := json.Marshal(map[string]string{"id": p.ID, "name": p.Name, "result": p.Result, "title": p.Title, "text": p.Text,
			"path": noticePath(base, p.Path)}); err == nil {
			writeSSE(buf, "notice", string(b))
		}
	}
}

// noticePath is the page a notification opens: below the base path, or empty.
func noticePath(base, path string) string {
	if path == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + path
}

// powerSig is the relay states of a health as one comparable string.
func powerSig(hl model.Health) string {
	var sb strings.Builder
	for _, r := range relayStates(hl) {
		sb.WriteString(strconv.Itoa(r.N) + r.State + ";")
	}
	return sb.String()
}

// sseLineBreaks turns every line break an EventSource knows (CRLF, a lone CR, LF) into LF, and
// sseNameClean drops them from an event name.
var (
	sseLineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n")
	sseNameClean  = strings.NewReplacer("\r", "", "\n", "")
)

// writeSSE writes one event. Every line break in data (LF, CRLF or a lone CR: EventSource ends a
// line at each of them) becomes a separate data: line, and line breaks in the name are dropped, so
// no input can start a second event (GHSA-fvgh-83hf-5jr9).
func writeSSE(buf *bytes.Buffer, name, data string) {
	buf.WriteString("event: " + sseNameClean.Replace(name) + "\n")
	for line := range strings.SplitSeq(sseLineBreaks.Replace(data), "\n") {
		buf.WriteString("data: " + line + "\n")
	}
	buf.WriteString("\n")
}
