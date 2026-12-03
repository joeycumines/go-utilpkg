package gojaeventloop

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	goeventloop "github.com/joeycumines/go-eventloop"
	"github.com/joeycumines/goja"
)

// Native accessors retain the loop's panic and Goexit contract even when they
// run during terminal cleanup. They must not bypass JavaScript retirement or
// leave accepted promises and private timer roots behind after Done closes.
func TestAdapterTerminalCleanupNativeFailure(t *testing.T) {
	for _, completion := range []string{"panic", "goexit"} {
		for _, abort := range []bool{false, true} {
			name := completion + "/shutdown"
			if abort {
				name = completion + "/abort"
			}
			t.Run(name, func(t *testing.T) {
				a, records := newFormattingHostBoundaryAdapter(t)
				workerCtx, cancelWorker := context.WithCancel(context.Background())
				defer cancelWorker()
				entered := make(chan struct{})
				release := make(chan struct{})
				var releaseOnce sync.Once
				defer releaseOnce.Do(func() { close(release) })
				configured := make(chan error, 1)
				failure := errors.New("native terminal accessor failed")
				var pending *goja.Promise
				var laterAccesses int
				if err := a.Submit(func(vm *goja.Runtime) {
					value := a.TrackPromise(workerCtx, func(ctx context.Context, _ TrackedSettlement) {
						<-ctx.Done()
					})
					pending = value.Export().(*goja.Promise)
					if err := vm.Set("nativeCleanup", func() {
						close(entered)
						<-release
						if completion == "goexit" {
							runtime.Goexit()
						}
						panic(failure)
					}); err != nil {
						configured <- err
						return
					}
					if err := vm.Set("laterCleanup", func() { laterAccesses++ }); err != nil {
						configured <- err
						return
					}
					_, err := vm.RunString(`
						process.exitCode = 37;
						const timer = setTimeout(function() {}, 60000);
						void +timer;
						Object.defineProperty(timer, "_onTimeout", { set: nativeCleanup });
						Object.defineProperty(timer, "_timerArgs", { set: laterCleanup });
					`)
					configured <- err
				}); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-configured:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("terminal cleanup fixture was not initialized")
				}
				cancelWorker()
				if err := a.loop.Requests().Shutdown(); err != nil {
					t.Fatal(err)
				}
				awaitHostAbort(t, entered, "native terminal accessor")
				if abort {
					if err := a.Abort(context.Canceled); err != nil {
						t.Fatal(err)
					}
				}
				releaseOnce.Do(func() { close(release) })
				awaitHostAbort(t, a.Done(), "terminal cleanup after native failure")

				if pending.State() != goja.PromiseStateRejected {
					t.Errorf("tracked Promise state = %v, want rejected", pending.State())
				} else if exception := a.runtime.Try(func() { panic(pending.Result()) }); !errors.Is(exception, goeventloop.ErrLoopTerminated) {
					t.Error("tracked Promise lost its ErrLoopTerminated rejection")
				}
				for _, root := range timerRootNames {
					if !goja.IsNull(a.timerRoots.Get(root)) {
						t.Errorf("abrupt terminal cleanup retained private timer root %s", root)
					}
				}
				a.bridgesMu.Lock()
				bridgeCount := len(a.pendingBridges)
				a.bridgesMu.Unlock()
				a.timersMu.Lock()
				timerCount := len(a.timers)
				registryCount := len(a.timerRegistry.states)
				wake := a.timerBackendWake
				a.timersMu.Unlock()
				if bridgeCount != 0 || timerCount != 0 || registryCount != 0 || wake != nil || a.processEmitterCore != nil {
					t.Error("abrupt terminal cleanup retained native adapter state")
				}
				if laterAccesses != 0 {
					t.Errorf("finalization invoked %d additional timer accessors", laterAccesses)
				}
				if code, set := a.ExitCode(); !set || code != 37 {
					t.Errorf("terminal failure changed script exit status: (%d, %t)", code, set)
				}
				if abort {
					a.runtime.ClearInterrupt()
					if _, err := a.runtime.RunString(`42`); !errors.Is(err, context.Canceled) {
						t.Errorf("terminal abort lost its permanent cause: %v", err)
					}
				} else {
					if err := a.Abort(nil); !errors.Is(err, goeventloop.ErrLoopTerminated) {
						t.Errorf("Abort after JavaScript retirement = %v, want ErrLoopTerminated", err)
					}
					if value, err := a.runtime.RunString(`6 * 7`); err != nil || value.ToInteger() != 42 {
						t.Errorf("refused Abort changed the retired runtime: value=%v err=%v", value, err)
					}
				}
				select {
				case record := <-records:
					if completion == "panic" {
						if record.component != "eventloop" || record.message != "eventloop: task panicked" || record.panicValue != failure {
							t.Errorf("native panic diagnostic changed: %q / %q / %v", record.component, record.message, record.panicValue)
						}
					} else if record.component != "eventloop" || record.message != "eventloop: task exited via runtime.Goexit" {
						t.Errorf("native Goexit diagnostic changed: %q / %q", record.component, record.message)
					}
				default:
					t.Error("terminal cleanup suppressed the native failure")
				}
				select {
				case record := <-records:
					t.Errorf("unexpected additional terminal diagnostic: %q / %q", record.component, record.message)
				default:
				}
			})
		}
	}
}
