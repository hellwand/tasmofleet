// Package devlock is the per-device operation lock. A restore, an OTA job, a
// settings write or a console command each change the device and may reboot
// it; two of them at the same moment corrupt the result of both. Every such
// writer takes the device's lock for the duration of its operation and gives
// up (never queues) when somebody else holds it.
package devlock

import (
	"errors"
	"sync"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Locks is a set of per-device locks. The zero value is not usable; use New.
type Locks struct {
	mu      sync.Mutex
	held    map[model.DeviceID]string
	waiting map[model.DeviceID]int
}

// New returns an empty lock set.
func New() *Locks {
	return &Locks{held: map[model.DeviceID]string{}, waiting: map[model.DeviceID]int{}}
}

// TryAcquire takes the lock of a device for owner (a short word such as
// "restore", shown to the user who is refused). It returns the release
// function, or ok=false and the current holder. Release is idempotent.
func (l *Locks) TryAcquire(id model.DeviceID, owner string) (release func(), holder string, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if h, busy := l.held[id]; busy {
		return nil, h, false
	}
	l.held[id] = owner
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			delete(l.held, id)
			l.mu.Unlock()
		})
	}, "", true
}

// Wait records that somebody waits for the lock of a device (a person's operation that is allowed to wait for the
// background read) until the returned done is called. Done is idempotent. It does not queue: the waiter still
// takes the lock with TryAcquire; Waiting only lets background work see it and stay off the lock in between.
func (l *Locks) Wait(id model.DeviceID) (done func()) {
	l.mu.Lock()
	l.waiting[id]++
	l.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			if l.waiting[id]--; l.waiting[id] <= 0 {
				delete(l.waiting, id)
			}
			l.mu.Unlock()
		})
	}
}

// Waiting says whether somebody has called Wait for the device and not yet done.
func (l *Locks) Waiting(id model.DeviceID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.waiting[id] > 0
}

// ErrBusy is matched (errors.Is) by every BusyError.
var ErrBusy = errors.New("another operation on this device is running")

// BusyError says which operation holds the device.
type BusyError struct{ Holder string }

func (e BusyError) Error() string { return ErrBusy.Error() + " (" + e.Holder + ")" }

// Is makes errors.Is(err, ErrBusy) true.
func (e BusyError) Is(target error) bool { return target == ErrBusy }
