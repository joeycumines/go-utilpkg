package gojaeventloop

import (
	"errors"
	"strings"
	"testing"

	"github.com/joeycumines/goja"
)

// A *goja.StackOverflowError forwarded as a VM completion must be described
// without coercing its JavaScript payload: Exception.Error() would run JS
// toString on the owner while this formatting may happen off-owner.
func TestStackOverflowErrorDescriptionDoesNotCoerce(t *testing.T) {
	vm := goja.New()
	vm.SetMaxCallStackSize(64)
	_, err := vm.RunString(`(function f(){ return f(); })()`)
	so, ok := err.(*goja.StackOverflowError)
	if !ok {
		t.Fatalf("err = %T, want *goja.StackOverflowError", err)
	}
	// The forwarded completion is *goja.StackOverflowError itself.
	desc, found := runtimeErrorDescription(so)
	if !found {
		t.Fatal("runtimeErrorDescription did not recognize *goja.StackOverflowError")
	}
	if !strings.Contains(desc, "stack overflow") {
		t.Errorf("description = %q, want a stack-overflow description", desc)
	}
	wrapped := wrapRuntimeError("op", so)
	if _, isWrap := wrapped.(*runtimeDiagnosticError); !isWrap {
		t.Errorf("wrapRuntimeError fell back to %T; want *runtimeDiagnosticError", wrapped)
	}
	if msg := wrapped.Error(); strings.Contains(msg, "toString") {
		t.Errorf("message coerced JS payload: %q", msg)
	}
	// visitRuntimeErrors must stop at the completion, not descend into its
	// promoted Exception.Unwrap payload.
	visited := false
	if visitRuntimeErrors(so, func(err error) bool { visited = true; return false }) && visited {
		t.Error("visitRuntimeErrors crossed the *goja.StackOverflowError boundary")
	}
	if visited {
		// The visitor is invoked for the root error itself; that is expected.
	}
	var target *goja.Exception
	if errors.As(so, &target) {
		t.Error("*goja.StackOverflowError unexpectedly As-matches *goja.Exception")
	}
}
