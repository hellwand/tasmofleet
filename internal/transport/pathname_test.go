package transport

import "testing"

// pathName feeds the ErrRouteChanged text, which reaches logs. It must stay a fixed word per route, never
// built from its argument, so no value from the request context can flow into a log line (#1418).
func TestPathNameIsConstantPerRoute(t *testing.T) {
	for p, want := range map[Path]string{
		MQTT:         "MQTT",
		HTTP:         "HTTP",
		None:         "no transport",
		DownloadHTTP: "no transport",
		PushMQTT:     "no transport",
		Path(""):     "no transport",
		Path("x y"):  "no transport",
	} {
		if got := pathName(p); got != want {
			t.Errorf("pathName(%q) = %q, want %q", p, got, want)
		}
	}
}
