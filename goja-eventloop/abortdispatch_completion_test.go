package gojaeventloop

import (
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joeycumines/goja"
)

// Abort algorithms and signal events remain synchronous inside an exit
// handler. An abort of the host or a nested process.exit still ends the chain,
// including when an earlier algorithm's native panic must win propagation.
func TestAbortSignalDispatchDuringProcessExit(t *testing.T) {
	for _, test := range []struct {
		name      string
		wantTrace string
		wantCode  int
	}{
		{"ordinary", "exit-before,first-algorithm,second-algorithm,third-algorithm,listener,dependent-algorithm,dependent-listener,exit-after", 23},
		{"listener_exit", "exit-before,first-algorithm,second-algorithm,third-algorithm,listener", 29},
		{"algorithm_exit", "exit-before,first-algorithm", 29},
		{"panic_then_exit", "exit-before,first-algorithm,second-algorithm", 29},
		{"host_abort", "exit-before,first-algorithm", 23},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, records := newFormattingHostBoundaryAdapter(t)
			var trace []string
			firstPanic := &struct{ message string }{"first native failure"}
			initialized := make(chan error, 1)
			if err := a.Submit(func(vm *goja.Runtime) {
				if err := vm.Set("record", func(value string) { trace = append(trace, value) }); err != nil {
					initialized <- err
					return
				}
				if err := vm.Set("exitFromListener", test.name == "listener_exit"); err != nil {
					initialized <- err
					return
				}
				value, err := vm.RunString(`
					const controller = new AbortController();
					const dependent = AbortSignal.any([controller.signal]);
					controller.signal.addEventListener("abort", function () {
						record("listener");
						if (exitFromListener) process.exit(29);
					});
					dependent.addEventListener("abort", function () { record("dependent-listener"); });
					function exitAgain() { process.exit(29); }
					process.on("exit", function () {
						record("exit-before");
						controller.abort();
						record("exit-after");
					});
					setImmediate(function () { process.exit(23); });
					[controller.signal, dependent];
				`)
				if err != nil {
					initialized <- err
					return
				}
				signals := value.ToObject(vm)
				exitAgain, ok := goja.AssertFunction(vm.Get("exitAgain"))
				if !ok {
					t.Error("nested exit fixture is not callable")
					initialized <- nil
					return
				}
				exit := func() {
					if _, err := exitAgain(goja.Undefined()); err != nil {
						panic(err)
					}
				}
				register := func(signal goja.Value, callback func()) {
					if cleanup, aborted, ok := a.TrackAbortSignal(signal, callback); cleanup == nil || aborted || !ok {
						t.Error("native abort algorithm was not registered")
					}
				}
				register(signals.Get("0"), func() {
					trace = append(trace, "first-algorithm")
					switch test.name {
					case "algorithm_exit":
						exit()
					case "panic_then_exit":
						panic(firstPanic)
					case "host_abort":
						if err := a.Abort(nil); err != nil {
							t.Errorf("Abort in exit handler: %v", err)
						}
					}
				})
				register(signals.Get("0"), func() {
					trace = append(trace, "second-algorithm")
					if test.name == "panic_then_exit" {
						exit()
					}
				})
				register(signals.Get("0"), func() { trace = append(trace, "third-algorithm") })
				register(signals.Get("1"), func() { trace = append(trace, "dependent-algorithm") })
				initialized <- nil
			}); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-initialized:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("exit-handler abort fixture was not initialized")
			}
			awaitHostAbort(t, a.Done(), "abort dispatch during process.exit")
			if got := strings.Join(trace, ","); got != test.wantTrace {
				t.Errorf("abort dispatch = %q, want %q", got, test.wantTrace)
			}
			if code, set := a.ExitCode(); !set || code != test.wantCode {
				t.Errorf("ExitCode = (%d, %t), want (%d, true)", code, set, test.wantCode)
			}
			if test.name == "panic_then_exit" {
				select {
				case record := <-records:
					if record.component != "eventloop" || record.panicValue != firstPanic {
						t.Errorf("first panic changed: %q / %q / %T", record.component, record.message, record.panicValue)
					}
				default:
					t.Error("nested exit suppressed the earlier native failure")
				}
			}
			select {
			case record := <-records:
				t.Errorf("unexpected exit-handler diagnostic: %q / %q", record.component, record.message)
			default:
			}
		})
	}
}

// When an earlier native panic wins over a nested process.exit during abort
// dispatch, the nested exit's VM interrupt must not leak into terminal cleanup
// or post-Done runtime use.
func TestAbortSignalPanicThenExitDoesNotLeakVMInterrupt(t *testing.T) {
	a, records := newFormattingHostBoundaryAdapter(t)
	firstPanic := &struct{ message string }{"first native failure"}
	var delayPromise *goja.Promise
	var activeTimeout, activeImmediate *goja.Object
	initialized := make(chan error, 1)
	if err := a.Submit(func(vm *goja.Runtime) {
		value, err := vm.RunString(`
			const pendingDelay = delay(60000);
			const pendingTimeout = setTimeout(function () {}, 60000);
			const controller = new AbortController();
			function exitAgain() { process.exit(29); }
			let pendingImmediate;
			process.on("exit", function () {
				controller.abort();
			});
			setImmediate(function () {
				pendingImmediate = setImmediate(function () {});
				process.exit(23);
			});
			[controller.signal, pendingDelay, pendingTimeout];
		`)
		if err != nil {
			initialized <- err
			return
		}
		items := value.ToObject(vm)
		delayPromise, _ = items.Get("1").Export().(*goja.Promise)
		activeTimeout = items.Get("2").ToObject(vm)
		exitAgain, ok := goja.AssertFunction(vm.Get("exitAgain"))
		if !ok {
			initialized <- errors.New("exitAgain is not callable")
			return
		}
		if cleanup, aborted, ok := a.TrackAbortSignal(items.Get("0"), func() {
			activeImmediate = vm.Get("pendingImmediate").ToObject(vm)
			panic(firstPanic)
		}); cleanup == nil || aborted || !ok {
			initialized <- errors.New("first abort algorithm not registered")
			return
		}
		if cleanup, aborted, ok := a.TrackAbortSignal(items.Get("0"), func() {
			if _, err := exitAgain(goja.Undefined()); err != nil {
				panic(err)
			}
		}); cleanup == nil || aborted || !ok {
			initialized <- errors.New("second abort algorithm not registered")
			return
		}
		initialized <- nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-initialized:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fixture initialization timed out")
	}
	awaitHostAbort(t, a.Done(), "panic_then_exit terminal cleanup")

	select {
	case record := <-records:
		if record.component != "eventloop" || record.panicValue != firstPanic {
			t.Errorf("first panic changed: %q / %q / %T", record.component, record.message, record.panicValue)
		}
	default:
		t.Error("expected first native panic diagnostic")
	}
	if code, set := a.ExitCode(); !set || code != 29 {
		t.Errorf("ExitCode = (%d, %t), want (29, true)", code, set)
	}
	if delayPromise == nil || delayPromise.State() != goja.PromiseStateFulfilled || !goja.IsUndefined(delayPromise.Result()) {
		t.Errorf("delay promise state = %v (%v), want fulfilled undefined", delayPromise.State(), delayPromise.Result())
	}
	// After Done closes, the caller regains exclusive runtime ownership.
	vm := a.runtime
	if val, err := vm.RunString(`21 + 21`); err != nil || val.ToInteger() != 42 {
		t.Errorf("post-Done RunString = (%v, %v), want (42, nil) without leaked VM interrupt", val, err)
	}
	if !goja.IsNull(activeTimeout.Get("_onTimeout")) ||
		activeTimeout.Get("_idleTimeout").ToInteger() != -1 ||
		!activeTimeout.Get("_destroyed").ToBoolean() {
		t.Errorf("timeout handle was not cleaned up: _onTimeout=%v _idleTimeout=%v _destroyed=%v",
			activeTimeout.Get("_onTimeout"), activeTimeout.Get("_idleTimeout"), activeTimeout.Get("_destroyed"))
	}
	if activeImmediate == nil ||
		!goja.IsNull(activeImmediate.Get("_onImmediate")) ||
		!activeImmediate.Get("_destroyed").ToBoolean() {
		t.Errorf("immediate handle was not cleaned up: %v", activeImmediate)
	}
}

// Uncatchable listener completions (stack overflow, raw/foreign interrupts,
// and process.exit) and algorithm stack overflows or own process.exit calls
// stop remaining algorithms, listeners, and dependent signals. A foreign
// *goja.InterruptedError panicked from a TrackAbortSignal algorithm continues
// delivery (per TestAbortDispatchNonHostInterruptDoesNotHaltChain), while any
// uncatchable completion supersedes an earlier catchable JS panic so JS
// try/catch cannot swallow it.
func TestAbortSignalDispatchStopsOnUncatchableCompletions(t *testing.T) {
	foreignVM := goja.New()
	foreignVM.Interrupt("foreign-stop")
	_, foreignInterrupted := foreignVM.RunString(`42`)
	if _, ok := foreignInterrupted.(*goja.InterruptedError); !ok {
		t.Fatalf("foreign completion = %T, want *goja.InterruptedError", foreignInterrupted)
	}

	for _, test := range []struct {
		name      string
		wantTrace string
	}{
		{"stackoverflow_in_listener", "alg1,alg-after,listener1"},
		{"stackoverflow_in_algorithm", "alg1"},
		{"foreign_interrupt_in_listener", "alg1,alg-after,listener1"},
		{"raw_interrupt_in_listener", "alg1,alg-after,listener1"},
		{"js_exception_then_stackoverflow", "alg1,alg2"},
		{"js_exception_then_foreign_interrupt", "alg1,alg2,alg-after,listener1,listener2,dependent-alg,dependent-listener"},
		{"js_exception_then_process_exit", "alg1,alg2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := newBoundAdapterForNode26Test(t)
			vm := a.runtime
			vm.SetMaxCallStackSize(64)
			var trace []string
			if err := vm.Set("record", func(s string) { trace = append(trace, s) }); err != nil {
				t.Fatal(err)
			}
			if err := vm.Set("panicForeign", func() { panic(foreignInterrupted) }); err != nil {
				t.Fatal(err)
			}
			if err := vm.Set("interruptSelf", func() { vm.Interrupt("raw-stop") }); err != nil {
				t.Fatal(err)
			}
			if err := vm.Set("mode", test.name); err != nil {
				t.Fatal(err)
			}
			value, err := vm.RunString(`
				const controller = new AbortController();
				const dependent = AbortSignal.any([controller.signal]);
				function overflow() { return overflow(); }
				controller.signal.addEventListener("abort", function () {
					record("listener1");
					if (mode === "stackoverflow_in_listener") overflow();
					if (mode === "foreign_interrupt_in_listener") panicForeign();
					if (mode === "raw_interrupt_in_listener") { interruptSelf(); for (;;) {} }
				});
				controller.signal.addEventListener("abort", function () {
					record("listener2");
				});
				dependent.addEventListener("abort", function () {
					record("dependent-listener");
				});
				globalThis.caught = false;
				function runAbort() {
					try {
						controller.abort();
					} catch (e) {
						globalThis.caught = true;
					}
				}
				[controller.signal, dependent];
			`)
			if err != nil {
				t.Fatal(err)
			}
			signals := value.ToObject(vm)
			register := func(sig goja.Value, cb func()) {
				if cleanup, aborted, ok := a.TrackAbortSignal(sig, cb); cleanup == nil || aborted || !ok {
					t.Fatal("TrackAbortSignal failed")
				}
			}
			register(signals.Get("0"), func() {
				trace = append(trace, "alg1")
				switch test.name {
				case "stackoverflow_in_algorithm":
					if _, err := vm.RunString(`overflow()`); err != nil {
						panic(err)
					}
				case "js_exception_then_stackoverflow", "js_exception_then_foreign_interrupt", "js_exception_then_process_exit":
					panic(vm.NewTypeError("catchable first failure"))
				}
			})
			if strings.HasPrefix(test.name, "js_exception_then_") {
				register(signals.Get("0"), func() {
					trace = append(trace, "alg2")
					switch test.name {
					case "js_exception_then_stackoverflow":
						if _, err := vm.RunString(`overflow()`); err != nil {
							panic(err)
						}
					case "js_exception_then_foreign_interrupt":
						panic(foreignInterrupted)
					case "js_exception_then_process_exit":
						if _, err := vm.RunString(`process.exit(29)`); err != nil {
							panic(err)
						}
					}
				})
			}
			register(signals.Get("0"), func() { trace = append(trace, "alg-after") })
			register(signals.Get("1"), func() { trace = append(trace, "dependent-alg") })

			_, runErr := vm.RunString(`runAbort()`)
			if test.name == "raw_interrupt_in_listener" || test.name == "js_exception_then_process_exit" {
				vm.ClearInterrupt()
			}
			if got := strings.Join(trace, ","); got != test.wantTrace {
				t.Errorf("trace = %q, want %q", got, test.wantTrace)
			}
			if vm.Get("caught").ToBoolean() {
				t.Error("JS try/catch intercepted an uncatchable completion")
			}
			switch test.name {
			case "stackoverflow_in_listener", "stackoverflow_in_algorithm", "js_exception_then_stackoverflow":
				if _, ok := runErr.(*goja.StackOverflowError); !ok {
					t.Errorf("err = %T (%v), want *goja.StackOverflowError", runErr, runErr)
				}
			case "foreign_interrupt_in_listener", "js_exception_then_foreign_interrupt":
				if runErr != foreignInterrupted {
					t.Errorf("err = %T (%v), want foreignInterrupted", runErr, runErr)
				}
			case "raw_interrupt_in_listener":
				interrupted, ok := runErr.(*goja.InterruptedError)
				if !ok || interrupted.Value() != "raw-stop" {
					t.Errorf("err = %T (%v), want raw-stop *goja.InterruptedError", runErr, runErr)
				}
			case "js_exception_then_process_exit":
				if !a.ownProcessExit(runErr) {
					t.Errorf("err = %T (%v), want own process.exit completion", runErr, runErr)
				}
			}
		})
	}
}

// Re-panicking a catchable JS exception above a later algorithm's runtime.Goexit
// would enter outer JS catch/finally handlers mid-Goexit before Go discards it.
func TestAbortSignalCatchableJSExceptionThenGoexitPropagatesCleanly(t *testing.T) {
	a := newBoundAdapterForNode26Test(t)
	vm := a.runtime
	var caught, finallyRan, outerReturnRan, dependentRan atomic.Int32
	if err := vm.Set("onCatch", func() { caught.Add(1) }); err != nil {
		t.Fatal(err)
	}
	if err := vm.Set("onFinally", func() { finallyRan.Add(1) }); err != nil {
		t.Fatal(err)
	}
	if err := vm.Set("onOuterReturn", func() { outerReturnRan.Add(1) }); err != nil {
		t.Fatal(err)
	}
	if err := vm.Set("onDependent", func() { dependentRan.Add(1) }); err != nil {
		t.Fatal(err)
	}
	value, err := vm.RunString(`
		const controller = new AbortController();
		const dependent = AbortSignal.any([controller.signal]);
		dependent.addEventListener("abort", onDependent);
		const outer = {
			[Symbol.iterator]() {
				let i = 0;
				return {
					next() { return i++ === 0 ? { value: 1, done: false } : { value: undefined, done: true }; },
					return() { onOuterReturn(); return { done: true }; },
				};
			},
		};
		[controller.signal, dependent];
	`)
	if err != nil {
		t.Fatal(err)
	}
	sig := value.ToObject(vm).Get("0")
	if cleanup, aborted, ok := a.TrackAbortSignal(sig, func() {
		panic(vm.NewTypeError("catchable first failure"))
	}); cleanup == nil || aborted || !ok {
		t.Fatal("first algorithm registration failed")
	}
	if cleanup, aborted, ok := a.TrackAbortSignal(sig, func() {
		runtime.Goexit()
	}); cleanup == nil || aborted || !ok {
		t.Fatal("second algorithm registration failed")
	}

	done := make(chan bool, 1)
	go func() {
		normal := false
		defer func() { done <- normal }()
		_, _ = vm.RunString(`
			try {
				for (const _ of outer) {
					controller.abort();
				}
			} catch (e) {
				onCatch();
			} finally {
				onFinally();
			}
		`)
		normal = true
	}()
	if <-done {
		t.Fatal("expected goroutine to unwind via runtime.Goexit")
	}
	if n := caught.Load(); n != 0 {
		t.Errorf("outer JS catch ran %d times mid-Goexit, want 0", n)
	}
	if n := finallyRan.Load(); n != 0 {
		t.Errorf("outer JS finally ran %d times mid-Goexit, want 0", n)
	}
	if n := outerReturnRan.Load(); n != 0 {
		t.Errorf("outer JS iterator return() ran %d times mid-Goexit, want 0", n)
	}
	if n := dependentRan.Load(); n != 0 {
		t.Errorf("dependent listener ran %d times after Goexit, want 0", n)
	}
}

// If an earlier algorithm panicked a catchable JS value and a later algorithm
// permanently aborts the adapter via Adapter.Abort, runAbortSignalDispatches
// must not re-panic the catchable JS exception onto the aborted runtime (which
// would run outer JS/Go iterator return getters post-Abort and diverge between
// bare abort() vs try/catch).
func TestAbortSignalCatchableJSExceptionThenHostAbortDoesNotInvokeReturnHooks(t *testing.T) {
	for _, test := range []struct {
		name   string
		script string
	}{
		{
			name: "for_of_return_getter",
			script: `
				const outer = {
					[Symbol.iterator]() {
						let i = 0;
						const it = { next() { return i++ === 0 ? { value: 1, done: false } : { value: undefined, done: true }; } };
						Object.defineProperty(it, "return", { get: onReturnGet });
						return it;
					},
				};
				for (const _ of outer) {
					controller.abort();
				}
			`,
		},
		{
			name:   "bare_abort",
			script: `controller.abort();`,
		},
		{
			name: "try_catch_abort",
			script: `
				try {
					controller.abort();
				} catch (e) {
					onCatch();
				}
			`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, _ := newFormattingHostBoundaryAdapter(t)
			hostCause := errors.New("host-stop")
			var returnGetterCalls, catchCalls atomic.Int32
			runErrCh := make(chan error, 1)
			if err := a.Submit(func(vm *goja.Runtime) {
				if err := vm.Set("onReturnGet", func() { returnGetterCalls.Add(1) }); err != nil {
					runErrCh <- err
					return
				}
				if err := vm.Set("onCatch", func() { catchCalls.Add(1) }); err != nil {
					runErrCh <- err
					return
				}
				sigVal, err := vm.RunString(`
					globalThis.controller = new AbortController();
					controller.signal;
				`)
				if err != nil {
					runErrCh <- err
					return
				}
				if cleanup, aborted, ok := a.TrackAbortSignal(sigVal, func() {
					panic(vm.NewTypeError("catchable first failure"))
				}); cleanup == nil || aborted || !ok {
					runErrCh <- errors.New("first algorithm registration failed")
					return
				}
				if cleanup, aborted, ok := a.TrackAbortSignal(sigVal, func() {
					_ = a.Abort(hostCause)
				}); cleanup == nil || aborted || !ok {
					runErrCh <- errors.New("second algorithm registration failed")
					return
				}
				_, err = vm.RunString(test.script)
				runErrCh <- err
			}); err != nil {
				t.Fatal(err)
			}
			var runErr error
			select {
			case runErr = <-runErrCh:
			case <-time.After(5 * time.Second):
				t.Fatal("abort test timed out")
			}
			awaitHostAbort(t, a.Done(), "host abort after catchable JS panic")
			if n := returnGetterCalls.Load(); n != 0 {
				t.Errorf("outer iterator return getter ran %d times after Abort, want 0", n)
			}
			if n := catchCalls.Load(); n != 0 {
				t.Errorf("JS catch ran %d times after Abort, want 0", n)
			}
			var ie *goja.InterruptedError
			if !errors.As(runErr, &ie) || !errors.Is(runErr, hostCause) {
				t.Errorf("runErr = %T (%v), want host abort *goja.InterruptedError wrapping hostCause", runErr, runErr)
			}
		})
	}
}

// A foreign *goja.InterruptedError panicked from an earlier algorithm followed
// by runtime.Goexit() in a later algorithm must let Goexit propagate cleanly
// without re-panicking the VM completion above Goexit.
func TestAbortSignalForeignInterruptThenGoexitPropagatesCleanly(t *testing.T) {
	foreignVM := goja.New()
	foreignVM.Interrupt("foreign-stop")
	_, foreignInterrupted := foreignVM.RunString(`42`)
	if _, ok := foreignInterrupted.(*goja.InterruptedError); !ok {
		t.Fatalf("foreign completion = %T, want *goja.InterruptedError", foreignInterrupted)
	}

	a := newBoundAdapterForNode26Test(t)
	vm := a.runtime
	var dependentRan atomic.Int32
	if err := vm.Set("onDependent", func() { dependentRan.Add(1) }); err != nil {
		t.Fatal(err)
	}
	value, err := vm.RunString(`
		const controller = new AbortController();
		const dependent = AbortSignal.any([controller.signal]);
		dependent.addEventListener("abort", onDependent);
		controller.signal;
	`)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup, aborted, ok := a.TrackAbortSignal(value, func() {
		panic(foreignInterrupted)
	}); cleanup == nil || aborted || !ok {
		t.Fatal("first algorithm registration failed")
	}
	if cleanup, aborted, ok := a.TrackAbortSignal(value, func() {
		runtime.Goexit()
	}); cleanup == nil || aborted || !ok {
		t.Fatal("second algorithm registration failed")
	}

	done := make(chan bool, 1)
	go func() {
		normal := false
		defer func() { done <- normal }()
		_, _ = vm.RunString(`controller.abort();`)
		normal = true
	}()
	if <-done {
		t.Fatal("expected goroutine to unwind via runtime.Goexit")
	}
	if n := dependentRan.Load(); n != 0 {
		t.Errorf("dependent listener ran %d times after Goexit, want 0", n)
	}
	if val, err := vm.RunString(`21 + 21`); err != nil || val.ToInteger() != 42 {
		t.Errorf("runtime after Goexit = (%v, %v), want (42, nil)", val, err)
	}
}
