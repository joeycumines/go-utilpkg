package gojaeventloop

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/joeycumines/goja"
)

// A native wrapper need not eagerly cache its message as fmt.Errorf does.
// Formatting this wrapper would delegate to a runtime-owned completion.
type lazyRuntimeTestError struct {
	cause error
	calls *atomic.Int32
}

func (e *lazyRuntimeTestError) Error() string { e.calls.Add(1); return e.cause.Error() }
func (e *lazyRuntimeTestError) Unwrap() error { return e.cause }

type interruptionTestStringer struct{ calls *atomic.Int32 }

func (s interruptionTestStringer) String() string { s.calls.Add(1); return "unexpected" }

type interruptionTestError struct{ calls *atomic.Int32 }

func (e interruptionTestError) Error() string { e.calls.Add(1); return "unexpected" }

type interruptionTestFormatter struct{ calls *atomic.Int32 }

func (f interruptionTestFormatter) Format(state fmt.State, verb rune) {
	f.calls.Add(1)
	fmt.Fprint(state, "unexpected")
}

func runtimeInterruption(err error) (interrupted *goja.InterruptedError) {
	visitRuntimeErrors(err, func(err error) bool {
		var ok bool
		interrupted, ok = err.(*goja.InterruptedError)
		return ok
	})
	return interrupted
}

func TestRuntimeDiagnosticPreservesErrorTree(t *testing.T) {
	vm := goja.New()
	var coercions, wrapperCalls atomic.Int32
	if err := vm.Set("coerced", func() { coercions.Add(1) }); err != nil {
		t.Fatal(err)
	}
	_, cause := vm.RunString(`throw { [Symbol.toPrimitive]() { coerced(); return "unsafe"; } }`)
	exception := cause.(*goja.Exception)
	interruptVM := goja.New()
	interruptVM.Interrupt(exception)
	_, interrupted := interruptVM.RunString(`42`)
	sibling := errors.New("additional failure")
	lazy := &lazyRuntimeTestError{cause: interrupted, calls: &wrapperCalls}
	for _, original := range []error{
		interrupted,
		lazy,
		errors.Join(interrupted, sibling),
		errors.Join(sibling, errors.Join(lazy, exception)),
		fmt.Errorf("native context: %w", errors.Join(wrapRuntimeException("caught", exception), sibling)),
	} {
		for _, wrap := range []func(string, error) error{wrapRuntimeError, wrapRuntimeExceptionError} {
			wrapped := wrap("inner operation", original)
			wrapped = wrapRuntimeError("outer operation", wrapped)
			if !errors.Is(wrapped, original) {
				t.Fatalf("lost original error identity: %T", original)
			}
			var got *goja.Exception
			if !errors.As(wrapped, &got) || got != exception {
				t.Fatalf("lost exception: %T", original)
			}
			if wantInterrupt, ok := errors.AsType[*goja.InterruptedError](original); ok {
				var gotInterrupt *goja.InterruptedError
				if !errors.As(wrapped, &gotInterrupt) || gotInterrupt != wantInterrupt {
					t.Fatalf("lost interruption: %T", original)
				}
			}
			if errors.Is(original, sibling) && !errors.Is(wrapped, sibling) {
				t.Fatal("lost joined sibling")
			}
			done := make(chan string, 1)
			go func() { done <- wrapped.Error() }()
			message := <-done
			if !strings.Contains(message, "outer operation") {
				t.Fatalf("lost operation: %q", message)
			}
			if errors.Is(original, sibling) && !strings.Contains(message, sibling.Error()) {
				t.Fatalf("lost native sibling message: %q", message)
			}
		}
	}
	if n := coercions.Load(); n != 0 {
		t.Fatalf("coerced JavaScript %d times", n)
	}
	if n := wrapperCalls.Load(); n != 0 {
		t.Fatalf("formatted unsafe native wrapper %d times", n)
	}
}

func TestRuntimeDiagnosticInterruptionPayloads(t *testing.T) {
	vm := goja.New()
	var calls atomic.Int32
	if err := vm.Set("coerced", func() { calls.Add(1) }); err != nil {
		t.Fatal(err)
	}
	object, err := vm.RunString(`({[Symbol.toPrimitive](){coerced();return "unsafe";}})`)
	if err != nil {
		t.Fatal(err)
	}
	for _, payload := range []struct {
		name     string
		value    any
		contains string
	}{
		{"string", "ordinary interrupt", "ordinary interrupt"},
		{"number", 42, "42"},
		{"nil", nil, "<nil>"},
		{"object", object, "JavaScript value"},
		{"slice", []goja.Value{object}, "[]goja.Value"},
		{"map", map[string]any{"value": object}, "map[string]interface {}"},
		{"struct", struct{ Value goja.Value }{object}, "Go value"},
		{"stringer", interruptionTestStringer{&calls}, "Go value"},
		{"error", interruptionTestError{&calls}, "Go value"},
		{"formatter", interruptionTestFormatter{&calls}, "Go value"},
	} {
		t.Run(payload.name, func(t *testing.T) {
			interruptedVM := goja.New()
			interruptedVM.Interrupt(payload.value)
			_, original := interruptedVM.RunString(`42`)
			wrapped := wrapRuntimeError("payload", original)
			done := make(chan string, 1)
			go func() { done <- wrapped.Error() }()
			if message := <-done; !strings.Contains(message, payload.contains) {
				t.Fatalf("message = %q", message)
			}
		})
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("diagnostics invoked %d payload methods", n)
	}
}

func TestRuntimeCompletionClassificationStopsAtPayload(t *testing.T) {
	a := newBoundAdapterForNode26Test(t)
	vm := a.runtime
	signal := processExitSignal{code: 7}
	caught := vm.Try(func() { panic(vm.NewGoError(signal)) })
	if a.errorValue(wrapRuntimeError("caught", caught)) != caught.Value() {
		t.Fatal("catchable exception lost its JavaScript value")
	}
	interruptedVM := goja.New()
	interruptedVM.Interrupt(caught)
	_, interrupted := interruptedVM.RunString(`42`)
	wrapped := wrapRuntimeError("interrupted", interrupted)
	if _, ok := processExitCode(wrapped); ok {
		t.Fatal("exception payload became process.exit")
	}
	value := a.errorValue(wrapped)
	if value == caught.Value() {
		t.Fatal("interruption became its exception payload")
	}
	native := vm.Try(func() { panic(value) })
	if !errors.Is(native, interrupted) {
		t.Fatal("GoError discarded interruption identity")
	}
	thrown := vm.Try(func() { panic(vm.NewGoError(interrupted)) })
	if runtimeInterruption(wrapRuntimeError("caught", thrown)) != nil {
		t.Fatal("catchable GoError became VM interruption")
	}
	interruptedVM.ClearInterrupt()
	interruptedVM.Interrupt(signal)
	_, exit := interruptedVM.RunString(`42`)
	if code, ok := processExitCode(wrapRuntimeError("exit", exit)); !ok || code != 7 {
		t.Fatalf("lost process.exit: (%d,%t)", code, ok)
	}
}

func TestRuntimeDiagnosticUnwrapIsNativeOnly(t *testing.T) {
	vm := goja.New()
	sentinel := errors.New("native cause")
	obj := vm.NewGoError(sentinel)
	var reads atomic.Int32
	getter := vm.ToValue(func(goja.FunctionCall) goja.Value { reads.Add(1); return vm.ToValue(sentinel) })
	if err := obj.DefineAccessorProperty("value", getter, nil, goja.FLAG_TRUE, goja.FLAG_FALSE); err != nil {
		t.Fatal(err)
	}
	cause := vm.Try(func() { panic(obj) })
	interruptedVM := goja.New()
	interruptedVM.Interrupt(cause)
	_, original := interruptedVM.RunString(`42`)
	wrapped := wrapRuntimeError("native unwrap", original)
	done := make(chan bool, 1)
	go func() { done <- errors.Is(wrapped, sentinel) }()
	if !<-done {
		t.Fatal("lost native cause identity")
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("Unwrap read %d JS properties", n)
	}
}

func TestHostAbortJoinedFailureRemainsObservable(t *testing.T) {
	request := &adapterAbort{cause: errors.New("abort")}
	vm := goja.New()
	vm.Interrupt(request)
	_, interrupted := vm.RunString(`42`)
	var a Adapter
	a.hostAbort.Store(request)
	if terminal, report := a.handleRuntimeControl(wrapRuntimeError("abort", errors.Join(interrupted))); !terminal || report {
		t.Fatal("pure cancellation not recognized")
	}
	sibling := errors.New("real failure")
	joined := wrapRuntimeError("joined", errors.Join(interrupted, sibling))
	if terminal, report := a.handleRuntimeControl(joined); !terminal || !report {
		t.Fatal("joined real failure suppressed")
	}
	if !errors.Is(joined, sibling) {
		t.Fatal("joined failure lost")
	}
}

func TestNativeErrorWrappingIsUnchanged(t *testing.T) {
	var calls atomic.Int32
	native := &lazyRuntimeTestError{cause: errors.New("native"), calls: &calls}
	for _, original := range []error{native, errors.Join(native, errors.New("sibling"))} {
		if got := wrapRuntimeExceptionError("native", original); got != original {
			t.Fatal("exception-only wrapping changed a native error")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("native no-op wrapping formatted errors")
	}
	wrapped := wrapRuntimeError("native", native)
	if !errors.Is(wrapped, native) || wrapped.Error() != "goja-eventloop: native: native" {
		t.Fatal("ordinary native wrapping changed")
	}
}

// opaqueRuntimeTestError exposes an exception only through its As method, like
// runtimeExceptionError, while its message delegates to the exception.
type opaqueRuntimeTestError struct{ exception *goja.Exception }

func (e *opaqueRuntimeTestError) Error() string { return e.exception.Error() }
func (e *opaqueRuntimeTestError) As(target any) bool {
	exception, ok := target.(**goja.Exception)
	if ok {
		*exception = e.exception
	}
	return ok
}

func TestRuntimeDiagnosticOpaqueExceptions(t *testing.T) {
	a := newBoundAdapterForNode26Test(t)
	vm := a.runtime
	var coercions atomic.Int32
	if err := vm.Set("coerced", func() { coercions.Add(1) }); err != nil {
		t.Fatal(err)
	}
	_, cause := vm.RunString(`throw { toString() { coerced(); return "unsafe"; } }`)
	exception := cause.(*goja.Exception)
	for _, original := range []error{
		exception,
		wrapRuntimeException("inner operation", exception),
		&opaqueRuntimeTestError{exception: exception},
	} {
		wrapped := wrapRuntimeError("outer operation", original)
		if message := wrapped.Error(); !strings.Contains(message, "outer operation") || strings.Contains(message, "unsafe") {
			t.Fatalf("%T message = %q", original, message)
		}
		if a.errorValue(wrapped) != exception.Value() {
			t.Fatalf("%T lost its JavaScript value", original)
		}
	}
	if n := coercions.Load(); n != 0 {
		t.Fatalf("coerced JavaScript %d times", n)
	}
	sentinel := errors.New("native cause")
	thrown := vm.Try(func() { panic(vm.NewGoError(sentinel)) })
	if errors.Is(wrapRuntimeError("direct", thrown), sentinel) {
		t.Fatal("direct exception wrapper is no longer opaque")
	}
}

func TestRuntimeInterruptionInsideJoin(t *testing.T) {
	vm := goja.New()
	vm.Interrupt("stop")
	_, interrupted := vm.RunString(`42`)
	other := errors.New("other")
	for _, joined := range []error{
		errors.Join(interrupted, other),
		errors.Join(other, interrupted),
		fmt.Errorf("context: %w", errors.Join(other, interrupted)),
	} {
		if error(runtimeInterruption(joined)) != interrupted {
			t.Fatalf("join hid the interruption: %v", joined)
		}
	}
	throwingVM := goja.New()
	thrown := throwingVM.Try(func() { panic(throwingVM.NewGoError(interrupted)) })
	if runtimeInterruption(errors.Join(thrown, other)) != nil {
		t.Fatal("joined exception payload became an interruption")
	}
}

// Process-exit recognition must not depend on sibling order, and an interruption
// caused by another runtime's exit is not this runtime's exit request.
func TestProcessExitCodeCompletionBoundary(t *testing.T) {
	inner := goja.New()
	inner.Interrupt(processExitSignal{code: 7})
	_, exit := inner.RunString(`42`)
	for _, joined := range []error{errors.Join(exit, errors.New("other")), errors.Join(errors.New("other"), exit)} {
		if code, ok := processExitCode(joined); !ok || code != 7 {
			t.Fatalf("process exit = (%d,%t)", code, ok)
		}
	}
	outer := goja.New()
	outer.Interrupt(exit)
	_, forwarded := outer.RunString(`42`)
	if _, ok := processExitCode(forwarded); ok {
		t.Fatal("foreign interruption cause became process.exit")
	}
}

// A native helper that forwards a nested completion must keep an interruption
// uncatchable, even when the interruption was caused by an exception.
func TestNativeForwardingKeepsInterruption(t *testing.T) {
	a := newBoundAdapterForNode26Test(t)
	vm := a.runtime
	_, cause := goja.New().RunString(`throw new Error("interrupt cause")`)
	for _, reason := range []any{cause, "plain"} {
		if err := vm.Set("interrupt", func() { vm.Interrupt(reason) }); err != nil {
			t.Fatal(err)
		}
		_, err := vm.RunString(`AbortSignal.any({ [Symbol.iterator]() { interrupt(); for (;;) {} } })`)
		vm.ClearInterrupt()
		interrupted, ok := err.(*goja.InterruptedError)
		if !ok || interrupted.Value() != reason {
			t.Fatalf("forwarded completion = %T, want the interruption", err)
		}
	}
}

// An interruption joined beside an exception stays uncatchable regardless of
// sibling order; the exception must not convert the tree into a catchable throw.
func TestNativeForwardingJoinedUncatchableTakesPrecedence(t *testing.T) {
	a := newBoundAdapterForNode26Test(t)
	_, exception := a.runtime.RunString(`throw new Error("catchable")`)
	if exception == nil {
		t.Fatal("expected an exception")
	}
	foreign := goja.New()
	foreign.Interrupt("uncatchable")
	_, interrupted := foreign.RunString(`42`)
	if _, ok := interrupted.(*goja.InterruptedError); !ok {
		t.Fatalf("interrupted = %T, want *goja.InterruptedError", interrupted)
	}
	for _, joined := range []error{errors.Join(exception, interrupted), errors.Join(interrupted, exception)} {
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			a.panicJSException(joined)
		}()
		if recovered != any(interrupted) {
			t.Errorf("panicJSException(%v) forwarded %T, want the interruption", joined, recovered)
		}
	}
}

type opaqueUnwrappingTestError struct {
	exception *goja.Exception
	cause     error
}

func (e *opaqueUnwrappingTestError) Error() string { return "opaque wrapper" }
func (e *opaqueUnwrappingTestError) Unwrap() error { return e.cause }
func (e *opaqueUnwrappingTestError) As(target any) bool {
	exception, ok := target.(**goja.Exception)
	if ok {
		*exception = e.exception
	}
	return ok
}

// An opaque error exposing a *goja.Exception via As must be treated as a leaf
// completion even if it also implements Unwrap returning a control signal.
func TestOpaqueExceptionWithUnwrapDoesNotExposeControlPayload(t *testing.T) {
	a := newBoundAdapterForNode26Test(t)
	vm := a.runtime
	signal := processExitSignal{adapter: a, code: 7}
	caught := vm.Try(func() { panic(vm.NewGoError(signal)) })
	if caught == nil {
		t.Fatal("expected caught exception")
	}
	wrapped := &opaqueUnwrappingTestError{exception: caught, cause: signal}
	if onlyRuntimeErrors(wrapped, func(err error) bool {
		s, ok := processExitCompletion(err)
		return ok && s.adapter == a
	}) {
		t.Fatal("onlyRuntimeErrors unwrapped past an opaque JS exception into processExitSignal")
	}
	if a.ownProcessExit(wrapped) {
		t.Fatal("ownProcessExit unwrapped past an opaque JS exception into processExitSignal")
	}
	if terminal, report := a.handleRuntimeControl(wrapped); terminal || report {
		t.Fatalf("handleRuntimeControl = (%t, %t), want (false, false)", terminal, report)
	}
}
