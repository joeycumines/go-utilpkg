package gojaeventloop

import (
	"testing"
	"time"

	"github.com/joeycumines/goja"
)

func TestAdapterAbort_UnhandledRejectionFormatting(t *testing.T) {
	a, records := newFormattingHostBoundaryAdapter(t)
	entered := make(chan struct{})
	initialized := make(chan error, 1)
	if err := a.Submit(func(vm *goja.Runtime) {
		if err := vm.Set("formattingEntered", func() { close(entered) }); err != nil {
			initialized <- err
			return
		}
		// The prototype constructor has an accessor descriptor with no own
		// value property. Inspecting that descriptor reaches the inherited
		// getter while formatting an ordinary public Promise rejection.
		_, err := vm.RunString(`
			process.exitCode = 37;
			const prototype = Object.create(null);
			Object.defineProperty(prototype, "constructor", {
				get() { return Object; },
			});
			Object.defineProperty(Object.prototype, "value", {
				get() { formattingEntered(); for (;;) {} },
			});
			Promise.reject(Object.create(prototype));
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
		t.Fatal("rejection fixture was not initialized")
	}
	awaitHostAbort(t, entered, "unhandled rejection formatting")
	cause := new(hostBoundaryAbortCause)
	if err := a.Abort(cause); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, a.Done(), "aborted unhandled rejection formatting")
	if calls := cause.calls.Load(); calls != 0 {
		t.Errorf("diagnostics called the abort cause's Error method %d times", calls)
	}
	if code, set := a.ExitCode(); !set || code != 37 {
		t.Errorf("host abort changed script exit status to (%d, %t)", code, set)
	}
	select {
	case record := <-records:
		t.Errorf("aborted rejection formatting emitted a diagnostic: %q / %q", record.component, record.message)
	default:
	}
}
