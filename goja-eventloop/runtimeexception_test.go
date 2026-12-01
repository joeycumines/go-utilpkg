package gojaeventloop

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/joeycumines/goja"
)

func TestRuntimeErrorWrappingPreservesInterruption(t *testing.T) {
	causeRuntime := goja.New()
	var coercions atomic.Int32
	if err := causeRuntime.Set("coerced", func() { coercions.Add(1) }); err != nil {
		t.Fatal(err)
	}
	_, causeErr := causeRuntime.RunString(`throw {
		[Symbol.toPrimitive]() { coerced(); return "unexpected coercion"; }
	};`)
	exception, ok := causeErr.(*goja.Exception)
	if !ok || exception == nil {
		t.Fatalf("exception fixture = %T", causeErr)
	}
	for _, cause := range []struct {
		name  string
		value any
	}{
		{name: "exception", value: exception},
		{name: "wrapped_exception", value: wrapRuntimeException("wrapped cause", exception)},
		{name: "javascript_value", value: exception.Value()},
		{name: "native_reason", value: "ordinary interrupt"},
	} {
		t.Run(cause.name, func(t *testing.T) {
			vm := goja.New()
			vm.Interrupt(cause.value)
			_, original := vm.RunString(`42`)
			interrupted, ok := original.(*goja.InterruptedError)
			if !ok || interrupted == nil {
				t.Fatalf("interruption fixture = %T", original)
			}
			for _, wrap := range []func(string, error) error{wrapRuntimeError, wrapRuntimeExceptionError} {
				wrapped := wrap("inner operation", original)
				wrapped = wrapRuntimeError("outer operation", wrapped)
				var extracted *goja.InterruptedError
				if !errors.As(wrapped, &extracted) || extracted != interrupted {
					t.Fatal("runtime wrapping discarded the VM interruption")
				}
				if extracted.Value() != cause.value {
					t.Fatal("runtime wrapping replaced the interruption cause")
				}
				if !errors.Is(wrapped, original) {
					t.Fatal("runtime wrapping discarded the original error identity")
				}
				// Diagnostic formatting may run away from the runtime owner.
				formatted := make(chan string, 1)
				go func() { formatted <- wrapped.Error() }()
				message := <-formatted
				if !strings.Contains(message, "outer operation") {
					t.Fatalf("diagnostic lost operation: %q", message)
				}
				if cause.name == "native_reason" && !strings.Contains(message, "ordinary interrupt") {
					t.Fatalf("diagnostic lost native interrupt reason: %q", message)
				}
				if got := coercions.Load(); got != 0 {
					t.Fatalf("runtime error wrapping or formatting coerced JavaScript %d times", got)
				}
			}
			// A script throwing a GoError that happens to contain an interrupt
			// still produced a catchable exception, not a VM control signal.
			vm.ClearInterrupt()
			thrown := vm.NewGoError(wrapRuntimeError("native interruption", interrupted))
			caught := vm.Try(func() { panic(thrown) })
			wrapped := wrapRuntimeError("thrown interrupt", caught)
			if runtimeInterruption(wrapped) != nil {
				t.Fatal("thrown GoError was mistaken for a VM interruption")
			}
			var retained *goja.Exception
			if !errors.As(wrapped, &retained) || retained != caught {
				t.Fatal("runtime wrapping lost the catchable exception")
			}
		})
	}
}

func TestRuntimeExceptionErrorDoesNotUnwrapOffOwner(t *testing.T) {
	runtime := goja.New()
	sentinel := errors.New("sentinel")
	thrown := runtime.NewGoError(sentinel)
	var valueReads atomic.Int32
	getter := runtime.ToValue(func(goja.FunctionCall) goja.Value {
		valueReads.Add(1)
		return runtime.ToValue(sentinel)
	})
	if err := thrown.DefineAccessorProperty("value", getter, nil, goja.FLAG_TRUE, goja.FLAG_FALSE); err != nil {
		t.Fatal(err)
	}

	exception := runtime.Try(func() { panic(thrown) })
	if exception == nil || exception.Value() != thrown {
		t.Fatal("runtime did not preserve the exact thrown GoError")
	}
	if _, ok := processExitCode(exception); ok {
		t.Fatal("Goja exception was mistaken for the native process-exit sentinel")
	}
	if got := valueReads.Load(); got != 0 {
		t.Fatalf("processExitCode read Goja exception value %d times", got)
	}
	err := wrapRuntimeException("test operation", exception)
	if got := err.Error(); got != "goja-eventloop: test operation: JavaScript exception" {
		t.Fatalf("Error() = %q", got)
	}
	var extracted *goja.Exception
	if !errors.As(err, &extracted) || extracted != exception {
		t.Fatal("errors.As did not preserve the exact Goja exception")
	}

	result := make(chan bool, 1)
	go func() { result <- errors.Is(err, sentinel) }()
	if <-result {
		t.Fatal("runtime exception wrapper unexpectedly unwraps the thrown Go value")
	}
	if got := valueReads.Load(); got != 0 {
		t.Fatalf("errors.Is read Goja exception value %d times off-owner", got)
	}
}

func TestOwnerAPIInternalDataPropertiesBypassPrototypeSetters(t *testing.T) {
	tests := []struct {
		name     string
		script   string
		expected string
	}{
		{
			name: "invalid callback error code",
			script: `
				let setterCalls = 0;
				Object.defineProperty(TypeError.prototype, "code", {
					set() { setterCalls++; throw new Error("prototype setter called"); }, configurable: true
				});
				let error;
				try { queueMicrotask(1); } catch (caught) { error = caught; }
				const descriptor = Object.getOwnPropertyDescriptor(error, "code");
				[error.name, error.code, setterCalls, descriptor.writable,
				 descriptor.enumerable, descriptor.configurable].join(":");
			`,
			expected: "TypeError:ERR_INVALID_ARG_TYPE:0:true:true:true",
		},
		{
			name: "Performance toJSON result",
			script: `
				let setterCalls = 0;
				Object.defineProperty(Object.prototype, "timeOrigin", {
					set() { setterCalls++; throw new Error("prototype setter called"); }, configurable: true
				});
				const result = performance.toJSON();
				const descriptor = Object.getOwnPropertyDescriptor(result, "timeOrigin");
				[setterCalls, typeof descriptor.value, descriptor.writable,
				 descriptor.enumerable, descriptor.configurable].join(":");
			`,
			expected: "0:number:true:true:true",
		},
		{
			name: "process exit type error code",
			script: `
				let setterCalls = 0;
				Object.defineProperty(TypeError.prototype, "code", {
					set() { setterCalls++; throw new Error("prototype setter called"); }, configurable: true
				});
				let error;
				try { process.exit("invalid"); } catch (caught) { error = caught; }
				const descriptor = Object.getOwnPropertyDescriptor(error, "code");
				[error.name, error.code, setterCalls, descriptor.writable,
				 descriptor.enumerable, descriptor.configurable].join(":");
			`,
			expected: "TypeError:ERR_INVALID_ARG_TYPE:0:true:true:true",
		},
		{
			name: "process exit range error code",
			script: `
				let setterCalls = 0;
				Object.defineProperty(RangeError.prototype, "code", {
					set() { setterCalls++; throw new Error("prototype setter called"); }, configurable: true
				});
				let error;
				try { process.exit(1.5); } catch (caught) { error = caught; }
				const descriptor = Object.getOwnPropertyDescriptor(error, "code");
				[error.name, error.code, setterCalls, descriptor.writable,
				 descriptor.enumerable, descriptor.configurable].join(":");
			`,
			expected: "RangeError:ERR_OUT_OF_RANGE:0:true:true:true",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			adapter := newBoundAdapterForNode26Test(t)
			value, err := adapter.runtime.RunString(test.script)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := value.String(), test.expected; got != want {
				t.Fatalf("owner API exception result = %q, want %q", got, want)
			}
		})
	}
}
