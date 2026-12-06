package gojaeventloop

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	goeventloop "github.com/joeycumines/go-eventloop"
	"github.com/joeycumines/goja"
)

func newHostAbortTestAdapter(t *testing.T) (*Adapter, <-chan error) {
	t.Helper()
	loop, err := goeventloop.New()
	if err != nil {
		t.Fatal(err)
	}
	return startHostAbortTestAdapter(t, loop)
}

func startHostAbortTestAdapter(t *testing.T, loop *goeventloop.Loop) (*Adapter, <-chan error) {
	t.Helper()
	a, err := New(loop, goja.New())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Bind(); err != nil {
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() { runDone <- loop.Run(context.Background()) }()
	t.Cleanup(func() {
		if err := a.Abort(context.Canceled); err != nil && !errors.Is(err, goeventloop.ErrLoopTerminated) {
			t.Errorf("cleanup Abort: %v", err)
		}
		awaitHostAbort(t, a.Done(), "terminal cleanup")
	})
	return a, runDone
}

func awaitHostAbort(t *testing.T, done <-chan struct{}, operation string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not complete", operation)
	}
}

func TestAdapterAbort_DiscardPendingJavaScript(t *testing.T) {
	for _, schedule := range []struct{ name, source string }{
		{"promise", `Promise.resolve().then(queued);`},
		{"next_tick", `process.nextTick(queued);`},
		{"microtask", `queueMicrotask(queued);`},
		{"immediate", `setImmediate(queued);`},
		{"timer", `setTimeout(queued, 0);`},
	} {
		t.Run(schedule.name, func(t *testing.T) {
			a, _ := newHostAbortTestAdapter(t)
			ready := make(chan struct{})
			scriptDone := make(chan error, 1)
			var calls atomic.Int32
			if err := a.Submit(func(vm *goja.Runtime) {
				_ = vm.Set("ready", func() { close(ready) })
				_ = vm.Set("called", func() { calls.Add(1) })
				_, err := vm.RunString(`function queued() { called(); while (true) {} } ` + schedule.source + `ready(); while (true) {}`)
				scriptDone <- err
			}); err != nil {
				t.Fatal(err)
			}
			awaitHostAbort(t, ready, "main script entry")
			if err := a.Abort(context.Canceled); err != nil {
				t.Fatal(err)
			}
			awaitHostAbort(t, a.Done(), "abort")
			if err := <-scriptDone; !errors.Is(err, context.Canceled) {
				t.Fatalf("script result = %v, want caller cancellation", err)
			}
			if got := calls.Load(); got != 0 {
				t.Fatalf("%d queued callbacks ran after abort", got)
			}
		})
	}
}

func TestAdapterAbort_QueuedSubmitAndNativeWorkerJoin(t *testing.T) {
	a, runDone := newHostAbortTestAdapter(t)
	ownerEntered := make(chan struct{})
	ownerRelease := make(chan struct{})
	workerEntered := make(chan struct{})
	workerRelease := make(chan struct{})
	var ownerOnce, workerOnce sync.Once
	defer ownerOnce.Do(func() { close(ownerRelease) })
	defer workerOnce.Do(func() { close(workerRelease) })
	var pending *goja.Promise
	var callbackCalls, conversionCalls atomic.Int32
	workerCtx := t.Context()
	workerContextErr := make(chan error, 1)
	settlementErr := make(chan error, 1)
	if err := a.Submit(func(vm *goja.Runtime) {
		value := a.TrackPromise(workerCtx, func(ctx context.Context, settlement TrackedSettlement) {
			close(workerEntered)
			<-workerRelease
			workerContextErr <- ctx.Err()
			settlementErr <- settlement.Settle(false, func(*goja.Runtime) any {
				conversionCalls.Add(1)
				return "late value"
			})
		})
		pending = value.Export().(*goja.Promise)
		close(ownerEntered)
		<-ownerRelease
	}); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, ownerEntered, "native owner entry")
	awaitHostAbort(t, workerEntered, "tracked worker entry")
	if err := a.Submit(func(*goja.Runtime) { callbackCalls.Add(1) }); err != nil {
		t.Fatal(err)
	}
	if err := a.Abort(context.Canceled); err != nil {
		t.Fatal(err)
	}
	ownerOnce.Do(func() { close(ownerRelease) })
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("loop owner did not finish")
	}
	select {
	case <-a.Done():
		t.Fatal("Abort bypassed the tracked worker join")
	default:
	}
	workerOnce.Do(func() { close(workerRelease) })
	awaitHostAbort(t, a.Done(), "tracked worker join")
	if err := <-workerContextErr; err != nil {
		t.Fatalf("Abort cancelled a caller-owned worker context: %v", err)
	}
	if err := <-settlementErr; !errors.Is(err, goeventloop.ErrLoopTerminated) {
		t.Fatalf("late settlement = %v, want terminal refusal", err)
	}
	if callbackCalls.Load() != 0 || conversionCalls.Load() != 0 {
		t.Fatalf("post-abort callbacks: Submit=%d conversion=%d", callbackCalls.Load(), conversionCalls.Load())
	}
	if pending.State() != goja.PromiseStateRejected {
		t.Fatalf("terminal promise state = %v, want rejected", pending.State())
	}
	if got := pending.Result().ToObject(a.runtime).Get("message").String(); got != goeventloop.ErrLoopTerminated.Error() {
		t.Fatalf("terminal rejection = %q", got)
	}
	if len(a.pendingBridges) != 0 {
		t.Fatal("terminal cleanup retained tracked promises")
	}
}

func TestAdapterAbort_CleanupAvoidsUserAccessors(t *testing.T) {
	a, _ := newHostAbortTestAdapter(t)
	ready := make(chan struct{})
	var calls atomic.Int32
	if err := a.Submit(func(vm *goja.Runtime) {
		_ = vm.Set("ready", func() { close(ready) })
		_ = vm.Set("called", func() { calls.Add(1) })
		_, _ = vm.RunString(`
			process.exitCode = 19;
			const timeout = setTimeout(function() { called(); }, 60000);
			const immediate = setImmediate(function() { called(); });
			void +timeout;
			for (const [handle, property] of [[timeout, '_onTimeout'], [timeout, '_idleNext'],
				[immediate, '_onImmediate'], [immediate, '_idleNext']]) {
				Object.defineProperty(handle, property, {
					get() { called(); return null; },
					set() { called(); while (true) {} },
				});
			}
			Object.defineProperty(process, 'emit', {get() { called(); while (true) {} }});
			ready(); while (true) {}
		`)
	}); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, ready, "script setup")
	if err := a.Abort(nil); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, a.Done(), "non-observing cleanup")
	if calls.Load() != 0 {
		t.Fatalf("cleanup invoked %d user callbacks or accessors", calls.Load())
	}
	if code, set := a.ExitCode(); code != 19 || !set {
		t.Fatalf("Abort replaced exit metadata: %d, %v", code, set)
	}
	for _, name := range timerRootNames {
		if value := a.timerRoots.Get(name); !goja.IsNull(value) {
			t.Errorf("private timer root %s was retained", name)
		}
	}
	if len(a.timers) != 0 || len(a.immediates) != 0 || len(a.timerRegistry.states) != 0 || a.timerBackendWake != nil {
		t.Fatal("terminal cleanup retained native timer state")
	}
}

func TestAdapterAbort_FirstCauseAndRetirement(t *testing.T) {
	t.Run("first_cause", func(t *testing.T) {
		a, _ := newHostAbortTestAdapter(t)
		first := errors.New("first cancellation")
		if err := a.Abort(first); err != nil {
			t.Fatal(err)
		}
		awaitHostAbort(t, a.Done(), "first abort")
		if err := a.Abort(errors.New("later cancellation")); err != nil {
			t.Fatalf("repeated Abort changed its result: %v", err)
		}
		a.runtime.ClearInterrupt()
		if _, err := a.runtime.RunString(`42`); !errors.Is(err, first) {
			t.Fatalf("retired VM lost its original cause: %v", err)
		}
		if err := a.Submit(func(*goja.Runtime) {}); !errors.Is(err, goeventloop.ErrLoopTerminated) {
			t.Fatalf("post-abort Submit = %v", err)
		}
	})
	t.Run("normal_retirement", func(t *testing.T) {
		a, _ := newHostAbortTestAdapter(t)
		if err := a.loop.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		awaitHostAbort(t, a.Done(), "normal completion")
		if err := a.Abort(nil); !errors.Is(err, goeventloop.ErrLoopTerminated) {
			t.Fatalf("late Abort = %v, want terminal refusal", err)
		}
		value, err := a.runtime.RunString(`6 * 7`)
		if err != nil || value.ToInteger() != 42 {
			t.Fatalf("late Abort modified the retired VM: value=%v err=%v", value, err)
		}
	})
}

func TestAdapterAbort_BeforeRun(t *testing.T) {
	loop, err := goeventloop.New()
	if err != nil {
		t.Fatal(err)
	}
	vm := goja.New()
	a, err := New(loop, vm)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Abort(nil); !errors.Is(err, ErrAdapterUnbound) {
		t.Fatalf("unbound Abort = %v", err)
	}
	if _, err := vm.RunString(`42`); err != nil {
		t.Fatalf("unbound refusal changed runtime: %v", err)
	}
	if err := a.Bind(); err != nil {
		t.Fatal(err)
	}
	if err := a.Abort(nil); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, a.Done(), "pre-Run abort")
	if _, err := vm.RunString(`42`); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-Run abort cause = %v", err)
	}
}

func TestAdapterAbort_ImmediateCloseStillInterruptsJavaScript(t *testing.T) {
	a, _ := newHostAbortTestAdapter(t)
	// Independent rescue if a regression refuses Abort before interrupting the
	// active VM; the test must not strand a spinning owner after its deadline.
	defer a.runtime.Abort(context.Canceled)
	ready := make(chan struct{})
	scriptDone := make(chan error, 1)
	if err := a.Submit(func(vm *goja.Runtime) {
		_ = vm.Set("ready", func() { close(ready) })
		_, err := vm.RunString(`ready(); while (true) {}`)
		scriptDone <- err
	}); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, ready, "active JavaScript")
	if err := a.loop.Requests().Close(); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("host aborted during immediate close")
	if err := a.Abort(cause); !errors.Is(err, goeventloop.ErrLoopTerminated) {
		t.Fatalf("Abort after immediate Close request = %v, want terminal mode refusal", err)
	}
	awaitHostAbort(t, a.Done(), "immediate completion after host abort")
	if err := <-scriptDone; !errors.Is(err, cause) {
		t.Fatalf("active JavaScript did not observe the abort cause: %v", err)
	}
	if err := a.Abort(context.Canceled); !errors.Is(err, goeventloop.ErrLoopTerminated) {
		t.Fatalf("repeated Abort changed the first request's result: %v", err)
	}
}

func TestTrackPromise_AdoptedResultRemainsTrackedUntilSettlement(t *testing.T) {
	a, _ := newHostAbortTestAdapter(t)
	adopted := make(chan struct{})
	var pending *goja.Promise
	if err := a.Submit(func(vm *goja.Runtime) {
		_ = vm.Set("adopted", func() { close(adopted) })
		value, err := vm.RunString(`({then(resolve) { globalThis.finishAdoption = resolve; adopted(); }})`)
		if err != nil {
			t.Error(err)
			return
		}
		promise := a.TrackPromise(context.Background(), func(_ context.Context, settle TrackedSettlement) {
			_ = settle.Settle(false, func(*goja.Runtime) any { return value })
		})
		pending = promise.Export().(*goja.Promise)
	}); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, adopted, "thenable adoption")
	a.bridgesMu.Lock()
	count := len(a.pendingBridges)
	a.bridgesMu.Unlock()
	if count != 1 {
		t.Fatalf("pending adoption has %d tracked bridges, want 1", count)
	}
	finished := make(chan struct{})
	if err := a.Submit(func(vm *goja.Runtime) {
		_, err := vm.RunString(`finishAdoption(42)`)
		if err != nil {
			t.Error(err)
		}
		if pending.State() != goja.PromiseStateFulfilled || pending.Result().ToInteger() != 42 {
			t.Error("native Promise did not adopt its eventual fulfillment")
		}
		close(finished)
	}); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, finished, "adopted fulfillment")
	a.bridgesMu.Lock()
	count = len(a.pendingBridges)
	a.bridgesMu.Unlock()
	if count != 0 {
		t.Fatalf("settled adoption retained %d tracked bridges", count)
	}
}

func TestTrackPromise_AbandonedAdoptionIsCollectible(t *testing.T) {
	a, _ := newHostAbortTestAdapter(t)
	adopted := make(chan struct{})
	if err := a.Submit(func(vm *goja.Runtime) {
		_ = vm.Set("adopted", func() { close(adopted) })
		value, err := vm.RunString(`({then() { adopted(); }})`)
		if err != nil {
			t.Error(err)
			return
		}
		a.TrackPromise(context.Background(), func(_ context.Context, settle TrackedSettlement) {
			_ = settle.Settle(false, func(*goja.Runtime) any { return value })
		})
	}); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, adopted, "abandoned thenable adoption")
	// Flush the owner callback's stack before asking the collector to observe
	// the Promise/observer/bridge cycle. The adapter's registry must not root it.
	barrier := make(chan struct{})
	if err := a.Submit(func(*goja.Runtime) { close(barrier) }); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, barrier, "owner barrier")
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		runtime.GC()
		a.bridgesMu.Lock()
		count := len(a.pendingBridges)
		a.bridgesMu.Unlock()
		if count == 0 {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("abandoned adopted Promise remained rooted by the adapter")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestAdapterAbort_InterruptsNormalJavaScriptCleanup(t *testing.T) {
	a, _ := newHostAbortTestAdapter(t)
	configured := make(chan struct{})
	cleanupEntered := make(chan struct{})
	if err := a.Submit(func(vm *goja.Runtime) {
		_ = vm.Set("cleanupEntered", func() { close(cleanupEntered) })
		_, err := vm.RunString(`
			process.exitCode = 23;
			const timer = setTimeout(function() {}, 60000);
			Object.defineProperty(timer, '_onTimeout', {
				set() { cleanupEntered(); while (true) {} }
			});
		`)
		if err != nil {
			t.Error(err)
		}
		close(configured)
	}); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, configured, "timer configuration")
	if err := a.loop.Requests().Shutdown(); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, cleanupEntered, "normal JavaScript cleanup")
	if err := a.Abort(context.Canceled); err != nil {
		t.Fatalf("Abort refused active JavaScript cleanup: %v", err)
	}
	awaitHostAbort(t, a.Done(), "aborted JavaScript cleanup")
	for _, name := range timerRootNames {
		if !goja.IsNull(a.timerRoots.Get(name)) {
			t.Errorf("abrupt cleanup retained private timer root %s", name)
		}
	}
	if code, set := a.ExitCode(); code != 23 || !set {
		t.Fatalf("cleanup abort replaced script status: %d, %v", code, set)
	}
}

func TestAdapterAbort_RefusesAfterJavaScriptRetirement(t *testing.T) {
	a, _ := newHostAbortTestAdapter(t)
	configured := make(chan struct{})
	nativeEntered := make(chan struct{})
	nativeRelease := make(chan struct{})
	var releaseOnce sync.Once
	var promise *goja.Promise
	defer releaseOnce.Do(func() { close(nativeRelease) })
	if err := a.Submit(func(vm *goja.Runtime) {
		value := a.TrackPromise(context.Background(), func(context.Context, TrackedSettlement) {})
		promise = value.Export().(*goja.Promise)
		promise.ObserveSettlement(func() {
			close(nativeEntered)
			<-nativeRelease
		})
		close(configured)
	}); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, configured, "native cleanup observer")
	if err := a.loop.Requests().Shutdown(); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, nativeEntered, "native terminal tail")
	if err := a.Abort(nil); !errors.Is(err, goeventloop.ErrLoopTerminated) {
		t.Fatalf("Abort after JavaScript retirement = %v", err)
	}
	select {
	case <-a.Done():
		t.Fatal("terminal completion omitted its native cleanup tail")
	default:
	}
	releaseOnce.Do(func() { close(nativeRelease) })
	awaitHostAbort(t, a.Done(), "native tail completion")
	value, err := a.runtime.RunString(`6 * 7`)
	if err != nil || value.ToInteger() != 42 {
		t.Fatalf("refused Abort modified the retired VM: value=%v err=%v", value, err)
	}
	runtime.KeepAlive(promise)
}

func TestAdapterAbort_ExceptionCauseDoesNotLogHostCallbackFailure(t *testing.T) {
	// Create a *goja.Exception to use as the Abort cause so errors.AsType[*goja.Exception]
	// matches the *goja.InterruptedError carrying the abort request.
	_, causeErr := goja.New().RunString(`throw new Error("abort exception cause")`)
	var causeException *goja.Exception
	if !errors.As(causeErr, &causeException) || causeException == nil {
		t.Fatalf("expected *goja.Exception cause, got %T (%v)", causeErr, causeErr)
	}

	newLoggedAbortAdapter := func(t *testing.T) (*Adapter, <-chan adapterDiagnosticLogRecord) {
		t.Helper()
		loop, records := newAdapterDiagnosticLoggedLoop(t)
		a, _ := startHostAbortTestAdapter(t, loop)
		return a, records
	}

	t.Run("callHostCallbackGated", func(t *testing.T) {
		a, records := newLoggedAbortAdapter(t)
		ready := make(chan struct{})
		if err := a.Submit(func(vm *goja.Runtime) {
			_ = vm.Set("ready", func() { close(ready) })
			_, err := vm.RunString(`queueMicrotask(function() { ready(); while (true) {} });`)
			if err != nil {
				t.Error(err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		awaitHostAbort(t, ready, "host callback entry")
		if err := a.Abort(causeException); err != nil {
			t.Fatal(err)
		}
		awaitHostAbort(t, a.Done(), "abort completion")
		select {
		case rec := <-records:
			t.Fatalf("spurious host callback error log on Abort with *goja.Exception cause: %#v", rec)
		default:
		}
	})

	t.Run("emitProcessOutcome", func(t *testing.T) {
		a, records := newLoggedAbortAdapter(t)
		ready := make(chan struct{})
		if err := a.Submit(func(vm *goja.Runtime) {
			_ = vm.Set("ready", func() { close(ready) })
			_, err := vm.RunString(`process.on("customAbortTest", function() { ready(); while (true) {} });`)
			if err != nil {
				t.Error(err)
				return
			}
			_ = a.emitProcessOutcome("customAbortTest")
		}); err != nil {
			t.Fatal(err)
		}
		awaitHostAbort(t, ready, "process listener entry")
		if err := a.Abort(causeException); err != nil {
			t.Fatal(err)
		}
		awaitHostAbort(t, a.Done(), "abort completion")
		select {
		case rec := <-records:
			t.Fatalf("spurious process event error log on Abort with *goja.Exception cause: %#v", rec)
		default:
		}
	})

	t.Run("handleHostCallbackError", func(t *testing.T) {
		a, records := newLoggedAbortAdapter(t)
		ready := make(chan struct{})
		if err := a.Submit(func(vm *goja.Runtime) {
			_ = vm.Set("ready", func() { close(ready) })
			_, err := vm.RunString(`ready(); while (true) {}`)
			a.handleHostCallbackError("direct", err, "uncaughtException")
		}); err != nil {
			t.Fatal(err)
		}
		awaitHostAbort(t, ready, "direct script entry")
		if err := a.Abort(causeException); err != nil {
			t.Fatal(err)
		}
		awaitHostAbort(t, a.Done(), "abort completion")
		select {
		case rec := <-records:
			t.Fatalf("spurious handleHostCallbackError log on Abort with *goja.Exception cause: %#v", rec)
		default:
		}
	})

	for _, point := range []string{"promise_job", "resolution_then_getter", "produce_getter"} {
		t.Run(point, func(t *testing.T) {
			a, records := newLoggedAbortAdapter(t)
			ready := make(chan struct{})
			if err := a.Submit(func(vm *goja.Runtime) {
				_ = vm.Set("ready", func() { close(ready) })
				if point == "promise_job" {
					if _, err := vm.RunString(`Promise.resolve().then(function () { ready(); while (true) {} });`); err != nil {
						t.Error(err)
					}
					return
				}
				value, err := vm.RunString(`({ get then() { ready(); while (true) {} } })`)
				if err != nil {
					t.Error(err)
					return
				}
				a.TrackPromise(context.Background(), func(_ context.Context, settle TrackedSettlement) {
					_ = settle.Settle(false, func(*goja.Runtime) any {
						if point == "produce_getter" {
							return value.(*goja.Object).Get("then")
						}
						return value
					})
				})
			}); err != nil {
				t.Fatal(err)
			}
			awaitHostAbort(t, ready, "promise path entry")
			if err := a.Abort(causeException); err != nil {
				t.Fatal(err)
			}
			awaitHostAbort(t, a.Done(), "abort completion")
			select {
			case rec := <-records:
				t.Fatalf("spurious promise error log on Abort with *goja.Exception cause: %#v", rec)
			default:
			}
		})
	}
}

func TestAdapterAbort_PromiseResultPanicRemainsObservable(t *testing.T) {
	for _, kind := range []string{"native_error", "javascript_value"} {
		t.Run(kind, func(t *testing.T) {
			loop, records := newAdapterDiagnosticLoggedLoop(t)
			a, _ := startHostAbortTestAdapter(t, loop)
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			var promise *goja.Promise
			var thrown goja.Value
			if err := a.Submit(func(vm *goja.Runtime) {
				thrown = vm.NewObject()
				value := a.TrackPromise(context.Background(), func(_ context.Context, settle TrackedSettlement) {
					_ = settle.Settle(false, func(*goja.Runtime) any {
						close(entered)
						<-release
						if kind == "javascript_value" {
							panic(thrown)
						}
						panic(context.Canceled)
					})
				})
				promise = value.Export().(*goja.Promise)
			}); err != nil {
				t.Fatal(err)
			}
			awaitHostAbort(t, entered, "native result conversion")
			if err := a.Abort(context.Canceled); err != nil {
				t.Fatal(err)
			}
			releaseOnce.Do(func() { close(release) })
			awaitHostAbort(t, a.Done(), "result panic after abort")
			if promise.State() != goja.PromiseStateRejected {
				t.Fatalf("terminal promise state = %v, want rejected", promise.State())
			}
			terminal := a.runtime.Try(func() { panic(promise.Result()) })
			if !errors.Is(terminal, goeventloop.ErrLoopTerminated) {
				t.Fatal("late panic replaced terminal rejection")
			}
			record := receiveAdapterDiagnosticLog(t, records)
			if kind == "javascript_value" {
				var exception *goja.Exception
				if !errors.As(record.err, &exception) || exception.Value() != thrown {
					t.Fatal("late JavaScript exception was not preserved in diagnostics")
				}
			} else if !errors.Is(record.err, context.Canceled) {
				t.Fatal("a real callback failure matching the abort cause was suppressed")
			}
			select {
			case extra := <-records:
				t.Fatalf("duplicate callback failure diagnostic: %#v", extra)
			default:
			}
		})
	}
}

func TestAdapterAbort_UntrackedPromiseStaysUntracked(t *testing.T) {
	a, _ := newHostAbortTestAdapter(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	var promise *goja.Promise
	if err := a.Submit(func(vm *goja.Runtime) {
		value, settler := a.NewPromise()
		promise = value.Export().(*goja.Promise)
		if err := settler.Resolve(func(*goja.Runtime) any {
			close(entered)
			<-release
			return 42
		}); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, entered, "untracked result conversion")
	if err := a.Abort(nil); err != nil {
		t.Fatal(err)
	}
	releaseOnce.Do(func() { close(release) })
	awaitHostAbort(t, a.Done(), "untracked result conversion abort")
	if promise.State() != goja.PromiseStatePending {
		t.Fatalf("untracked promise state = %v, want pending after discarded settlement", promise.State())
	}
}

// Formatting the abort must not coerce a JavaScript exception cause: its
// Error method would run user toString, possibly off-owner or after abort.
func TestAdapterAbortErrorDoesNotCoerceJavaScript(t *testing.T) {
	rt := goja.New()
	var calls int
	obj := rt.NewObject()
	if err := obj.Set("toString", func(goja.FunctionCall) goja.Value {
		calls++
		return rt.ToValue("coerced")
	}); err != nil {
		t.Fatal(err)
	}
	exception := rt.Try(func() { panic(obj) })
	if exception == nil {
		t.Fatal("Try returned nil, want an exception")
	}
	abort := &adapterAbort{cause: exception}
	if got := abort.Error(); got != "JavaScript exception" {
		t.Errorf("adapterAbort.Error() = %q, want %q", got, "JavaScript exception")
	}
	if calls != 0 {
		t.Errorf("adapterAbort.Error() invoked JavaScript toString %d times", calls)
	}
	if !errors.Is(abort, exception) {
		t.Error("adapterAbort no longer unwraps to its cause")
	}
	if got := (&adapterAbort{cause: errors.New("boom")}).Error(); got != "boom" {
		t.Errorf("adapterAbort.Error() with a Go cause = %q, want %q", got, "boom")
	}
}
