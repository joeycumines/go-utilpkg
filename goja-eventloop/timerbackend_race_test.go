package gojaeventloop

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"

	goeventloop "github.com/joeycumines/go-eventloop"
	"github.com/joeycumines/goja"
)

func awaitTimerBackendTestSignal(t *testing.T, signal <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func TestNodeTimerBackendStaleGenerationClaimNoop(t *testing.T) {
	_, _, runtime, adapter := newAutoExitAdapter(t)
	if _, err := runtime.RunString(`globalThis.later = setTimeout(function() {}, 100);`); err != nil {
		t.Fatalf("schedule later timer: %v", err)
	}
	adapter.timersMu.Lock()
	stale := adapter.timerBackendWake
	adapter.timersMu.Unlock()
	if stale == nil {
		t.Fatal("later timer did not publish a carrier")
	}

	reached := make(chan struct{})
	release := make(chan struct{})
	adapter.timerBackendHooks = &timerBackendTestHooks{
		beforeWakeLock: func() {
			close(reached)
			<-release
		},
	}
	claimed := make(chan bool, 1)
	go func() { claimed <- adapter.claimTimerBackendWake(stale) }()
	awaitTimerBackendTestSignal(t, reached, "stale carrier claim")
	if _, err := runtime.RunString(`globalThis.earlier = setTimeout(function() {}, 50);`); err != nil {
		close(release)
		t.Fatalf("schedule earlier timer: %v", err)
	}
	adapter.timersMu.Lock()
	current := adapter.timerBackendWake
	timerCount := len(adapter.timers)
	adapter.timersMu.Unlock()
	if current == nil || current == stale {
		close(release)
		t.Fatal("earlier list did not reserve a successor carrier")
	}
	close(release)
	if <-claimed {
		t.Fatal("stale carrier generation was claimed")
	}
	adapter.timerBackendHooks = nil
	adapter.timersMu.Lock()
	got := adapter.timerBackendWake
	gotTimerCount := len(adapter.timers)
	adapter.timersMu.Unlock()
	if got != current || gotTimerCount != timerCount {
		t.Fatalf("stale claim mutated backend = wake:%p/%p timers:%d/%d", got, current, gotTimerCount, timerCount)
	}
}

func TestNodeTimerBackendRefTransitionDuringPublication(t *testing.T) {
	for _, test := range []struct {
		name         string
		initialRefed bool
		finalRefed   bool
	}{
		{name: "refed to unrefed", initialRefed: true},
		{name: "unrefed to refed", finalRefed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, loop, _, adapter := newAutoExitAdapter(t)
			adapter.setTimerBackendRef(test.initialRefed)
			reached := make(chan struct{})
			release := make(chan struct{})
			adapter.timerBackendHooks = &timerBackendTestHooks{
				afterNativeSchedule: func() {
					close(reached)
					<-release
				},
			}
			result := make(chan error, 1)
			go func() { result <- adapter.scheduleTimerBackend(100) }()
			awaitTimerBackendTestSignal(t, reached, "native carrier schedule")
			adapter.timersMu.Lock()
			reserved := adapter.timerBackendWake
			adapter.timersMu.Unlock()
			if reserved == nil || reserved.id != 0 || reserved.refed != test.initialRefed {
				close(release)
				t.Fatalf("reserved carrier = %#v, want id zero and refed %t", reserved, test.initialRefed)
			}
			adapter.setTimerBackendRef(test.finalRefed)
			close(release)
			if err := <-result; err != nil {
				t.Fatalf("publish carrier: %v", err)
			}
			adapter.timerBackendHooks = nil
			adapter.timersMu.Lock()
			wake := adapter.timerBackendWake
			refed := adapter.timeoutBackendRefed
			adapter.timersMu.Unlock()
			if wake != reserved || wake.id == 0 || wake.refed != test.finalRefed || refed != test.finalRefed {
				t.Fatalf("published transition = wake:%#v backend:%t, want refed %t", wake, refed, test.finalRefed)
			}
			if loop.Alive() != test.finalRefed {
				t.Fatalf("carrier liveness = %t, want %t", loop.Alive(), test.finalRefed)
			}
		})
	}
}

func TestNodeTimerBackendTerminalDuringPublication(t *testing.T) {
	_, loop, _, adapter := newAutoExitAdapter(t)
	adapter.setTimerBackendRef(true)
	reached := make(chan struct{})
	release := make(chan struct{})
	adapter.timerBackendHooks = &timerBackendTestHooks{
		afterNativeSchedule: func() {
			close(reached)
			<-release
		},
	}
	result := make(chan error, 1)
	go func() { result <- adapter.scheduleTimerBackend(100) }()
	awaitTimerBackendTestSignal(t, reached, "carrier schedule before publication")
	adapter.timersMu.Lock()
	reserved := adapter.timerBackendWake
	adapter.timersMu.Unlock()
	if reserved == nil || reserved.id != 0 {
		close(release)
		t.Fatalf("half-published carrier = %#v", reserved)
	}

	closed := make(chan error, 1)
	go func() { closed <- loop.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			close(release)
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("Close waited for a half-published carrier")
	}
	select {
	case <-reserved.ready:
	default:
		close(release)
		t.Fatal("terminal cleanup did not release reserved carrier")
	}
	close(release)
	if err := <-result; !errors.Is(err, goeventloop.ErrLoopTerminated) {
		t.Fatalf("publication error = %v, want ErrLoopTerminated", err)
	}
	adapter.timerBackendHooks = nil
	adapter.timersMu.Lock()
	wake := adapter.timerBackendWake
	refed := adapter.timeoutBackendRefed
	adapter.timersMu.Unlock()
	if wake != nil || refed {
		t.Fatalf("terminal carrier state = %#v/%t, want nil/false", wake, refed)
	}
}

func TestNodeTimerBackendOneCarrierManyTimersAndAbort(t *testing.T) {
	_, _, runtime, adapter := newAutoExitAdapter(t)
	if _, err := runtime.RunString(`
		globalThis.t1 = setTimeout(function() {}, 100);
		globalThis.t2 = setTimeout(function() {}, 200);
		globalThis.t3 = setInterval(function() {}, 300);
		globalThis.signal = AbortSignal.timeout(400);
	`); err != nil {
		t.Fatalf("schedule timer population: %v", err)
	}
	adapter.timersMu.Lock()
	wake := adapter.timerBackendWake
	timerCount := len(adapter.timers)
	adapter.timersMu.Unlock()
	if wake == nil || wake.id == 0 {
		t.Fatal("timer population did not publish its shared carrier")
	}
	if timerCount != 4 {
		t.Fatalf("active timer mirrors = %d, want 4", timerCount)
	}
	for _, name := range []string{"t1", "t2", "t3"} {
		state, ok := adapter.timerStateObject(runtime.Get(name).ToObject(runtime))
		if !ok || !state.active.Load() {
			t.Fatalf("%s has no active native mirror", name)
		}
	}
}

func TestNodeTimerBackendLatentActivationReplacesCarrier(t *testing.T) {
	_, loop, runtime, adapter := newAutoExitAdapter(t)
	if _, err := runtime.RunString(`
		const seed = setTimeout(function() {}, 2147483647);
		const Timeout = seed.constructor;
		clearTimeout(seed);
		globalThis.latentCarrier = new Timeout(function() {}, 1000, undefined, false, true);
	`); err != nil {
		t.Fatalf("create latent carrier: %v", err)
	}
	adapter.timersMu.Lock()
	latentWake := adapter.timerBackendWake
	adapter.timersMu.Unlock()
	if latentWake == nil || latentWake.id == 0 || !latentWake.refed {
		t.Fatalf("latent carrier = %#v, want one published refed carrier", latentWake)
	}
	if _, err := runtime.RunString(`latentCarrier.refresh()`); err != nil {
		t.Fatalf("activate latent timer: %v", err)
	}
	adapter.timersMu.Lock()
	activeWake := adapter.timerBackendWake
	adapter.timersMu.Unlock()
	if activeWake == nil || activeWake == latentWake || activeWake.id == 0 || !activeWake.refed {
		t.Fatalf("activated carrier = %#v, want one distinct published refed successor", activeWake)
	}
	if err := loop.CancelTimer(latentWake.id); !errors.Is(err, goeventloop.ErrTimerNotFound) {
		t.Fatalf("predecessor carrier cancellation = %v, want ErrTimerNotFound", err)
	}
	if _, err := runtime.RunString(`clearTimeout(latentCarrier)`); err != nil {
		t.Fatalf("clear activated latent timer: %v", err)
	}
}

func TestNodeTimerStateCleanupRegistersOnceAcrossRefreshAndRepeat(t *testing.T) {
	_, _, runtime, adapter := newAutoExitAdapter(t)
	registrations := 0
	adapter.timerBackendHooks = &timerBackendTestHooks{
		afterCleanupRegistration: func() { registrations++ },
	}
	if _, err := runtime.RunString(`
		globalThis.repeated = setInterval(function() {}, 100);
		for (let index = 0; index < 100; index++) repeated.refresh();
	`); err != nil {
		t.Fatalf("create and refresh interval: %v", err)
	}
	adapter.timerBackendHooks = nil
	state, ok := adapter.timerStateObject(runtime.Get("repeated").ToObject(runtime))
	if !ok || !state.cleanupSet.Load() {
		t.Fatal("repeated timer has no registered cleanup")
	}
	if registrations != 1 {
		t.Fatalf("timer cleanup registrations = %d, want 1", registrations)
	}
}

func TestNodeTimerListShapeAndRefreshSingleRead(t *testing.T) {
	_, _, runtime, adapter := newAutoExitAdapter(t)
	if _, err := runtime.RunString(`
		globalThis.refreshReads = 0;
		globalThis.refreshed = setTimeout(function() {}, 100);
		Object.defineProperty(refreshed, "_idleTimeout", {
			configurable: true,
			get() { refreshReads++; return 200.75; },
			set() {},
		});
		refreshed.refresh();
	`); err != nil {
		t.Fatalf("refresh timer: %v", err)
	}
	if got := runtime.Get("refreshReads").ToInteger(); got != 1 {
		t.Fatalf("refresh _idleTimeout reads = %d, want 1", got)
	}
	snapshot, err := adapter.timerSnapshot(goja.Undefined())
	if err != nil {
		t.Fatalf("snapshot timer lists: %v", err)
	}
	head := snapshot.ToObject(runtime).Get("head").ToObject(runtime)
	properties := make(map[string]bool)
	for _, property := range head.Keys() {
		properties[property] = true
	}
	for _, property := range []string{
		"_idleNext", "_idlePrev", "expiry", "id", "msecs", "priorityQueuePosition",
	} {
		if !properties[property] {
			t.Errorf("TimersList snapshot lacks %q", property)
		}
	}
	value, err := runtime.RunString(`
		(function () {
			const list = refreshed._idlePrev;
			const position = list.priorityQueuePosition;
			clearTimeout(refreshed);
			return position > 0 && list.priorityQueuePosition === position;
		})()
	`)
	if err != nil {
		t.Fatalf("observe retired TimersList position: %v", err)
	}
	if !value.ToBoolean() {
		t.Fatal("retired TimersList did not preserve its last priorityQueuePosition")
	}
}

func TestNodeTimerGenerationIdentitySurvivesMicrotaskTombstone(t *testing.T) {
	got := runAutoExitProcessScript(t, `
		globalThis.events = [];
		setTimeout(function first() {
			queueMicrotask(function createTombstone() {
				const tombstone = setTimeout(function unexpected() {}, 20).unref();
				const sentinel = tombstone._idleNext;
				clearTimeout(tombstone);
				setImmediate(function compareReplacement() {
					const replacement = setTimeout(function report() {
						events.push(replacement._idleNext === null ? "retired" : "active");
					}, 20);
					events.push(replacement._idleNext === sentinel ? "same" : "different");
				});
			});
		}, 20);
	`)
	if got != "same,retired" {
		t.Fatalf("timer-list generation identity = %q, want %q", got, "same,retired")
	}
}

func TestTimerUnenrollGetterOnlyIdleTimeoutThrowsAndRetires(t *testing.T) {
	_, loop, runtime, adapter := newAutoExitAdapter(t)
	v, err := runtime.RunString(`
		const handle = setTimeout(function() {}, 10000);
		Object.defineProperty(handle, "_idleTimeout", {
			configurable: true,
			get() { return 10000; },
		});
		let threw = "";
		try {
			clearTimeout(handle);
		} catch (e) {
			threw = e.name;
		}
		threw;
	`)
	if err != nil {
		t.Fatalf("script failed: %v", err)
	}
	if got := v.String(); got != "TypeError" {
		t.Fatalf("clearTimeout on getter-only _idleTimeout threw %q, want TypeError", got)
	}
	// Verify native timer was retired despite the throw so the loop auto-exits promptly.
	adapter.timersMu.Lock()
	remaining := len(adapter.timers)
	adapter.timersMu.Unlock()
	if remaining != 0 {
		t.Fatalf("remaining native timers = %d, want 0 (nativeRetired must run in finally)", remaining)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := loop.Run(ctx); err != nil {
		t.Fatalf("loop.Run failed: %v", err)
	}
}

func TestTimerBackendNaNExpiryDoesNotSpin(t *testing.T) {
	_, loop, runtime, adapter := newAutoExitAdapter(t)
	adapter.timerProcessor = func(goja.Value, ...goja.Value) (goja.Value, error) {
		return runtime.ToValue(math.NaN()), nil
	}
	wake := newTimerBackendWake(time.Now(), true)
	adapter.timersMu.Lock()
	adapter.timerBackendWake = wake
	adapter.timersMu.Unlock()

	adapter.runTimerBackendWake(wake)

	adapter.timersMu.Lock()
	nextWake := adapter.timerBackendWake
	adapter.timersMu.Unlock()
	if nextWake != nil {
		t.Fatal("NaN expiry scheduled a follow-up timer instead of retiring carrier")
	}
	_ = loop.Close()
}

func TestTimerBackendPersistentThrowDoesNotDeadlockShutdown(t *testing.T) {
	for _, operation := range []string{"Shutdown", "Close"} {
		t.Run(operation, func(t *testing.T) {
			ctx, loop, runtime, adapter := newAutoExitAdapter(t)
			threwOnce := make(chan struct{}, 1)
			if err := runtime.Set("errorHandled", func() {
				select {
				case threwOnce <- struct{}{}:
				default:
				}
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := runtime.RunString(`
				process.on("uncaughtException", errorHandled);
				const handle = setTimeout(function() {}, 1);
				Object.defineProperty(handle, "_idleStart", {
					get() { throw new Error("persistent timer selection failure"); }
				});
			`); err != nil {
				t.Fatal(err)
			}
			runDone := make(chan error, 1)
			stopped := make(chan struct{})
			go func() {
				runDone <- loop.Run(ctx)
				close(stopped)
			}()
			t.Cleanup(func() {
				// Rescue a synchronous-retry regression before the helper's
				// final Close joins the owner.
				_ = adapter.Abort(nil)
				awaitTimerBackendTestSignal(t, stopped, "timer owner cleanup")
			})

			awaitTimerBackendTestSignal(t, threwOnce, "persistent timer selection throw")
			terminationCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			terminationDone := make(chan error, 1)
			go func() {
				if operation == "Close" {
					terminationDone <- loop.Close()
				} else {
					terminationDone <- loop.Shutdown(terminationCtx)
				}
			}()
			select {
			case err := <-terminationDone:
				if err != nil {
					t.Fatalf("%s under persistent timer throws: %v", operation, err)
				}
			case <-terminationCtx.Done():
				t.Fatalf("%s deadlocked under persistent timer throws", operation)
			}
			if err := <-runDone; err != nil {
				t.Fatalf("Run: %v", err)
			}
		})
	}
}

func TestTimerBackendPublishFailureSkipsDeadPredecessor(t *testing.T) {
	_, _, _, adapter := newAutoExitAdapter(t)
	// Fail publication on an open loop, so only the dead flag can reject the
	// predecessor (a closed loop would also set exiting).
	scheduleErr := errors.New("schedule failed")
	adapter.timerBackendHooks = &timerBackendTestHooks{
		scheduleControlTimer: func(time.Duration, bool, func()) (goeventloop.TimerID, error) {
			return 0, scheduleErr
		},
	}
	deadPred := newTimerBackendWake(time.Now().Add(time.Hour), true)
	deadPred.dead = true
	wake := newTimerBackendWake(time.Now().Add(time.Minute), true)
	adapter.timersMu.Lock()
	adapter.timerBackendWake = wake
	adapter.timersMu.Unlock()

	if err := adapter.publishTimerBackend(timerBackendReservation{wake: wake, predecessor: deadPred}); !errors.Is(err, scheduleErr) {
		t.Fatalf("publishTimerBackend error = %v, want %v", err, scheduleErr)
	}
	if adapter.exiting.Load() {
		t.Fatal("adapter is exiting; the dead guard was not exercised")
	}

	adapter.timersMu.Lock()
	got := adapter.timerBackendWake
	adapter.timersMu.Unlock()
	if got != nil {
		t.Fatalf("publishTimerBackend restored dead predecessor: %+v", got)
	}
}

func TestTimerBackendPublishFailurePreservesInFlightPredecessor(t *testing.T) {
	t.Run("in_flight_predecessor_survives_and_fires", func(t *testing.T) {
		_, loop, runtime, adapter := newAutoExitAdapter(t)
		adapter.setTimerBackendRef(true)

		// Register a real JS timer so we can verify it actually fires once the
		// in-flight predecessor completes publication.
		fired := make(chan struct{}, 1)
		if err := runtime.Set("onFired", func() {
			select {
			case fired <- struct{}{}:
			default:
			}
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := runtime.RunString(`setTimeout(onFired, 30);`); err != nil {
			t.Fatal(err)
		}
		adapter.retireTimerBackendCarrier()

		predScheduled := make(chan struct{})
		releasePred := make(chan struct{})
		scheduleErr := errors.New("transient schedule failure")
		calls := 0
		adapter.timerBackendHooks = &timerBackendTestHooks{
			scheduleControlTimer: func(delay time.Duration, refed bool, fn func()) (goeventloop.TimerID, error) {
				calls++
				if calls == 1 {
					if refed {
						return loop.ScheduleControlTimer(delay, fn)
					}
					return loop.ScheduleControlTimerUnrefed(delay, fn)
				}
				return 0, scheduleErr
			},
			afterNativeSchedule: func() {
				close(predScheduled)
				<-releasePred
			},
		}

		predDone := make(chan error, 1)
		go func() { predDone <- adapter.scheduleTimerBackend(40) }()
		awaitTimerBackendTestSignal(t, predScheduled, "in-flight predecessor native schedule")

		// Predecessor is in flight with id==0; successor reserves an earlier
		// deadline and fails to schedule.
		if err := adapter.scheduleTimerBackend(10); !errors.Is(err, scheduleErr) {
			close(releasePred)
			t.Fatalf("successor publish error = %v, want %v", err, scheduleErr)
		}

		// Release predecessor; it must still own a.timerBackendWake and publish.
		close(releasePred)
		if err := <-predDone; err != nil {
			t.Fatalf("predecessor publish error = %v", err)
		}
		adapter.timerBackendHooks = nil

		adapter.timersMu.Lock()
		wake := adapter.timerBackendWake
		adapter.timersMu.Unlock()
		if wake == nil || wake.id == 0 {
			t.Fatalf("in-flight predecessor was lost after successor failure: wake=%+v", wake)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := loop.Run(ctx); err != nil {
			t.Fatalf("loop.Run: %v", err)
		}
		select {
		case <-fired:
		default:
			t.Fatal("pending JS timer never fired after in-flight predecessor survived")
		}
	})

	t.Run("abandoned_predecessor_is_not_restored", func(t *testing.T) {
		_, loop, _, adapter := newAutoExitAdapter(t)
		adapter.setTimerBackendRef(true)

		predScheduled := make(chan struct{})
		releasePred := make(chan struct{})
		succReserved := make(chan struct{})
		releaseSucc := make(chan struct{})
		scheduleErr := errors.New("transient schedule failure")
		var reservations atomic.Int32
		var schedules atomic.Int32

		adapter.timerBackendHooks = &timerBackendTestHooks{
			scheduleControlTimer: func(delay time.Duration, refed bool, fn func()) (goeventloop.TimerID, error) {
				if schedules.Add(1) == 1 {
					return loop.ScheduleControlTimer(delay, fn)
				}
				return 0, scheduleErr
			},
			afterNativeSchedule: func() {
				close(predScheduled)
				<-releasePred
			},
			afterSuccessorReservation: func() {
				if reservations.Add(1) == 2 {
					close(succReserved)
					<-releaseSucc
				}
			},
		}

		predDone := make(chan error, 1)
		go func() { predDone <- adapter.scheduleTimerBackend(80) }()
		awaitTimerBackendTestSignal(t, predScheduled, "predecessor schedule")

		succDone := make(chan error, 1)
		go func() { succDone <- adapter.scheduleTimerBackend(10) }()
		awaitTimerBackendTestSignal(t, succReserved, "successor reservation")

		// Let predecessor finish while successor owns timerBackendWake:
		// predecessor sees !published, marks itself dead, and cancels its timer.
		close(releasePred)
		if err := <-predDone; err != nil {
			close(releaseSucc)
			t.Fatalf("superseded predecessor error = %v", err)
		}

		// Now let successor fail schedule: it must NOT restore the dead predecessor.
		close(releaseSucc)
		if err := <-succDone; !errors.Is(err, scheduleErr) {
			t.Fatalf("successor error = %v, want %v", err, scheduleErr)
		}
		adapter.timerBackendHooks = nil

		adapter.timersMu.Lock()
		wake := adapter.timerBackendWake
		adapter.timersMu.Unlock()
		if wake != nil {
			t.Fatalf("abandoned dead predecessor was restored: %+v", wake)
		}
		_ = loop.Close()
	})
}
