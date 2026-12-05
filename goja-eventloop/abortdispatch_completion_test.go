package gojaeventloop

import (
	"strings"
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
