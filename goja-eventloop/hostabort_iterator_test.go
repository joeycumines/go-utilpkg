package gojaeventloop

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	goeventloop "github.com/joeycumines/go-eventloop"
	"github.com/joeycumines/goja"
)

// Abort can arrive after the last script has already returned. Done must
// still join native iterator cleanup without relying on a timer or a pending
// tracked Promise to provide another runtime-owner boundary.
func TestAdapterAbort_IdleNativeIterators(t *testing.T) {
	for _, running := range []bool{false, true} {
		for _, asynchronous := range []bool{false, true} {
			for _, panicOnStop := range []bool{false, true} {
				name := "before_run"
				if running {
					name = "idle_running"
				}
				if asynchronous {
					name += "/for_await"
				} else {
					name += "/explicit"
				}
				if panicOnStop {
					name += "/stop_panic"
				}
				t.Run(name, func(t *testing.T) {
					loop, err := goeventloop.New()
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = loop.Close() }()
					vm := goja.New()
					a, err := New(loop, vm)
					if err != nil {
						t.Fatal(err)
					}
					if err := a.Bind(); err != nil {
						t.Fatal(err)
					}
					pending, _, _ := vm.NewPromise()
					value := vm.ToValue(pending)
					var started, stopped, observed atomic.Int32
					stopFailure := errors.New("native iterator cleanup failed")
					if err := vm.Set("sequence", func(yield func(goja.Value) bool) {
						instance := started.Add(1)
						defer func() {
							stopped.Add(1)
							if panicOnStop && instance == 1 {
								panic(stopFailure)
							}
						}()
						yield(value)
					}); err != nil {
						t.Fatal(err)
					}
					if err := vm.Set("observe", func() { observed.Add(1) }); err != nil {
						t.Fatal(err)
					}
					advance := `iterator.next();`
					if asynchronous {
						advance = `(async function() {
							try {
								for await (const value of { [Symbol.iterator]() { return iterator; } }) { observe(); }
							}
							finally { observe(); }
						})();`
					}
					if _, err := vm.RunString(`
						globalThis.iterators = [];
						for (let i = 0; i < 2; i++) {
							const iterator = sequence[Symbol.iterator]();
							Object.defineProperty(iterator, "return", { get() { observe(); } });
							iterators.push(iterator);
							` + advance + `
						}
					`); err != nil {
						t.Fatal(err)
					}
					if started.Load() != 2 || stopped.Load() != 0 {
						t.Fatalf("iterator fixture: started=%d stopped=%d", started.Load(), stopped.Load())
					}
					var runDone chan error
					if running {
						runDone = make(chan error, 1)
						go func() { runDone <- loop.Run(context.Background()) }()
						idle := make(chan struct{})
						if err := loop.Submit(func() { close(idle) }); err != nil {
							t.Fatal(err)
						}
						awaitHostAbort(t, idle, "idle loop entry")
					}
					cause := errors.New("stop idle runtime")
					if err := a.Abort(cause); err != nil {
						t.Fatal(err)
					}
					awaitHostAbort(t, a.Done(), "idle iterator cleanup")
					if running {
						select {
						case err := <-runDone:
							if err != nil {
								t.Fatal(err)
							}
						case <-time.After(5 * time.Second):
							t.Fatal("aborted loop did not return")
						}
					}
					if got := stopped.Load(); got != 2 {
						t.Errorf("Done closed after stopping %d native iterators, want 2", got)
					}
					// Later attempts remain aborted and must not repeat a native
					// stop. They also release resources if the assertion above
					// catches a regression, so a failed test leaves no coroutine.
					for range 2 {
						vm.ClearInterrupt()
						if _, err := vm.RunString(`observe()`); !errors.Is(err, cause) {
							t.Errorf("permanent abort = %v, want original cause", err)
						}
					}
					if stopped.Load() != 2 || observed.Load() != 0 {
						t.Errorf("terminal cleanup: stopped=%d JavaScript calls=%d", stopped.Load(), observed.Load())
					}
				})
			}
		}
	}
}

func TestAdapterAbort_IteratorGoexitFinishesTerminalCleanup(t *testing.T) {
	for _, withDelays := range []bool{false, true} {
		name := "native_checkpoint"
		if withDelays {
			name = "delay_settlement"
		}
		t.Run(name, func(t *testing.T) {
			a, records := newFormattingHostBoundaryAdapter(t)
			var promises, delays []*goja.Promise
			var stopped, observed int
			configured := make(chan error, 1)
			if err := a.Submit(func(vm *goja.Runtime) {
				for range 2 {
					value := a.TrackPromise(context.Background(), func(context.Context, TrackedSettlement) {})
					promises = append(promises, value.Export().(*goja.Promise))
				}
				if err := vm.Set("sequence", func(yield func(int) bool) {
					defer func() {
						stopped++
						runtime.Goexit()
					}()
					yield(1)
				}); err != nil {
					configured <- err
					return
				}
				if err := vm.Set("observe", func() { observed++ }); err != nil {
					configured <- err
					return
				}
				if _, err := vm.RunString(`
					globalThis.iterators = [];
					for (let i = 0; i < 3; i++) {
						const iterator = sequence[Symbol.iterator]();
						Object.defineProperty(iterator, "return", { get() { observe(); } });
						iterator.next();
						iterators.push(iterator);
					}
					const timer = setTimeout(observe, 60000);
					Object.defineProperty(timer, "_onTimeout", { set() { observe(); } });
				`); err != nil {
					configured <- err
					return
				}
				if withDelays {
					for range 2 {
						value, err := vm.RunString(`delay(60000)`)
						if err != nil {
							configured <- err
							return
						}
						delays = append(delays, value.Export().(*goja.Promise))
					}
				}
				configured <- nil
			}); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-configured:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("native iterator fixture was not initialized")
			}
			if err := a.Abort(nil); err != nil {
				t.Fatal(err)
			}
			awaitHostAbort(t, a.Done(), "native iterator Goexit")
			if stopped != 3 || observed != 0 {
				t.Errorf("terminal cleanup: stopped=%d JavaScript calls=%d", stopped, observed)
			}
			for _, promise := range promises {
				if promise.State() != goja.PromiseStateRejected {
					t.Errorf("tracked Promise state = %v, want rejected", promise.State())
				} else if exception := a.runtime.Try(func() { panic(promise.Result()) }); !errors.Is(exception, goeventloop.ErrLoopTerminated) {
					t.Error("tracked Promise lost its terminal rejection")
				}
			}
			for _, promise := range delays {
				assertFulfilledDelay(t, promise)
			}
			for _, name := range timerRootNames {
				if !goja.IsNull(a.timerRoots.Get(name)) {
					t.Errorf("native iterator Goexit retained timer root %s", name)
				}
			}
			exits := 0
			for len(records) != 0 {
				record := <-records
				switch {
				case record.component == "eventloop" && record.message == "eventloop: task exited via runtime.Goexit":
					exits++
				case withDelays && record.component == "eventloop" && record.message == "eventloop: unhandled rejection after loop termination (fallback callback disabled)":
					// The underlying Sleep reaction's child retains the Go
					// loop's existing terminal-discard diagnostic contract.
				default:
					t.Errorf("unexpected terminal diagnostic: %q / %q", record.component, record.message)
				}
			}
			if exits != 1 {
				t.Errorf("native iterator Goexit diagnostics = %d, want 1", exits)
			}
		})
	}
}
