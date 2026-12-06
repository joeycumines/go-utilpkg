package gojaeventloop

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/joeycumines/goja"
)

// A handled direct timer throw restarts Node's timer selection before the
// emptied source list is removed. A tick throw instead unwinds the checkpoint
// after that removal. Keep both timer lists due to distinguish those paths.
func TestNodeDueTimerCallbackThrowCheckpoints(t *testing.T) {
	for _, test := range []struct {
		name      string
		kind      string
		peerDelay int
		want      string
	}{
		{"direct_same_list", "direct", 1, "t0,u,peer,n,p"},
		{"direct_different_lists", "direct", 20, "t0,u,n,p,peer"},
		{"tick_same_list", "tick", 1, "t0,n0,u,peer,n,p"},
		{"tick_different_lists", "tick", 20, "t0,n0,u,peer,n,p"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := fmt.Sprintf(`
                globalThis.events = [];
                process.on("uncaughtException", function() { events.push("u"); });
                setTimeout(function() {
                    events.push("t0");
                    if (%q === "tick") process.nextTick(function() {
                        events.push("n0");
                        throw new Error("tick");
                    });
                    process.nextTick(function() { events.push("n"); });
                    Promise.resolve().then(function() { events.push("p"); });
                    if (%q === "direct") throw new Error("direct");
                }, 1);
                setTimeout(function() { events.push("peer"); }, %d);
            `, test.kind, test.kind, test.peerDelay)
			if got := runTimerCheckpointScript(t, 50, source); got != test.want {
				t.Errorf("due timer checkpoint = %q, want %q", got, test.want)
			}
		})
	}
}

// Select timers with a controlled monotonic clock. Scripts can advance it from
// a tick or Promise reaction to make a later timer pass due without depending
// on how long VM construction, scheduler admission, or a callback takes.
func runTimerCheckpointScript(t *testing.T, firstPass float64, script string) string {
	t.Helper()
	ctx, loop, vm, adapter := newAutoExitAdapter(t)
	now := float64(0)
	adapter.timerBackendHooks = &timerBackendTestHooks{
		performanceNow: func() float64 { return now },
	}
	if err := vm.Set("advanceTimerClock", func(value float64) { now = value }); err != nil {
		t.Fatal(err)
	}
	if _, err := vm.RunString(script); err != nil {
		t.Fatal(err)
	}
	now = firstPass
	if err := loop.Run(ctx); err != nil {
		t.Fatal(err)
	}
	value, err := vm.RunString(`events.join(",")`)
	if err != nil {
		t.Fatal(err)
	}
	return value.String()
}

// Timer selection retries only JavaScript failures. Native panic stays within
// the callback boundary; Goexit retires the entire active owner callback. Both
// retain the loop diagnostic and permit separately admitted work to continue.
func TestTimerNativeCallbackFailureBoundary(t *testing.T) {
	for _, kind := range []string{"panic", "goexit"} {
		t.Run(kind, func(t *testing.T) {
			a, records := newFormattingHostBoundaryAdapter(t)
			var trace []string
			failure := &struct{ message string }{"native timer failure"}
			entered := make(chan struct{})
			initialized := make(chan error, 1)
			if err := a.Submit(func(vm *goja.Runtime) {
				if err := vm.Set("record", func(value string) { trace = append(trace, value) }); err != nil {
					initialized <- err
					return
				}
				if err := vm.Set("fail", func() {
					trace = append(trace, "fail")
					close(entered)
					if kind == "goexit" {
						runtime.Goexit()
					}
					panic(failure)
				}); err != nil {
					initialized <- err
					return
				}
				_, err := vm.RunString(`
					process.on("uncaughtException", function() { record("uncaught"); });
					setTimeout(function() { fail(); }, 1);
					setTimeout(function() { record("peer"); process.exit(0); }, 1);
				`)
				initialized <- err
			}); err != nil {
				t.Fatal(err)
			}
			wantTrace := "fail,peer"
			if kind == "goexit" {
				// A nested RunCallback Goexit intentionally abandons its outer
				// control callback. The replacement owner runs later submissions;
				// it does not resume the abandoned JavaScript timer pass.
				awaitHostAbort(t, entered, "native timer callback")
				if err := a.Submit(func(*goja.Runtime) {
					trace = append(trace, "owner")
					if err := a.Abort(nil); err != nil {
						t.Errorf("Abort from replacement owner: %v", err)
					}
				}); err != nil {
					t.Fatal(err)
				}
				wantTrace = "fail,owner"
			}
			awaitHostAbort(t, a.Done(), "native timer failure and terminal cleanup")
			if err := <-initialized; err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(trace, ","); got != wantTrace {
				t.Errorf("native failure trace = %q, want %q", got, wantTrace)
			}
			select {
			case record := <-records:
				wantMessage := "eventloop: task panicked"
				if kind == "goexit" {
					wantMessage = "eventloop: task exited via runtime.Goexit"
				} else if record.panicValue != failure {
					t.Errorf("native failure identity = %T, want original panic", record.panicValue)
				}
				if record.component != "eventloop" || record.message != wantMessage {
					t.Errorf("native failure diagnostic = %q / %q, want eventloop / %q", record.component, record.message, wantMessage)
				}
			default:
				t.Error("native timer failure lost its diagnostic")
			}
			select {
			case record := <-records:
				t.Errorf("unexpected duplicate timer diagnostic: %q / %q", record.component, record.message)
			default:
			}
		})
	}
}

func TestTimerCallbackRepeatedHandledErrorsStayInPass(t *testing.T) {
	got := runAutoExitProcessScript(t, `
		globalThis.events = [];
		let failures = 0;
		process.on("uncaughtException", function() {
			if (++failures === 1) queueMicrotask(function() { events.push("microtask"); });
		});
		setTimeout(function() {
			if (failures < 500) {
				this.refresh();
				this._idleStart = -1e12;
				throw new Error("timer callback");
			}
			events.push("timer");
		}, 1);
	`)
	if want := "timer,microtask"; got != want {
		t.Fatalf("repeated callback recovery = %q, want %q", got, want)
	}
}

func TestTimerCallbackPersistentThrowTerminates(t *testing.T) {
	for _, operation := range []string{"Abort", "Shutdown", "Close"} {
		t.Run(operation, func(t *testing.T) {
			ctx, loop, vm, adapter := newAutoExitAdapter(t)
			handled := make(chan struct{}, 1)
			if err := vm.Set("handled", func() {
				select {
				case handled <- struct{}{}:
				default:
				}
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := vm.RunString(`
				process.on("uncaughtException", handled);
				setTimeout(function() {
					this.refresh();
					this._idleStart = -1e12;
					throw new Error("persistent timer callback failure");
				}, 1);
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
				_ = adapter.Abort(nil)
				awaitTimerBackendTestSignal(t, stopped, "timer owner cleanup")
			})
			awaitTimerBackendTestSignal(t, handled, "persistent timer callback throw")
			terminationCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			terminationDone := make(chan error, 1)
			go func() {
				switch operation {
				case "Abort":
					terminationDone <- adapter.Abort(nil)
				case "Shutdown":
					terminationDone <- loop.Shutdown(terminationCtx)
				case "Close":
					terminationDone <- loop.Close()
				}
			}()
			select {
			case err := <-terminationDone:
				if err != nil {
					t.Fatalf("%s: %v", operation, err)
				}
			case <-terminationCtx.Done():
				t.Fatalf("%s deadlocked under persistent callback failures", operation)
			}
			awaitTimerBackendTestSignal(t, stopped, "Run after "+operation)
			if err := <-runDone; err != nil {
				t.Fatalf("Run: %v", err)
			}
			awaitTimerBackendTestSignal(t, adapter.Done(), "terminal cleanup after "+operation)
		})
	}
}
