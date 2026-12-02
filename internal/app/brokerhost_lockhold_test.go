package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hellwand/tasmofleet/internal/devlock"
	"github.com/hellwand/tasmofleet/internal/model"
)

// lockHoldRig is a reader on the real device lock with the measured durations of a visit (#1441): the broker read
// takes 2.0 s and the identity read 3.2 s (the identity checks wait a fixed 1.5 s window for every reply and the
// device's own answers come on top), together more than backgroundGrace. Run it inside a synctest bubble.
type lockHoldRig struct {
	r     *brokerHostReader
	locks *devlock.Locks
	// holds are the lengths of the holds the reader's own entries kept the lock for, in the order they were taken.
	holds        []time.Duration
	identityRead bool
	// beforeEntry runs before the n-th entry (1-based) of the reader, with the lock still free.
	beforeEntry func(n int)
	entries     int
}

const (
	brokerReadTook   = 2000 * time.Millisecond
	identityReadTook = 3200 * time.Millisecond
)

func newLockHoldRig() *lockHoldRig {
	g := &lockHoldRig{locks: devlock.New()}
	guard := backupGuard(deviceGuard{locks: g.locks, jobs: fakeActiveJobs{active: map[model.DeviceID]bool{}}})
	enter := func(ctx context.Context, id model.DeviceID, owner string) (func(), error) {
		g.entries++
		if g.beforeEntry != nil {
			g.beforeEntry(g.entries)
		}
		release, err := guard(ctx, id, owner)
		if err != nil {
			return nil, err
		}
		began := time.Now()
		return func() { g.holds = append(g.holds, time.Since(began)); release() }, nil
	}
	g.r = newBrokerHostReader(nil, nil, func(ctx context.Context, _ model.DeviceID) error {
		time.Sleep(brokerReadTook)
		return nil
	}, enter, slog.New(slog.NewTextHandler(io.Discard, nil)))
	g.r.readIdentity = func(ctx context.Context, _ model.DeviceID) error {
		time.Sleep(identityReadTook)
		g.identityRead = true
		return nil
	}
	return g
}

// Why (#1441): a person's operation waits at most backgroundGrace for the background reader. The visit held one lock
// across both reads (about 5.1 s), so a bulk command that arrived early in a visit was refused ("Another operation on
// this device is running (broker read)") and the device was left out. Each read now holds the lock on its own: a hold
// longer than the grace is the bug.
func TestEachReadOfAVisitHoldsTheLockLessThanThePersonWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newLockHoldRig()
		refused, err := g.r.readLocked(t.Context(), 1, visitWhat{broker: true, identity: true})
		if err != nil || refused || !g.identityRead {
			t.Fatalf("visit = %v, %v, identity read %v; want both reads done", refused, err, g.identityRead)
		}
		if len(g.holds) != 2 {
			t.Fatalf("%d holds %v, want one for the broker read and one for the identity read", len(g.holds), g.holds)
		}
		for i, h := range g.holds {
			if h >= backgroundGrace {
				t.Errorf("hold %d lasted %v, want less than backgroundGrace (%v): a person's operation is refused after that", i+1, h, backgroundGrace)
			}
		}
	})
}

// Why (#1441): a bulk command that arrives at the start of a visit is the case that left devices out. It must get
// the device as soon as the broker read is over instead of the refusal that names the reader. Letting go between the
// reads is not enough: the reader takes the lock again in the same instant, and the person only polls every 25 ms, so
// the reader must stay off the device while a person waits for it.
func TestAPersonsOperationAtTheStartOfAVisitIsNotRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newLockHoldRig()
		person := deviceGuard{locks: g.locks, jobs: fakeActiveJobs{active: map[model.DeviceID]bool{}}}
		began := time.Now()
		done := make(chan error, 1)
		go func() {
			_, err := g.r.readLocked(t.Context(), 1, visitWhat{broker: true, identity: true})
			done <- err
		}()
		time.Sleep(100 * time.Millisecond) // the broker read holds the lock now
		release, err := person.enter(t.Context(), 1, "bulk command")
		if err != nil {
			t.Fatalf("a person's operation 100 ms into a visit was refused after %v: %v", time.Since(began), err)
		}
		if got := time.Since(began); got > brokerReadTook+100*time.Millisecond {
			t.Errorf("the person got the device after %v, want right after the broker read (%v)", got, brokerReadTook)
		}
		release()
		if err := <-done; !errors.Is(err, errBrokerBusy) {
			t.Fatalf("visit = %v, want busy: the identity read stays off the device a person waited for", err)
		}
		if g.identityRead {
			t.Error("the identity was read although a person waited for the device")
		}
	})
}

// Why (#1441): the lock is free between the two reads, so a person's operation can take it there. The identity read
// must then not run under their operation (it would be a second writer on the device): the visit ends busy, nothing
// of the identity is read or scheduled (it is asked again at the next tick), and the broker read that was done stays
// scheduled. Nothing from the broker read is needed by the identity read: it reads the device from the store.
func TestAPersonsOperationInTheGapBetweenTheReadsKeepsTheIdentityReadOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newLockHoldRig()
		var person func()
		g.beforeEntry = func(n int) {
			if n == 2 { // the broker read has let go; the person's operation takes the device first
				rel, _, ok := g.locks.TryAcquire(1, "console")
				if !ok {
					t.Error("the lock was not free between the reads")
					return
				}
				person = rel
			}
		}
		refused, err := g.r.readLocked(t.Context(), 1, visitWhat{broker: true, identity: true})
		if person == nil {
			t.Fatal("the person's operation never got the device")
		}
		defer person()
		if refused || !errors.Is(err, errBrokerBusy) {
			t.Fatalf("visit = %v, %v; want busy", refused, err)
		}
		if g.identityRead {
			t.Error("the identity was read while a person's operation held the device")
		}
		if _, ok := g.r.next[1]; !ok {
			t.Error("the broker read that was done is not scheduled")
		}
		if _, ok := g.r.identityNext[1]; ok {
			t.Error("the identity read was scheduled although it did not run")
		}
	})
}

// Why (#1441): when a person takes the device in the gap between the two reads, the visit ends busy after the broker
// read went out. The pending restart must then ask only for the rest (identity and data) at the next tick: with the
// broker read kept in the entry, every tick under contention sent Status 6 again until the entry ran out.
func TestOneBrokerReadPerRestartWhenAPersonTakesTheGap(t *testing.T) {
	g := newBrokerRig(1)
	g.r.next[1] = g.clock.Add(time.Hour) // the periodic read is not due: only the restart asks
	identityReads := 0
	g.r.readIdentity = func(context.Context, model.DeviceID) error { identityReads++; return nil }
	read := g.r.read
	g.r.read = func(ctx context.Context, id model.DeviceID) error {
		err := read(ctx, id)
		g.busy[id] = true // a person's operation arrives while the broker read runs and holds the device after it
		return err
	}
	g.r.wantRestart(1)
	g.advance(brokerHostSettle)
	g.r.pass(t.Context())
	if got := g.take(); !slices.Equal(got, []model.DeviceID{1}) || identityReads != 0 {
		t.Fatalf("first pass: broker reads %v, identity reads %d; want one broker read and no identity read while the person has the device", got, identityReads)
	}
	g.busy[1] = false // the person is done
	g.advance(time.Second)
	g.r.pass(t.Context())
	if got := g.take(); len(got) != 0 || identityReads != 1 {
		t.Fatalf("second pass: broker reads %v, identity reads %d; want no second broker read and the identity read", got, identityReads)
	}
}
