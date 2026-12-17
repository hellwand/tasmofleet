package discovery

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

// The binding of an answer to the stored device its question was about (security check H1 of #1398).

// Why: an answer covers what its question depended on and nothing else. Every field of a device is sorted here by hand,
// so a new one fails the test until somebody decided whether a move may ignore it. Not bound is what no question names,
// nothing is sent by it and no check reads, and much of it changes by itself (an identity read between question and
// answer must not ask again). MQTTPassword goes to no address by a move.
func TestTheRecordCoversWhatAMoveDependsOn(t *testing.T) {
	bound := strings.Fields("ID Name Address Port MAC MACs Topic FullTopic HTTPUser HTTPPassword")
	free := strings.Fields(`Tags Notes MQTTPassword MQTTPasswordMode MQTTPasswordBadAt MQTTPasswordSource MQTTPasswordSetAt MQTTPasswordOKAt
		FWReach OTAExcluded MQTT MQTTHost MQTTPort Identity Net OTAURL OTAURLReadAt GroupTopic GroupTopicReadAt MoreGroupTopics
		MoreGroupTopicsReadAt MoreGroupTopicsGen RelayNames DeviceName KeptDeviceName BuildMemory CreatedAt UpdatedAt Environment LocationID`)
	want := map[string]bool{}
	for _, f := range bound {
		want[f] = true
	}
	for _, f := range free {
		want[f] = false
	}
	m := newEnv(t, "172.31.0.0/16", nil).mgr
	typ := reflect.TypeFor[model.Device]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		covers, known := want[f.Name]
		if !known {
			t.Errorf("the new field %s: decide whether the answer to the question about a move may ignore it", f.Name)
			continue
		}
		var d model.Device
		setNonZero(t, reflect.ValueOf(&d).Elem().Field(i))
		if changed := m.recordOf(d) != m.recordOf(model.Device{}); changed != covers {
			t.Errorf("%s: the record changes = %v, want %v", f.Name, changed, covers)
		}
	}
}

// setNonZero gives v (a field of model.Device) some other value.
func setNonZero(t *testing.T, v reflect.Value) {
	t.Helper()
	switch {
	case v.CanInt():
		v.SetInt(7)
	case v.CanUint():
		v.SetUint(7)
	case v.Kind() == reflect.String:
		v.SetString("x")
	case v.Kind() == reflect.Bool:
		v.SetBool(true)
	case v.Kind() == reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		setNonZero(t, v.Index(0))
	case v.Type() == reflect.TypeFor[time.Time]():
		v.Set(reflect.ValueOf(time.Unix(7, 0)))
	case v.Kind() == reflect.Struct:
		setNonZero(t, v.Field(0))
	default:
		t.Fatalf("a field of kind %s: teach the test", v.Kind())
	}
}

// Why: two different devices must not share a record because their fields read the same when put one after the other,
// and one device must not have two because the store lists its MACs in another order.
func TestTheRecordIsOneToOne(t *testing.T) {
	m := newEnv(t, "172.31.0.0/16", nil).mgr
	if m.recordOf(model.Device{HTTPUser: "ab", HTTPPassword: "c"}) == m.recordOf(model.Device{HTTPUser: "a", HTTPPassword: "bc"}) {
		t.Error("user and password run into each other")
	}
	if m.recordOf(model.Device{Topic: "a|1:b"}) == m.recordOf(model.Device{Topic: "a", FullTopic: "b"}) {
		t.Error("a separator in a field reads like the end of it")
	}
	if m.recordOf(model.Device{Topic: "a|b"}) == m.recordOf(model.Device{Topic: "a", FullTopic: "b|"}) {
		t.Error("the separator alone does not tell two fields apart")
	}
	macs := []string{moveEthMAC, moveMAC}
	if m.recordOf(model.Device{MACs: macs}) != m.recordOf(model.Device{MACs: []string{moveMAC, moveEthMAC}}) || macs[0] != moveEthMAC {
		t.Error("the order of the MACs counts, or the caller's slice was sorted")
	}
}

// Why: the record covers the web password and leaves the package. A key that is the same in every process would make
// it a hash anyone can test guesses against, and would let a question outlive the process that asked it.
func TestTheRecordIsKeyedPerProcess(t *testing.T) {
	d := model.Device{Name: "lamp", HTTPPassword: "secret"}
	a, b := newEnv(t, "172.31.0.0/16", nil).mgr, newEnv(t, "172.31.0.0/16", nil).mgr
	if a.recordOf(d) == b.recordOf(d) {
		t.Error("two processes give the same record")
	}
	if first, second := a.recordOf(d), a.recordOf(d); first != second {
		t.Error("one process gives two records for one device")
	}
}

// Why (security check H1): the answer to a question about a stored device counts for that device in that process, and
// for nothing else that can stand in the token's place: a forged record, part of one, none, or the one of before a
// restart. All of them ask again. The record itself confirms nothing.
func TestAnAnswerCountsOnlyForTheRecordItsQuestionWasAbout(t *testing.T) {
	for _, password := range []string{"", "secret"} {
		for _, proven := range []bool{true, false} {
			t.Run(fmt.Sprintf("password %v, proven over MQTT %v", password != "", proven), func(t *testing.T) {
				mq := &mqttAnswers{err: errors.New("nothing heard")}
				if proven {
					mq = &mqttAnswers{answer: proof(moveNew)}
				}
				e, id, p := moveEnv(t, password, mq)
				e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
				confirm := func(ctx context.Context) context.Context {
					if password != "" {
						return inventory.WithUnverifiedMoveConfirmed(ctx, moveTarget)
					}
					return moveConfirmed(t, ctx, moveTarget)
				}
				asks := func(name string, ctx context.Context) string {
					t.Helper()
					_, err := e.mgr.AcceptVersion(ctx, "admin", p.ID, p.Version)
					var q *UnprovenMoveError
					if !errors.As(err, &q) || e.address(t, id) != "172.31.13.31" {
						t.Fatalf("%s: err = %v, at %s, want the question again", name, err, e.address(t, id))
					}
					return q.Record
				}
				record := asks("first", bg)
				for name, r := range map[string]string{"forged": strings.Repeat("0", 64), "shortened": record[:63], "a prefix": record[:8], "longer": record + "0", "empty": ""} {
					asks(name, confirm(WithRecordShown(bg, r)))
				}
				asks("the record without a confirmation", WithRecordShown(bg, record))
				restarted, err := New(e.mgr.o)
				if err != nil {
					t.Fatal(err)
				}
				before := e.mgr
				e.mgr = restarted
				asks("after a restart", confirm(WithRecordShown(bg, record)))
				e.mgr = before
				if _, err := e.mgr.AcceptVersion(confirm(WithRecordShown(bg, record)), "admin", p.ID, p.Version); err != nil || e.address(t, id) != moveNew {
					t.Errorf("its own record: err %v, at %s", err, e.address(t, id))
				}
			})
		}
	}
}

// Why (security check H1, proof 2): the older address can be announced again after the proven move, with the same
// content and, as numbers are reused, under the same number. The answer to the question of before then fits proposal and
// version, and the stored device it was about is what is left to tell them apart.
func TestAnAnswerOfBeforeAProvenMoveAsksAgainAboutTheSameProposal(t *testing.T) {
	for _, proven := range []bool{true, false} {
		mq := &mqttAnswers{err: errors.New("nothing heard")}
		if proven {
			mq = &mqttAnswers{answer: proof(moveNew)}
		}
		e, id, p := moveEnv(t, "", mq)
		e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
		_, err := e.mgr.AcceptVersion(bg, "admin", p.ID, p.Version)
		var q *UnprovenMoveError
		if !errors.As(err, &q) {
			t.Fatalf("err = %v", err)
		}
		e.ver.macs["172.31.13.50"] = moveMAC
		clear(e.mgr.last) // each sighting is more than minMessageGap later
		e.mgr.handleMessage(bg, discoveryMsg("02005ED22C14", "172.31.13.50", "lamp"))
		clear(e.mgr.last)
		e.mgr.handleMessage(bg, discoveryMsg("02005ED22C14", moveNew, "lamp"))
		again := mustProposals(t, e)
		if e.address(t, id) != "172.31.13.50" || len(again) != 1 || again[0].ID != p.ID || again[0].Version != p.Version {
			t.Fatalf("at %s, proposals %+v: not the case this test is about", e.address(t, id), again)
		}
		_, err = e.mgr.AcceptVersion(moveConfirmed(t, WithRecordShown(bg, q.Record), moveTarget), "admin", p.ID, p.Version)
		var second *UnprovenMoveError
		if !errors.As(err, &second) || e.address(t, id) != "172.31.13.50" {
			t.Errorf("err = %v, at %s, want the question again", err, e.address(t, id))
		}
	}
}
