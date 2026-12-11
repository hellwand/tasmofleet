package web

import (
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/secretbox"
	"github.com/hellwand/tasmofleet/internal/store"
)

// Why (#502): the edit form changes name, address, port, credentials, tags and notes, nothing
// else. The record it saves is built from the one read when the request started; in the meantime
// background writers may have recorded what the form does not show: onMQTTSeen sets the MQTT
// capability (once per device and run, so a lost flag stays lost until a restart), discovery learns
// the topic. Saving the old copy of those fields would put them back, so the save is a
// compare-and-set and, when the record changed, applies the form to the fresh record.
func TestEditKeepsWhatABackgroundWriterRecordedAfterTheFormWasRead(t *testing.T) {
	e := setup(t)
	e.inv.afterGet = func() { // the request has read the device; now the background writes
		d := e.inv.devs[1]
		d.MQTT, d.Topic = model.MQTTOurs, "kitchen-light"
		e.inv.devs[1] = d
	}
	resp, body := e.do(t, "POST", "/devices/1", "admin", url.Values{"csrf": {"tok"}, "name": {"kitchen"}, "address": {"10.0.0.1"}, "notes": {"typed by the admin"}})
	if resp.StatusCode != 303 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	d := e.inv.devs[1]
	if d.Notes != "typed by the admin" {
		t.Fatalf("the admin's edit was not saved: %+v", d)
	}
	if d.MQTT != model.MQTTOurs || d.Topic != "kitchen-light" {
		t.Fatalf("the edit put back what a background writer recorded meanwhile: MQTT %q, topic %q", d.MQTT, d.Topic)
	}
	if d.HTTPPassword != "s3cret-pw" {
		t.Fatalf("the stored password did not survive: %q", d.HTTPPassword)
	}
}

// The form is applied again onto the fresh record, so what the admin typed wins over a concurrent
// change of the same field, and what they did not touch comes from the fresh record.
func TestEditAppliesTheFormToTheFreshRecordAfterAConflict(t *testing.T) {
	e := setup(t)
	e.inv.afterGet = func() {
		d := e.inv.devs[1]
		d.Notes, d.Tags = "changed elsewhere", []string{"hall"}
		e.inv.devs[1] = d
	}
	resp, body := e.do(t, "POST", "/devices/1", "admin", url.Values{"csrf": {"tok"}, "name": {"kitchen"}, "address": {"10.0.0.1"}, "notes": {"typed by the admin"}, "tags": {"kitchen, light"}})
	if resp.StatusCode != 303 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if d := e.inv.devs[1]; d.Notes != "typed by the admin" || strings.Join(d.Tags, ",") != "kitchen,light" {
		t.Fatalf("what the admin typed must win: %+v", d)
	}
}

// A device that keeps changing under the save ends in an answer, not in a loop or a silent
// overwrite: nothing is written and the person is told to save again.
func TestEditGivesUpWhenTheDeviceKeepsChanging(t *testing.T) {
	e := setup(t)
	n := 0
	e.inv.beforeUpdateIf = func() {
		n++
		d := e.inv.devs[1]
		d.Notes = fmt.Sprintf("background write %d", n)
		e.inv.devs[1] = d
	}
	resp, body := e.do(t, "POST", "/devices/1", "admin", url.Values{"csrf": {"tok"}, "name": {"kitchen"}, "address": {"10.0.0.1"}, "notes": {"typed by the admin"}})
	if resp.StatusCode != 422 || !strings.Contains(body, "changed while you were saving") {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(body, "inventory:") {
		t.Fatalf("the Go error reached the page: %s", body)
	}
	if n != editTries || e.inv.devs[1].Notes == "typed by the admin" {
		t.Fatalf("%d tries (want %d), stored notes %q", n, editTries, e.inv.devs[1].Notes)
	}
}

// envEdit is the edit page on the real inventory and store, with one device "porch" (as editPost posts it) set
// to environment. The rule lives in the inventory, so the page is tested against the real one.
func envEdit(t *testing.T, environment model.Environment) (*env, *inventory.Manager, model.DeviceID) {
	t.Helper()
	dir := t.TempDir()
	box, err := secretbox.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "tasmofleet.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	aud := &fakeAudit{}
	inv, err := inventory.New(inventory.Options{Store: st, Audit: aud, Networks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}})
	if err != nil {
		t.Fatal(err)
	}
	id, err := inv.Create(t.Context(), "seed", model.Device{Name: "porch", Address: "10.0.0.7", Environment: environment})
	if err != nil {
		t.Fatal(err)
	}
	return setupWith(t, func(d *Deps) { d.Inventory, d.Recorder, d.Audit = inv, aud, aud }), inv, id
}

// Why (#1335): the Edit page is where an admin marks a device as development or lab. What they pick must be what is
// stored; a post without the field (an older form, a script that posts only the fields it knows) must keep the
// device's environment rather than put it back into production; and a forged value must save nothing at all and
// point at the field.
func TestEditSavesTheEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stored model.Environment
		form   url.Values
		status int
		want   model.Environment
	}{
		{"lab picked", model.EnvProduction, url.Values{"environment": {"lab"}}, 303, model.EnvLab},
		{"development picked", model.EnvLab, url.Values{"environment": {"development"}}, 303, model.EnvDevelopment},
		{"no field keeps lab", model.EnvLab, url.Values{"notes": {"by the door"}}, 303, model.EnvLab},
		{"forged value", model.EnvLab, url.Values{"environment": {"staging"}, "notes": {"by the door"}}, 422, model.EnvLab},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, inv, id := envEdit(t, tc.stored)
			res, body := e.do(t, "POST", "/devices/"+strconv.FormatInt(int64(id), 10), "admin", editPost(tc.form))
			if res.StatusCode != tc.status {
				t.Fatalf("status %d, want %d: %s", res.StatusCode, tc.status, body)
			}
			got, err := inv.Get(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if got.Environment != tc.want {
				t.Fatalf("stored environment %q, want %q", got.Environment, tc.want)
			}
			if tc.status != 422 {
				return
			}
			if got.Notes != "" {
				t.Fatalf("the refused save stored the notes %q", got.Notes)
			}
			if !regexp.MustCompile(`<select name="environment"[^>]*aria-invalid="true"`).MatchString(body) || !strings.Contains(body, "Choose Production, Development or Lab.") {
				t.Fatalf("the refusal does not point at the Environment field: %s", body)
			}
		})
	}
}

// Why (#1335): the Edit page must show the environment the device has, or a save without a look would move it.
func TestEditPageShowsTheStoredEnvironment(t *testing.T) {
	e, _, id := envEdit(t, model.EnvDevelopment)
	_, body := e.do(t, "GET", "/devices/"+strconv.FormatInt(int64(id), 10)+"/edit", "admin", nil)
	for _, want := range []string{`<select name="environment"`, `<option value="development" selected>Development</option>`, `<option value="production">Production</option>`, `<option value="lab">Lab</option>`} {
		if !strings.Contains(body, want) {
			t.Fatalf("edit page lacks %s", want)
		}
	}
}
