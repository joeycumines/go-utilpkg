package gojaeventloop

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	goeventloop "github.com/joeycumines/go-eventloop"
	"github.com/joeycumines/goja"
	"github.com/joeycumines/logiface"
)

type hostBoundaryLogRecord struct {
	adapterDiagnosticLogRecord
	panicValue any
}

// Format every field as a text backend would: storing the error alone would
// miss an InterruptedError that escapes to the loop's native panic diagnostic
// and calls the host's cause.Error method during formatting.
func newFormattingHostBoundaryAdapter(t *testing.T) (*Adapter, <-chan hostBoundaryLogRecord) {
	t.Helper()
	records := make(chan hostBoundaryLogRecord, 16)
	logger := logiface.New[*adapterDiagnosticLogEvent](
		logiface.WithEventFactory[*adapterDiagnosticLogEvent](adapterDiagnosticLogFactory{}),
		logiface.WithWriter[*adapterDiagnosticLogEvent](logiface.NewWriterFunc(func(event *adapterDiagnosticLogEvent) error {
			_ = fmt.Sprint(event.err)
			for _, value := range event.fields {
				_ = fmt.Sprint(value)
			}
			record := hostBoundaryLogRecord{
				message:    event.message,
				err:        event.err,
				panicValue: event.fields["panic"],
			}
			record.component, _ = event.fields["component"].(string)
			record.callback, _ = event.fields["callback"].(string)
			if record.err == nil {
				record.err, _ = record.panicValue.(error)
			}
			records <- record
			return nil
		})),
	).Logger()
	loop, err := goeventloop.New(goeventloop.WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	adapter, _ := startHostAbortTestAdapter(t, loop)
	return adapter, records
}

type hostBoundaryAbortCause struct{ calls atomic.Int32 }

func (cause *hostBoundaryAbortCause) Error() string {
	cause.calls.Add(1)
	return "host boundary cancellation"
}

func TestAdapterAbort_DirectRuntimeOperations(t *testing.T) {
	for _, test := range []struct {
		name         string
		script       string
		invoke       func(*goja.Runtime, *goja.Object)
		wantCallback string
	}{
		{
			name: "submit_getter",
			script: `Object.defineProperty(globalThis, "interruptible", {
				get() { entered(); for (;;) {} }
			});`,
			invoke: func(vm *goja.Runtime, _ *goja.Object) { _ = vm.Get("interruptible") },
		},
		{
			name: "submit_diagnostic_getter",
			script: `Object.defineProperty(process, "emit", {
				get() { entered(); for (;;) {} }
			});`,
			invoke:       func(_ *goja.Runtime, original *goja.Object) { panic(original) },
			wantCallback: "Adapter.Submit",
		},
		{
			name: "microtask_diagnostic_getter",
			script: `Object.defineProperty(process, "emit", {
				get() { entered(); for (;;) {} }
			});
			queueMicrotask(function() { throw originalFailure; });`,
			wantCallback: "queueMicrotask",
		},
		{
			name: "event_target_value_diagnostic_getter",
			script: `process.on("uncaughtExceptionMonitor", function(error) {
				rememberFailure(error);
				Object.defineProperty(process, "emit", {
					get() { entered(); for (;;) {} }
				});
			});
			const target = new EventTarget();
			target.addEventListener("event", { handleEvent: null });
			target.dispatchEvent(new Event("event"));`,
			wantCallback: "EventTarget.addEventListener",
		},
		{
			name: "warning_getter",
			script: `Object.defineProperty(originalFailure, "message", {
				get() { entered(); for (;;) {} }
			});
			process.emitWarning(originalFailure);`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, records := newFormattingHostBoundaryAdapter(t)
			entered := make(chan struct{})
			initialized := make(chan error, 1)
			var original *goja.Object
			if err := a.Submit(func(vm *goja.Runtime) {
				if err := vm.Set("entered", func() { close(entered) }); err != nil {
					initialized <- err
					return
				}
				original = vm.NewTypeError("original callback failure")
				if err := vm.Set("originalFailure", original); err != nil {
					initialized <- err
					return
				}
				if err := vm.Set("rememberFailure", func(value *goja.Object) { original = value }); err != nil {
					initialized <- err
					return
				}
				_, err := vm.RunString(`process.exitCode = 37;` + test.script)
				initialized <- err
				if err == nil && test.invoke != nil {
					test.invoke(vm, original)
				}
			}); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-initialized:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("runtime fixture was not initialized")
			}
			awaitHostAbort(t, entered, "direct runtime operation")
			cause := new(hostBoundaryAbortCause)
			if err := a.Abort(cause); err != nil {
				t.Fatal(err)
			}
			awaitHostAbort(t, a.Done(), "aborted runtime operation")
			if calls := cause.calls.Load(); calls != 0 {
				t.Errorf("diagnostics called the abort cause's Error method %d times", calls)
			}
			if code, set := a.ExitCode(); !set || code != 37 {
				t.Errorf("host abort changed script exit status to (%d, %t)", code, set)
			}
			if test.wantCallback != "" {
				select {
				case record := <-records:
					if record.component != "goja-eventloop" || record.callback != test.wantCallback {
						t.Errorf("diagnostic = %q / %q / %q, want original callback failure", record.component, record.callback, record.message)
					}
					var exception *goja.Exception
					if !errors.As(record.err, &exception) || exception.Value() != original {
						t.Error("abort during diagnostics discarded the original JavaScript exception")
					}
				default:
					t.Error("abort during diagnostics suppressed the original callback failure")
				}
			}
			select {
			case record := <-records:
				t.Errorf("unexpected diagnostic after host abort: %q / %q / %q", record.component, record.callback, record.message)
			default:
			}
		})
	}
}

func TestAdapterAbort_NativeFailuresRemainObservable(t *testing.T) {
	foreign := goja.New()
	foreign.Interrupt("foreign runtime interruption")
	_, foreignErr := foreign.RunString(`42`)
	foreignInterrupt, ok := foreignErr.(*goja.InterruptedError)
	if !ok {
		t.Fatalf("foreign completion = %T, want *goja.InterruptedError", foreignErr)
	}
	for _, test := range []struct {
		name       string
		panicValue any
		goexit     bool
	}{
		{name: "native_error", panicValue: errors.New("native callback failure")},
		{name: "same_abort_cause", panicValue: context.Canceled},
		{name: "native_value", panicValue: "native panic"},
		{name: "foreign_interruption", panicValue: foreignInterrupt},
		{name: "goexit", goexit: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, records := newFormattingHostBoundaryAdapter(t)
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			if err := a.Submit(func(*goja.Runtime) {
				close(entered)
				<-release
				if test.goexit {
					runtime.Goexit()
				}
				panic(test.panicValue)
			}); err != nil {
				t.Fatal(err)
			}
			awaitHostAbort(t, entered, "native callback")
			if err := a.Abort(context.Canceled); err != nil {
				t.Fatal(err)
			}
			releaseOnce.Do(func() { close(release) })
			awaitHostAbort(t, a.Done(), "native failure after abort")
			select {
			case record := <-records:
				if test.panicValue == foreignInterrupt {
					var interrupted *goja.InterruptedError
					if !errors.As(record.err, &interrupted) || interrupted != foreignInterrupt {
						t.Error("foreign interruption lost its identity in diagnostics")
					}
				} else if test.goexit {
					if record.component != "eventloop" || record.message != "eventloop: task exited via runtime.Goexit" {
						t.Errorf("native Goexit diagnostic changed: %q / %q", record.component, record.message)
					}
				} else if record.component != "eventloop" || record.message != "eventloop: task panicked" || record.panicValue != test.panicValue {
					t.Errorf("native panic diagnostic changed: %q / %q / %T", record.component, record.message, record.panicValue)
				}
			default:
				t.Error("host abort suppressed a genuine native callback failure")
			}
			select {
			case record := <-records:
				t.Errorf("duplicate native callback diagnostic: %q / %q", record.component, record.message)
			default:
			}
		})
	}
}

func TestAdapterAbort_JoinedRuntimeCompletions(t *testing.T) {
	for _, test := range []struct {
		name      string
		join      func(error, error) error
		wantError bool
	}{
		{name: "wrapped", join: func(interrupted, _ error) error { return interrupted }},
		{name: "joined", join: func(interrupted, _ error) error { return errors.Join(interrupted) }},
		{name: "failure_last", join: func(interrupted, failure error) error { return errors.Join(interrupted, failure) }, wantError: true},
		{name: "failure_first", join: func(interrupted, failure error) error { return errors.Join(failure, interrupted) }, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, records := newFormattingHostBoundaryAdapter(t)
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			cause := new(hostBoundaryAbortCause)
			failure := errors.New("native failure beside cancellation")
			var original error
			var wrapperCalls atomic.Int32
			if err := a.Submit(func(vm *goja.Runtime) {
				close(entered)
				<-release
				_, interrupted := vm.RunString(`42`)
				original = &lazyRuntimeTestError{
					cause: test.join(interrupted, failure),
					calls: &wrapperCalls,
				}
				panic(original)
			}); err != nil {
				t.Fatal(err)
			}
			awaitHostAbort(t, entered, "native callback before wrapped interruption")
			if err := a.Abort(cause); err != nil {
				t.Fatal(err)
			}
			releaseOnce.Do(func() { close(release) })
			awaitHostAbort(t, a.Done(), "wrapped interruption after abort")
			if calls := cause.calls.Load(); calls != 0 {
				t.Errorf("wrapped interruption formatted the abort cause %d times", calls)
			}
			if calls := wrapperCalls.Load(); calls != 0 {
				t.Errorf("diagnostics invoked the native wrapper's Error method %d times", calls)
			}
			if test.wantError {
				select {
				case record := <-records:
					if !errors.Is(record.err, original) || !errors.Is(record.err, failure) {
						t.Error("joined runtime completion lost its wrapper or native sibling")
					}
				default:
					t.Error("joined native failure was suppressed with host cancellation")
				}
			}
			select {
			case record := <-records:
				t.Errorf("unexpected wrapped interruption diagnostic: %q / %q", record.component, record.message)
			default:
			}
		})
	}
}

func TestAdapterSubmit_ProcessExitDirectGetter(t *testing.T) {
	a, records := newFormattingHostBoundaryAdapter(t)
	initialized := make(chan error, 1)
	if err := a.Submit(func(vm *goja.Runtime) {
		_, err := vm.RunString(`Object.defineProperty(globalThis, "exitNow", {
			get() { process.exit(23); }
		});`)
		initialized <- err
		if err == nil {
			_ = vm.Get("exitNow")
		}
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-initialized:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("process.exit fixture was not initialized")
	}
	awaitHostAbort(t, a.Done(), "process.exit from a direct getter")
	if code, set := a.ExitCode(); !set || code != 23 {
		t.Errorf("script exit status = (%d, %t), want (23, true)", code, set)
	}
	select {
	case record := <-records:
		t.Errorf("process.exit became a callback failure: %q / %q", record.component, record.message)
	default:
	}
}

// An uncatchable completion escaping a PromiseSettler result callback is not a
// JavaScript value: it must reach the host-callback completion policy and leave
// the promise pending rather than rejecting it with a catchable GoError.
func TestPromiseBridgeUncatchableResultLeavesPromisePending(t *testing.T) {
	for _, test := range []struct {
		name, script string
		check        func(*testing.T, *Adapter, <-chan hostBoundaryLogRecord)
	}{
		{
			name:   "process_exit",
			script: `Object.defineProperty(globalThis, "result", { get() { process.exit(23); } });`,
			check: func(t *testing.T, a *Adapter, records <-chan hostBoundaryLogRecord) {
				if code, set := a.ExitCode(); !set || code != 23 {
					t.Errorf("ExitCode = (%d, %t), want (23, true)", code, set)
				}
				select {
				case record := <-records:
					t.Errorf("process.exit logged a diagnostic: %q / %q / %v", record.component, record.callback, record.err)
				default:
				}
			},
		},
		{
			name:   "stack_overflow",
			script: `Object.defineProperty(globalThis, "result", { get() { return (function f() { return f(); })(); } });`,
			check: func(t *testing.T, a *Adapter, records <-chan hostBoundaryLogRecord) {
				select {
				case record := <-records:
					if _, ok := errors.AsType[*goja.StackOverflowError](record.err); !ok {
						t.Errorf("diagnostic error = %T (%v), want *goja.StackOverflowError", record.err, record.err)
					}
				default:
					t.Error("stack overflow was not reported")
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, records := newFormattingHostBoundaryAdapter(t)
			var promise *goja.Promise
			initialized := make(chan error, 1)
			if err := a.Submit(func(vm *goja.Runtime) {
				vm.SetMaxCallStackSize(64)
				if _, err := vm.RunString(test.script); err != nil {
					initialized <- err
					return
				}
				value, settler := a.NewPromise()
				promise = value.Export().(*goja.Promise)
				initialized <- settler.Resolve(func(rt *goja.Runtime) any { return rt.Get("result") })
			}); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-initialized:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("promise bridge fixture was not initialized")
			}
			awaitHostAbort(t, a.Done(), "uncatchable promise result")
			if state := promise.State(); state != goja.PromiseStatePending {
				t.Errorf("promise state = %v, want pending", state)
			}
			test.check(t, a, records)
		})
	}
}

// A native panic after the bridged promise settled cannot reject it; it must
// stay observable through the event loop's callback panic boundary.
func TestPromiseBridgePostSettlementNativePanicPropagates(t *testing.T) {
	a, records := newFormattingHostBoundaryAdapter(t)
	var promise *goja.Promise
	if err := a.Submit(func(vm *goja.Runtime) {
		value, settler := a.NewPromise()
		promise = value.Export().(*goja.Promise)
		promise.ObserveSettlement(func() { panic("post-settlement observer boom") })
		if err := settler.Resolve(func(*goja.Runtime) any { return 42 }); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case record := <-records:
		if record.panicValue != "post-settlement observer boom" {
			t.Fatalf("diagnostic = %q / %q / %#v, want the observer panic", record.component, record.message, record.panicValue)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("post-settlement native panic was swallowed")
	}
	if err := a.loop.Shutdown(context.Background()); err != nil && !errors.Is(err, goeventloop.ErrLoopTerminated) {
		t.Fatal(err)
	}
	awaitHostAbort(t, a.Done(), "shutdown after post-settlement panic")
	if promise.State() != goja.PromiseStateFulfilled || promise.Result().ToInteger() != 42 {
		t.Fatalf("promise = (%v, %v), want (fulfilled, 42)", promise.State(), promise.Result())
	}
}

// process.exit remains a script control signal when Abort arrives after it
// unwound JavaScript but before emitProcessOutcome classifies the completion.
func TestEmitProcessOutcomeProcessExitRacesWithAbort(t *testing.T) {
	a, records := newFormattingHostBoundaryAdapter(t)
	cause := new(hostBoundaryAbortCause)
	done := make(chan processEmitOutcome, 1)
	if err := a.Submit(func(vm *goja.Runtime) {
		processObj := vm.Get("process").ToObject(vm)
		if err := processObj.Set("emit", func(call goja.FunctionCall) goja.Value {
			if call.Argument(0).String() != "custom" {
				return vm.ToValue(false)
			}
			_, exitErr := vm.RunString(`process.exit(23)`)
			_ = a.Abort(cause)
			panic(exitErr)
		}); err != nil {
			t.Error(err)
			return
		}
		done <- a.emitProcessOutcome("custom")
	}); err != nil {
		t.Fatal(err)
	}
	var outcome processEmitOutcome
	select {
	case outcome = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("emitProcessOutcome did not return")
	}
	awaitHostAbort(t, a.Done(), "process.exit racing with Abort")
	if !outcome.emitted || !outcome.terminal {
		t.Errorf("outcome = %+v, want emitted and terminal", outcome)
	}
	if code, set := a.ExitCode(); !set || code != 23 {
		t.Errorf("ExitCode = (%d, %t), want (23, true)", code, set)
	}
	if calls := cause.calls.Load(); calls != 0 {
		t.Errorf("diagnostics called abort cause Error %d times", calls)
	}
	select {
	case record := <-records:
		t.Errorf("process.exit racing with Abort logged a diagnostic: %q / %q / %v", record.component, record.callback, record.err)
	default:
	}
}

// A process.exit completion belongs to the adapter that published it. Another
// adapter receiving it (joined beside a native failure) must not treat it as
// its own exit, which would silently swallow the failure.
func TestForeignProcessExitIsNotThisAdapterExit(t *testing.T) {
	foreign, _ := newHostAbortTestAdapter(t)
	exitErr := make(chan error, 1)
	if err := foreign.Submit(func(vm *goja.Runtime) {
		_, err := vm.RunString(`process.exit(5)`)
		exitErr <- err
	}); err != nil {
		t.Fatal(err)
	}
	var forwarded error
	select {
	case forwarded = <-exitErr:
	case <-time.After(5 * time.Second):
		t.Fatal("foreign process.exit did not complete")
	}
	if _, ok := processExitCode(forwarded); !ok {
		t.Fatalf("fixture error = %v, want a process.exit completion", forwarded)
	}

	a, records := newFormattingHostBoundaryAdapter(t)
	if err := a.Submit(func(*goja.Runtime) {
		panic(errors.Join(forwarded, errors.New("native failure")))
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case record := <-records:
		if !strings.Contains(fmt.Sprint(record.err), "native failure") {
			t.Errorf("diagnostic = %v, want the joined native failure", record.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("foreign process.exit swallowed the joined native failure")
	}
	if code, set := a.ExitCode(); set && code == 5 {
		t.Errorf("adapter adopted the foreign exit code %d", code)
	}
}
