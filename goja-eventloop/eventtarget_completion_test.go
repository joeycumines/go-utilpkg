package gojaeventloop

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/joeycumines/goja"
)

var eventCompletionListeners = []struct{ name, source string }{
	{"function", `function () { complete(); }`},
	{"handle_event", `{ handleEvent() { complete(); } }`},
	{"handle_event_getter", `{ get handleEvent() { complete(); } }`},
}

func TestEventTargetProcessExitStopsDispatch(t *testing.T) {
	for _, target := range []struct{ name, create, dispatch string }{
		{"event_target", `const target = new EventTarget();`, `target.dispatchEvent(new Event("abort"));`},
		{"abort_signal", `
			const controller = new AbortController();
			const target = controller.signal;
			const dependent = AbortSignal.any([target]);
			dependent.addEventListener("abort", nativeListener);
		`, `controller.abort();`},
	} {
		for _, listener := range eventCompletionListeners {
			t.Run(target.name+"/"+listener.name, func(t *testing.T) {
				a, records := newFormattingHostBoundaryAdapter(t)
				var calls int
				initialized := make(chan error, 1)
				if err := a.Submit(func(vm *goja.Runtime) {
					if err := vm.Set("nativeListener", func() { calls++ }); err != nil {
						initialized <- err
						return
					}
					_, err := vm.RunString(`
						function complete() { process.exit(23); }
						` + target.create + `
						target.addEventListener("abort", ` + listener.source + `);
						target.addEventListener("abort", nativeListener);
						setImmediate(function () { ` + target.dispatch + ` });
					`)
					initialized <- err
				}); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-initialized:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("process.exit listener fixture was not initialized")
				}
				awaitHostAbort(t, a.Done(), "process.exit from an event listener")
				if calls != 0 {
					t.Errorf("native event listeners ran %d times after process.exit", calls)
				}
				if code, set := a.ExitCode(); !set || code != 23 {
					t.Errorf("ExitCode = (%d, %t), want (23, true)", code, set)
				}
				select {
				case record := <-records:
					t.Errorf("process.exit became a callback failure: %q / %q", record.component, record.message)
				default:
				}
			})
		}
	}
}

// process.exit permits synchronous work in exit listeners. Suppressing all
// EventTarget callbacks merely because the adapter is exiting would break this
// ordering, verified against the declared Node.js v26.5.0 profile.
func TestEventTargetDispatchDuringProcessExit(t *testing.T) {
	a, records := newFormattingHostBoundaryAdapter(t)
	var trace []string
	initialized := make(chan error, 1)
	if err := a.Submit(func(vm *goja.Runtime) {
		if err := vm.Set("record", func(value string) { trace = append(trace, value) }); err != nil {
			initialized <- err
			return
		}
		if err := vm.Set("nativeListener", func() { trace = append(trace, "native") }); err != nil {
			initialized <- err
			return
		}
		_, err := vm.RunString(`
			const target = new EventTarget();
			target.addEventListener("x", nativeListener);
			target.addEventListener("x", { handleEvent() { record("method"); } });
			process.on("exit", function () {
				record("exit-before");
				target.dispatchEvent(new Event("x"));
				record("exit-after");
			});
			setImmediate(function () { process.exit(23); });
		`)
		initialized <- err
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-initialized:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("synchronous exit dispatch fixture was not initialized")
	}
	awaitHostAbort(t, a.Done(), "synchronous event dispatch during process.exit")
	if got, want := strings.Join(trace, ","), "exit-before,native,method,exit-after"; got != want {
		t.Errorf("exit dispatch = %q, want %q", got, want)
	}
	select {
	case record := <-records:
		t.Errorf("synchronous exit dispatch failed: %q / %q", record.component, record.message)
	default:
	}
}

func TestEventTargetListenerCompletionBoundary(t *testing.T) {
	foreign := goja.New()
	foreign.Interrupt("foreign interruption")
	_, interrupted := foreign.RunString(`42`)
	if _, ok := interrupted.(*goja.InterruptedError); !ok {
		t.Fatalf("foreign interruption = %T, want *goja.InterruptedError", interrupted)
	}
	for _, completion := range []string{"interruption", "stack_overflow", "exception", "exception_payload"} {
		for _, listener := range eventCompletionListeners {
			t.Run(completion+"/"+listener.name, func(t *testing.T) {
				a := newBoundAdapterForNode26Test(t)
				vm := a.runtime
				vm.SetMaxCallStackSize(64)
				var calls int
				if err := vm.Set("nativeListener", func() { calls++ }); err != nil {
					t.Fatal(err)
				}
				if completion == "stack_overflow" {
					if _, err := vm.RunString(`function complete() { return complete(); }`); err != nil {
						t.Fatal(err)
					}
				} else if err := vm.Set("complete", func() {
					switch completion {
					case "interruption":
						panic(interrupted)
					case "exception_payload":
						panic(vm.NewGoError(interrupted))
					default:
						panic(vm.NewTypeError("catchable listener failure"))
					}
				}); err != nil {
					t.Fatal(err)
				}
				_, err := vm.RunString(`
					const target = new EventTarget();
					globalThis.dispatchedEvent = new Event("x");
					target.addEventListener("x", ` + listener.source + `);
					target.addEventListener("x", nativeListener);
					globalThis.caught = false;
					try { target.dispatchEvent(dispatchedEvent); }
					catch (error) { caught = true; }
				`)
				wantCalls := 0
				switch completion {
				case "interruption":
					if err != interrupted {
						t.Errorf("dispatch error = %T, want the exact foreign interruption", err)
					}
				case "stack_overflow":
					if _, ok := errors.AsType[*goja.StackOverflowError](err); !ok {
						t.Errorf("dispatch error = %T, want *goja.StackOverflowError", err)
					}
				default:
					wantCalls = 1
					if err != nil {
						t.Errorf("catchable listener failure escaped dispatch: %v", err)
					}
				}
				if calls != wantCalls {
					t.Errorf("later native listener calls = %d, want %d", calls, wantCalls)
				}
				if vm.Get("caught").ToBoolean() {
					t.Error("listener completion became a catchable dispatch exception")
				}
				state, err := vm.RunString(`dispatchedEvent.currentTarget === null && dispatchedEvent.eventPhase === Event.NONE`)
				if err != nil || !state.ToBoolean() {
					t.Errorf("event dispatch state was not restored: value=%v error=%v", state, err)
				}
			})
		}
	}
}
