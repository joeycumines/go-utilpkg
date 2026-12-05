package gojaeventloop_test

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	goeventloop "github.com/joeycumines/go-eventloop"
	"github.com/joeycumines/goja"
	gojaeventloop "github.com/joeycumines/goja-eventloop"
)

func newAbortConversionAdapter(t *testing.T) (*gojaeventloop.Adapter, *goja.Runtime) {
	t.Helper()
	loop, err := goeventloop.New()
	if err != nil {
		t.Fatal(err)
	}
	vm := goja.New()
	adapter, err := gojaeventloop.New(loop, vm)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Bind(); err != nil {
		t.Fatal(err)
	}
	adapter.SetConsoleOutput(io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() { _ = loop.Run(ctx); close(returned) }()
	t.Cleanup(func() {
		cancel()
		// Rescue an ordinary interruption regression, and keep failed tests
		// bounded if a VM regression makes even that interruption ineffective.
		vm.Interrupt(context.Canceled)
		select {
		case <-returned:
		case <-time.After(time.Second):
			t.Error("event-loop owner did not return during cleanup")
		}
	})
	return adapter, vm
}

func awaitAbortConversion(t *testing.T, signal <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal(message)
	}
}

// A promise result can enter JavaScript through its then getter, before any
// Promise reaction is queued. Aborting that conversion must still settle the
// claimed promise and must not enter diagnostic or rejection callbacks.
func TestAdapterAbort_PromiseResultConversion(t *testing.T) {
	for _, point := range []string{"produce_getter", "resolution_then_getter"} {
		t.Run(point, func(t *testing.T) {
			a, vm := newAbortConversionAdapter(t)
			entered := make(chan struct{})
			var enterOnce sync.Once
			var forbidden atomic.Int32
			var native *goja.Promise
			initialized := make(chan error, 1)
			if err := a.Submit(func(vm *goja.Runtime) {
				_ = vm.Set("enterConversion", func() { enterOnce.Do(func() { close(entered) }) })
				_ = vm.Set("forbiddenCallback", func() { forbidden.Add(1) })
				value, err := vm.RunString(`
					process.on("uncaughtException", function () { forbiddenCallback(); });
					process.on("unhandledRejection", function () { forbiddenCallback(); });
					Object.defineProperty(globalThis, "sourceValue", {
						get: function () { enterConversion(); while (true) {} }
					});
					({ get then() { enterConversion(); while (true) {} } });
				`)
				if err != nil {
					initialized <- err
					return
				}
				promise := a.TrackPromise(context.Background(), func(_ context.Context, settle gojaeventloop.TrackedSettlement) {
					_ = settle.Settle(false, func(rt *goja.Runtime) any {
						if point == "produce_getter" {
							return rt.Get("sourceValue")
						}
						return value
					})
				})
				native = promise.Export().(*goja.Promise)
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
				t.Fatal("promise fixture was not initialized")
			}
			awaitAbortConversion(t, entered, "conversion getter did not begin")
			if err := a.Abort(errors.New("conversion canceled")); err != nil {
				t.Fatal(err)
			}
			awaitAbortConversion(t, a.Done(), "aborted result conversion stranded loop completion")
			if native.State() != goja.PromiseStateRejected {
				t.Fatalf("aborted conversion left promise in state %v", native.State())
			}
			assertAbortConversionReason(t, vm, native)
			if got := forbidden.Load(); got != 0 {
				t.Fatalf("aborted conversion entered %d user diagnostic callbacks", got)
			}
			if code, set := a.ExitCode(); set {
				t.Fatalf("host abort invented script exit status %d", code)
			}
		})
	}
}

func assertAbortConversionReason(t *testing.T, vm *goja.Runtime, promise *goja.Promise) {
	t.Helper()
	if promise.State() != goja.PromiseStateRejected {
		t.Fatalf("terminal promise state = %v, want rejected", promise.State())
	}
	reason, ok := promise.Result().(*goja.Object)
	if !ok || reason == nil {
		t.Fatalf("terminal rejection = %T, want a GoError", promise.Result())
	}
	if name := reason.Get("name"); name == nil || name.String() != "GoError" {
		t.Fatalf("terminal rejection name = %v, want GoError", name)
	}
	if message := reason.Get("message"); message == nil || message.String() != goeventloop.ErrLoopTerminated.Error() {
		t.Fatalf("terminal rejection message = %v, want %v", message, goeventloop.ErrLoopTerminated)
	}
	exception := vm.Try(func() { panic(reason) })
	if !errors.Is(exception, goeventloop.ErrLoopTerminated) {
		t.Fatal("terminal GoError does not preserve ErrLoopTerminated")
	}
}

func TestAdapterAbort_NativeResultConversion(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		name := "resolve"
		if rejected {
			name = "reject"
		}
		t.Run(name, func(t *testing.T) {
			a, vm := newAbortConversionAdapter(t)
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			defer releaseOnce.Do(func() { close(release) })
			var promise *goja.Promise
			if err := a.Submit(func(vm *goja.Runtime) {
				value := a.TrackPromise(context.Background(), func(_ context.Context, settle gojaeventloop.TrackedSettlement) {
					_ = settle.Settle(rejected, func(*goja.Runtime) any {
						close(entered)
						<-release
						return 42
					})
				})
				promise = value.Export().(*goja.Promise)
			}); err != nil {
				t.Fatal(err)
			}
			awaitAbortConversion(t, entered, "native result conversion did not begin")
			if err := a.Abort(nil); err != nil {
				t.Fatal(err)
			}
			// Abort has returned before the producer returns to the settlement
			// boundary. Its late value must not beat terminal disposal.
			releaseOnce.Do(func() { close(release) })
			awaitAbortConversion(t, a.Done(), "native result conversion stranded terminal cleanup")
			assertAbortConversionReason(t, vm, promise)
		})
	}
}

// Error handling itself can enter JavaScript through a replaced process.emit
// getter. A pending native bridge additionally forces terminal GoError creation;
// an inherited value setter must not turn that cleanup back into user execution.
func TestAdapterAbort_DiagnosticReentry(t *testing.T) {
	a, _ := newAbortConversionAdapter(t)
	workerCtx, cancelWorker := context.WithCancel(context.Background())
	defer cancelWorker()
	entered := make(chan struct{})
	var enterOnce sync.Once
	var forbidden atomic.Int32
	var native *goja.Promise
	initialized := make(chan error, 1)
	if err := a.Submit(func(vm *goja.Runtime) {
		_ = vm.Set("enterDiagnostic", func() { enterOnce.Do(func() { close(entered) }) })
		_ = vm.Set("forbiddenCallback", func() { forbidden.Add(1) })
		promise := a.TrackPromise(workerCtx, func(ctx context.Context, _ gojaeventloop.TrackedSettlement) {
			<-ctx.Done()
		})
		native = promise.Export().(*goja.Promise)
		_, err := vm.RunString(`
			process.exitCode = 37;
			Object.defineProperty(process, "emit", {
				get: function () { enterDiagnostic(); while (true) {} }
			});
			Object.defineProperty(Object.prototype, "value", {
				set: function () { forbiddenCallback(); while (true) {} }
			});
			setTimeout(function () { throw new Error("original callback failure"); }, 0);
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
		t.Fatal("diagnostic fixture was not initialized")
	}
	awaitAbortConversion(t, entered, "diagnostic getter did not begin")
	// Adapter.Abort intentionally does not cancel contexts owned by the host.
	cancelWorker()
	if err := a.Abort(errors.New("diagnostic canceled")); err != nil {
		t.Fatal(err)
	}
	awaitAbortConversion(t, a.Done(), "aborted diagnostic or bridge cleanup stranded loop completion")
	if native.State() != goja.PromiseStateRejected {
		t.Fatalf("terminal cleanup left pending bridge in state %v", native.State())
	}
	if got := forbidden.Load(); got != 0 {
		t.Fatalf("terminal cleanup entered %d inherited user setters", got)
	}
	if code, set := a.ExitCode(); !set || code != 37 {
		t.Fatalf("host abort rewrote assigned script status: (%d, %v)", code, set)
	}
}

func TestAdapterAbort_AdoptedResult(t *testing.T) {
	a, _ := newAbortConversionAdapter(t)
	adopting := make(chan struct{})
	var native *goja.Promise
	initialized := make(chan error, 1)
	if err := a.Submit(func(vm *goja.Runtime) {
		_ = vm.Set("adoptionStarted", func() { close(adopting) })
		value, err := vm.RunString(`({ then: function (resolve) { adoptionStarted(); } })`)
		if err != nil {
			initialized <- err
			return
		}
		promise := a.TrackPromise(context.Background(), func(_ context.Context, settle gojaeventloop.TrackedSettlement) {
			_ = settle.Settle(false, func(*goja.Runtime) any { return value })
		})
		native = promise.Export().(*goja.Promise)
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
		t.Fatal("adoption fixture was not initialized")
	}
	awaitAbortConversion(t, adopting, "thenable adoption did not begin")
	if err := a.Abort(errors.New("adoption canceled")); err != nil {
		t.Fatal(err)
	}
	awaitAbortConversion(t, a.Done(), "adopted result prevented terminal completion")
	if native.State() != goja.PromiseStateRejected {
		t.Fatalf("terminal tracked promise retained adopted pending state %v", native.State())
	}
}
