package gojaeventloop

import (
	"errors"
	"math"
	"sync"
	"time"

	goeventloop "github.com/joeycumines/go-eventloop"
	"github.com/joeycumines/goja"
)

// timerBackendWake is one publication generation of Node's process-wide
// native timer. JavaScript owns all timer lists and ordering; this value owns
// only the one core control timer that wakes that JavaScript authority.
type timerBackendWake struct {
	deadline  time.Time
	ready     chan struct{}
	id        goeventloop.TimerID
	readyOnce sync.Once
	refed     bool
	fired     bool
	dead      bool
}

func newTimerBackendWake(deadline time.Time, refed bool) *timerBackendWake {
	return &timerBackendWake{
		deadline: deadline,
		ready:    make(chan struct{}),
		refed:    refed,
	}
}

func (w *timerBackendWake) release() {
	if w != nil {
		w.readyOnce.Do(func() { close(w.ready) })
	}
}

func (w *timerBackendWake) wait() {
	if w != nil {
		<-w.ready
	}
}

// timerBackendTestHooks expose publication linearization points and the timer
// clock seam. Hooks run without timersMu held and must return normally.
type timerBackendTestHooks struct {
	afterSuccessorReservation func()
	afterNativeSchedule       func()
	afterSuccessorPublication func()
	beforeWakeLock            func()
	afterWakeReservation      func()
	afterAbortRemoval         func()
	afterCleanupRegistration  func()
	performanceNow            func() float64
	scheduleControlTimer      func(delay time.Duration, refed bool, fn func()) (goeventloop.TimerID, error)
}

type timerBackendReservation struct {
	wake        *timerBackendWake
	predecessor *timerBackendWake
}

func (a *Adapter) timerPerformanceNow() float64 {
	if hooks := a.timerBackendHooks; hooks != nil && hooks.performanceNow != nil {
		return hooks.performanceNow()
	}
	if a.timerClockOrigin.IsZero() {
		return float64(time.Now().UnixNano()) / float64(time.Millisecond)
	}
	return float64(time.Since(a.timerClockOrigin)) / float64(time.Millisecond)
}

func (a *Adapter) timerBackendNow() float64 {
	return math.Trunc(a.timerPerformanceNow())
}

func timerBackendDuration(msecs float64) time.Duration {
	if math.IsNaN(msecs) || msecs <= 0 {
		return 0
	}
	maxMillis := float64(math.MaxInt64) / float64(time.Millisecond)
	if math.IsInf(msecs, 1) || msecs >= maxMillis {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(math.Trunc(msecs)) * time.Millisecond
}

// setTimerBackendRef mirrors the native handle's reference bit. JavaScript
// toggles it on reference-count zero transitions; a completed timer pass sets
// it from the sign of the returned expiry.
func (a *Adapter) setTimerBackendRef(refed bool) {
	if a == nil {
		return
	}
	a.timersMu.Lock()
	if a.exiting.Load() {
		a.timersMu.Unlock()
		return
	}
	a.timeoutBackendRefed = refed
	wake := a.timerBackendWake
	a.timersMu.Unlock()
	a.syncTimerBackendRefReported(wake)
}

func (a *Adapter) syncTimerBackendRefReported(wake *timerBackendWake) {
	if err := a.syncTimerBackendRef(wake); err != nil && !timerBackendBenign(err) {
		a.reportHostCallbackError("timer.ref", err)
	}
}

func (a *Adapter) syncTimerBackendRef(wake *timerBackendWake) error {
	if a == nil || a.loop == nil || wake == nil {
		return nil
	}
	for {
		a.timersMu.Lock()
		id := wake.id
		desired := a.timeoutBackendRefed
		current := a.timerBackendWake == wake && id != 0 && !a.exiting.Load()
		actual := wake.refed
		a.timersMu.Unlock()
		if !current || actual == desired {
			return nil
		}

		var err error
		if desired {
			err = a.loop.RefTimer(id)
		} else {
			err = a.loop.UnrefTimer(id)
		}
		if err != nil {
			return err
		}

		a.timersMu.Lock()
		if a.timerBackendWake == wake && wake.id == id && !a.exiting.Load() {
			wake.refed = desired
		}
		a.timersMu.Unlock()
	}
}

func (a *Adapter) reserveTimerBackend(delay time.Duration) timerBackendReservation {
	if a == nil {
		return timerBackendReservation{}
	}
	deadline := time.Now().Add(delay)
	a.timersMu.Lock()
	defer a.timersMu.Unlock()
	if a.exiting.Load() {
		return timerBackendReservation{}
	}
	// JavaScript timer lists select the deadline. Each native scheduling
	// request replaces the carrier, even when reentrant expiry conversion
	// has installed an earlier wake in the meantime.
	predecessor := a.timerBackendWake
	wake := newTimerBackendWake(deadline, a.timeoutBackendRefed)
	a.timerBackendWake = wake
	return timerBackendReservation{wake: wake, predecessor: predecessor}
}

// scheduleTimerBackend implements binding.scheduleTimer. It never stores a
// per-timeout core ID: every JavaScript timer list shares this one carrier.
func (a *Adapter) scheduleTimerBackend(msecs float64) error {
	return a.publishTimerBackend(a.reserveTimerBackend(timerBackendDuration(msecs)))
}

func (a *Adapter) publishTimerBackend(reservation timerBackendReservation) error {
	wake := reservation.wake
	if a == nil || a.loop == nil || wake == nil {
		return nil
	}
	if hooks := a.timerBackendHooks; hooks != nil && hooks.afterSuccessorReservation != nil {
		hooks.afterSuccessorReservation()
	}

	delay := max(time.Until(wake.deadline), 0)
	callback := func() {
		wake.wait()
		a.runTimerBackendWake(wake)
	}
	var (
		id  goeventloop.TimerID
		err error
	)
	if hooks := a.timerBackendHooks; hooks != nil && hooks.scheduleControlTimer != nil {
		id, err = hooks.scheduleControlTimer(delay, wake.refed, callback)
	} else if wake.refed {
		id, err = a.loop.ScheduleControlTimer(delay, callback)
	} else {
		id, err = a.loop.ScheduleControlTimerUnrefed(delay, callback)
	}
	if err != nil {
		wake.release()
		var restored *timerBackendWake
		a.timersMu.Lock()
		wake.dead = true
		if a.timerBackendWake == wake {
			if a.exiting.Load() || reservation.predecessor == nil || reservation.predecessor.fired || reservation.predecessor.dead {
				a.timerBackendWake = nil
			} else {
				a.timerBackendWake = reservation.predecessor
				restored = reservation.predecessor
			}
		}
		a.timersMu.Unlock()
		if restored != nil {
			a.syncTimerBackendRefReported(restored)
		}
		return err
	}
	if hooks := a.timerBackendHooks; hooks != nil && hooks.afterNativeSchedule != nil {
		hooks.afterNativeSchedule()
	}

	a.timersMu.Lock()
	exiting := a.exiting.Load()
	published := !exiting && a.timerBackendWake == wake
	var predecessorID goeventloop.TimerID
	if published {
		wake.id = id
		if reservation.predecessor != nil {
			reservation.predecessor.dead = true
			predecessorID = reservation.predecessor.id
		}
	} else {
		wake.dead = true
	}
	a.timersMu.Unlock()
	wake.release()
	if !published {
		_ = a.loop.CancelTimer(id)
		if exiting {
			return goeventloop.ErrLoopTerminated
		}
		return nil
	}

	a.syncTimerBackendRefReported(wake)
	if hooks := a.timerBackendHooks; hooks != nil && hooks.afterSuccessorPublication != nil {
		hooks.afterSuccessorPublication()
	}
	if predecessorID != 0 {
		if cancelErr := a.loop.CancelTimer(predecessorID); cancelErr != nil && !timerBackendBenign(cancelErr) {
			a.reportHostCallbackError("timer.backend.cancel", cancelErr)
		}
	}
	return nil
}

// claimTimerBackendWake is the Go-only wake transition. Keeping it separate
// lets race tests force stale/terminal interleavings without calling Goja from
// a foreign goroutine.
func (a *Adapter) claimTimerBackendWake(wake *timerBackendWake) bool {
	if a == nil || wake == nil {
		return false
	}
	if hooks := a.timerBackendHooks; hooks != nil && hooks.beforeWakeLock != nil {
		hooks.beforeWakeLock()
	}
	a.timersMu.Lock()
	defer a.timersMu.Unlock()
	wake.fired = true
	wake.dead = true
	if a.timerBackendWake != wake || a.exiting.Load() {
		return false
	}
	a.timerBackendWake = nil
	return true
}

func (a *Adapter) runTimerBackendWake(wake *timerBackendWake) {
	if !a.claimTimerBackendWake(wake) || a.timerProcessor == nil {
		return
	}
	if err := a.loop.ResumeMicrotaskCheckpoint(); err != nil && !timerBackendBenign(err) {
		a.reportHostCallbackError("timer.selection", err)
	}
	if a.exiting.Load() {
		return
	}

	now := a.timerBackendNow()
	var result goja.Value
	for {
		var err error
		result, err = a.timerProcessor(goja.Undefined(), a.runtime.ToValue(now))
		if err == nil {
			break
		}
		if !a.handleHostCallbackResult("timer.backend", err) || a.exiting.Load() {
			return
		}
		// A handled selection error resumes this timer pass with the same
		// time, before checkpoints, immediates, or auto-exit can intervene,
		// matching Node's RunTimers loop. Terminal requests publish loop state
		// independently of the owner; observe them here so a persistently
		// throwing accessor cannot keep Shutdown or Close waiting forever.
		state := a.loop.State()
		if state == goeventloop.StateTerminating || state == goeventloop.StateTerminated {
			return
		}
	}
	if a.exiting.Load() {
		return
	}

	// Node converts the returned expiry outside its timer-selection retry
	// loop. Preserve that boundary: ordinary conversion failures retain the
	// native callback-panic contract, while uncatchable VM completions follow
	// the same host control policy as the timer processor itself.
	var expiry int64
	if err := a.runHostOperation(func() error {
		expiry = result.ToInteger()
		return nil
	}); err != nil {
		if !runtimeUncatchableCompletion(err) {
			panic(wrapRuntimeExceptionError("convert timer expiry", err))
		}
		a.handleHostCallbackResult("timer.backend", err)
		return
	}
	// Node unrefs a zero expiry without stopping the handle. Conversion may
	// have scheduled a new timer, which must remain runnable while other work
	// keeps the loop alive. ToInteger also maps NaN and fractions below one to
	// zero, matching V8's IntegerValue conversion.
	a.setTimerBackendRef(expiry > 0)
	if expiry != 0 {
		delayMs := math.Abs(float64(expiry)) - a.timerBackendNow()
		if delayMs < 1 {
			delayMs = 1
		}
		a.rescheduleTimerBackend(delayMs)
	}
	if a.exiting.Load() {
		return
	}
	if err := a.loop.ResumeMicrotaskCheckpoint(); err != nil && !timerBackendBenign(err) {
		a.reportHostCallbackError("timer.checkpoint", err)
	}
}

func (a *Adapter) rescheduleTimerBackend(msecs float64) {
	reservation := a.reserveTimerBackend(timerBackendDuration(msecs))
	if hooks := a.timerBackendHooks; hooks != nil && hooks.afterWakeReservation != nil {
		hooks.afterWakeReservation()
	}
	if err := a.publishTimerBackend(reservation); err != nil && !timerBackendBenign(err) {
		a.reportHostCallbackError("timer.backend", err)
	}
}

func (a *Adapter) retireTimerBackendCarrier() {
	if a == nil {
		return
	}
	a.timersMu.Lock()
	wake := a.timerBackendWake
	a.timerBackendWake = nil
	var id goeventloop.TimerID
	if wake != nil {
		wake.dead = true
		id = wake.id
	}
	a.timersMu.Unlock()
	if wake == nil {
		return
	}
	wake.release()
	if id != 0 {
		_ = a.loop.CancelTimer(id)
	}
}

func timerBackendBenign(err error) bool {
	return errors.Is(err, goeventloop.ErrTimerNotFound) || errors.Is(err, goeventloop.ErrLoopTerminated)
}
