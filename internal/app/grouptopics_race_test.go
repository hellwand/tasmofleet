package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/simulator"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

// forgetDuringRead answers the bare GroupTopic with the list the device had when it answered, and marks the list
// unread before the answer comes back: TasmoFleet's own GroupTopic<n> write (holdingCmd) or a restore upload ran
// between the device's answer and the store write.
type forgetDuringRead struct {
	tasmota.Client
	st     *store.SQLite
	id     model.DeviceID
	answer string
}

func (f forgetDuringRead) Command(ctx context.Context, t tasmota.Target, c string) (json.RawMessage, error) {
	if c != groupTopicRead {
		return f.Client.Command(ctx, t, c)
	}
	if err := f.st.ForgetGroupTopics(ctx, f.id); err != nil {
		return nil, err
	}
	return json.RawMessage(f.answer), nil
}

const oldGroupTopics = `{"GroupTopic1":"tasmotas","GroupTopic2":"","GroupTopic3":"","GroupTopic4":""}`

// Why (#1005, security review "toctou-fail-open"): a group topic list the device answered before TasmoFleet changed it
// is old. If the reader stored it after the change was marked (ForgetGroupTopics), with a stamp of the store write, the
// old list would count as known, and another device's MQTT writes would also run on this one (the new GroupTopic2 is
// that device's topic). A list read before the mark must leave the group topics unread; the next read stores them.
func TestAGroupTopicListReadBeforeTheMarkStaysUnread(t *testing.T) {
	st := newTestStore(t)
	id, err := st.CreateDevice(t.Context(), model.Device{Name: "lamp", Address: "192.0.2.10", MAC: "aa:bb:cc:00:00:01", Topic: "lamp"})
	if err != nil {
		t.Fatal(err)
	}
	c := forgetDuringRead{Client: &gtClient{}, st: st, id: id, answer: oldGroupTopics}
	r := newGroupTopicReader(st.ListDevices, online, c, st, slog.New(slog.DiscardHandler))
	r.tick(t.Context())
	d, err := st.GetDevice(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !groupTopicStale(d) {
		t.Fatalf("a list read before the mark is stored as known (read at %v)", d.MoreGroupTopicsReadAt)
	}
	// a read that starts after the mark is a valid read
	r.client, r.tried = &gtClient{}, map[model.DeviceID]groupTry{}
	r.tick(t.Context())
	if d, _ = st.GetDevice(t.Context(), id); groupTopicStale(d) {
		t.Fatal("a read after the mark must store the group topics as known")
	}
}

// Why: the same race for the probe, which reads the bare GroupTopic too and stores the list with its OtaUrl.
func TestAProbeGroupTopicListReadBeforeTheMarkStaysUnread(t *testing.T) {
	p, st, id, _ := factsSetup(t, simulator.DeviceSpec{Name: "plug", Profile: simulator.ProfileESP8266_1M})
	p.Client = forgetDuringRead{Client: p.Client, st: st, id: id, answer: oldGroupTopics}
	if err := p.Refresh(t.Context(), id, ""); err != nil {
		t.Fatal(err)
	}
	d, err := st.GetDevice(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !groupTopicStale(d) {
		t.Fatalf("a list the probe read before the mark is stored as known (read at %v)", d.MoreGroupTopicsReadAt)
	}
}

// Why (#1005, review): the restore reads the list itself before its verifying backup. When the store refuses that
// read (the list was marked unread while it was in flight), the list stays unread and holds the backup over MQTT back;
// the read must report that, or the restore says nothing and the backup is held back without a reason in the log.
func TestTheRestoresReadReportsAListTheStoreRefused(t *testing.T) {
	st, id := storeWithKnownGroupTopics(t)
	d, _ := st.GetDevice(t.Context(), id)
	a := &runtime{svc: &Services{Client: forgetDuringRead{Client: &gtClient{}, st: st, id: id, answer: oldGroupTopics}, Store: st},
		log: slog.New(slog.DiscardHandler)}
	if err := a.readGroupTopics(t.Context(), d); err == nil {
		t.Fatal("the read reports success, but the store kept nothing")
	}
	if d, _ = st.GetDevice(t.Context(), id); !groupTopicStale(d) {
		t.Fatal("a list read before the mark must stay unread")
	}
}

// changeDuringRead answers the bare GroupTopic after running change on the store: a write that lands between the
// device's answer and the store write.
type changeDuringRead struct {
	tasmota.Client
	change func(context.Context) error
}

func (c changeDuringRead) Command(ctx context.Context, t tasmota.Target, cmd string) (json.RawMessage, error) {
	if cmd != groupTopicRead {
		return c.Client.Command(ctx, t, cmd)
	}
	if err := c.change(ctx); err != nil {
		return nil, err
	}
	return c.Client.Command(ctx, t, cmd)
}

// hostnameRestoreRig is a device stored by hostname (as a user adds it) whose group topics a restore has just marked
// unread; the restore itself holds the device as it resolved it, with the IP it reached.
func hostnameRestoreRig(t *testing.T) (st *store.SQLite, id model.DeviceID, dev model.Device) {
	t.Helper()
	st = newTestStore(t)
	id, err := st.CreateDevice(t.Context(), model.Device{Name: "lamp", Address: "lamp.home.internal", MAC: "aa:bb:cc:00:00:01", Topic: "lamp"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ForgetGroupTopics(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	dev, err = st.GetDevice(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	dev.Address = "192.0.2.77"
	return st, id, dev
}

// Why (#1700, found on a real device): a device stored by hostname never has the restore's IP as its stored address, so
// guarding the store write with the dialled address always conflicted. The restore then logged "group topics not read"
// and its verifying backup over MQTT waited for the background reader, although the read had worked. The guard must name
// the stored row; the restore without an HTTP address (MQTT only, dev.Address "") hits the same case.
func TestTheRestoresReadStoresTheListOfADeviceStoredByHostname(t *testing.T) {
	for _, dialled := range []string{"192.0.2.77", ""} {
		st, id, dev := hostnameRestoreRig(t)
		dev.Address = dialled
		a := &runtime{svc: &Services{Client: &gtClient{}, Store: st}, log: slog.New(slog.DiscardHandler)}
		if err := a.readGroupTopics(t.Context(), dev); err != nil {
			t.Fatalf("dialled %q: the read of a device stored by hostname was refused: %v", dialled, err)
		}
		if d, _ := st.GetDevice(t.Context(), id); groupTopicStale(d) {
			t.Fatalf("dialled %q: the list was read but is still unread (read at %v)", dialled, d.MoreGroupTopicsReadAt)
		}
	}
}

// Why (#1700): guarding with the stored row must not loosen the guard. A device that moved while the read was in flight
// answered from where it was, so its answer is not stored. The guard comes from the row as it was before the read: one
// taken after the command would match the new address and store the old answer.
func TestTheRestoresReadStoresNothingWhenTheAddressChangedDuringIt(t *testing.T) {
	st, id, dev := hostnameRestoreRig(t)
	moved := func(ctx context.Context) error {
		cur, err := st.GetDevice(ctx, id)
		if err != nil {
			return err
		}
		cur.Address = "other.home.internal"
		return st.UpdateDevice(ctx, cur)
	}
	a := &runtime{svc: &Services{Client: changeDuringRead{Client: &gtClient{}, change: moved}, Store: st}, log: slog.New(slog.DiscardHandler)}
	if err := a.readGroupTopics(t.Context(), dev); err == nil {
		t.Fatal("the read reports success, but the device moved while it was in flight")
	}
	if d, _ := st.GetDevice(t.Context(), id); !groupTopicStale(d) {
		t.Fatal("an answer from a device that moved must stay unread")
	}
}

// Why (#1700): the MAC of the guard is the one the restore confirmed on the device (dev), not the stored one. If the
// stored row has another MAC (the address was rebound to another device), the answer came from a different device and
// must not be stored on this one, even though the row's address now matches.
func TestTheRestoresReadStoresNothingWhenTheStoredMACIsAnother(t *testing.T) {
	st, id, dev := hostnameRestoreRig(t)
	dev.MAC = "aa:bb:cc:00:00:02"
	a := &runtime{svc: &Services{Client: &gtClient{}, Store: st}, log: slog.New(slog.DiscardHandler)}
	if err := a.readGroupTopics(t.Context(), dev); err == nil {
		t.Fatal("the read reports success, but the stored device has another MAC")
	}
	if d, _ := st.GetDevice(t.Context(), id); !groupTopicStale(d) {
		t.Fatal("an answer from another device must stay unread")
	}
}

// Why (#1700): the topic of the guard is the one the restore holds (dev), not the stored one. A re-topiced row may now
// belong to another device's topic, so a list read from the topic the restore addressed must not be stored under it: it
// could open the MQTT write gate for a device that never answered.
func TestTheRestoresReadStoresNothingWhenTheTopicChanged(t *testing.T) {
	st, id, dev := hostnameRestoreRig(t)
	cur, err := st.GetDevice(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	cur.Topic = "lamp2"
	if err := st.UpdateDevice(t.Context(), cur); err != nil {
		t.Fatal(err)
	}
	a := &runtime{svc: &Services{Client: &gtClient{}, Store: st}, log: slog.New(slog.DiscardHandler)}
	if err := a.readGroupTopics(t.Context(), dev); err == nil {
		t.Fatal("the read reports success, but the stored device has another topic")
	}
	if d, _ := st.GetDevice(t.Context(), id); !groupTopicStale(d) {
		t.Fatal("an answer for another topic must stay unread")
	}
}
