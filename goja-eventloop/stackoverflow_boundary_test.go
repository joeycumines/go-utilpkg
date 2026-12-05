package gojaeventloop

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/joeycumines/goja"
)

// A *goja.StackOverflowError forwarded as a VM completion must be described
// without coercing its JavaScript payload: Exception.Error() would run JS
// toString on the owner while this formatting may happen off-owner.
func TestStackOverflowErrorDescriptionDoesNotCoerce(t *testing.T) {
	vm := goja.New()
	var coercions atomic.Int32
	if err := vm.Set("coerced", func() { coercions.Add(1) }); err != nil {
		t.Fatal(err)
	}
	vm.SetMaxCallStackSize(64)
	_, err := vm.RunString(`
		RangeError.prototype.toString = Error.prototype.toString = Object.prototype.toString = function() {
			coerced();
			return "unsafe";
		};
		(function f(){ return f(); })();
	`)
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
	formatted := make(chan string, 1)
	go func() { formatted <- wrapped.Error() }()
	if msg := <-formatted; !strings.Contains(msg, "JavaScript stack overflow") || strings.Contains(msg, "unsafe") {
		t.Errorf("unexpected diagnostic message: %q", msg)
	}
	if n := coercions.Load(); n != 0 {
		t.Errorf("stack-overflow diagnostic coerced JS payload %d times", n)
	}
	// visitRuntimeErrors must visit only the completion itself, not descend
	// into its promoted Exception.Unwrap payload.
	var visited []error
	visitRuntimeErrors(so, func(err error) bool {
		visited = append(visited, err)
		return false
	})
	if len(visited) != 1 || visited[0] != error(so) {
		t.Errorf("visitRuntimeErrors visited %v, want only the *goja.StackOverflowError", visited)
	}
	if !runtimeUncatchableCompletion(so) {
		t.Error("runtimeUncatchableCompletion did not recognize *goja.StackOverflowError")
	}
	if _, ok := errors.AsType[*goja.Exception](so); ok {
		t.Error("*goja.StackOverflowError unexpectedly As-matches *goja.Exception")
	}
}
