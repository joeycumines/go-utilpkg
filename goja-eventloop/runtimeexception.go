package gojaeventloop

import (
	"fmt"
	"strings"

	"github.com/joeycumines/goja"
)

// runtimeExceptionError preserves a Goja exception for errors.As without
// coercing its thrown value while formatting the surrounding Go error.
// Exception.Error may execute JavaScript ToPrimitive on object values.
type runtimeExceptionError struct {
	exception *goja.Exception
	operation string
}

func (e *runtimeExceptionError) Error() string {
	if e == nil {
		return "goja-eventloop: JavaScript exception"
	}
	return "goja-eventloop: " + e.operation + ": JavaScript exception"
}

func (e *runtimeExceptionError) As(target any) bool {
	exception, ok := target.(**goja.Exception)
	if !ok || e == nil || e.exception == nil {
		return false
	}
	*exception = e.exception
	return true
}

func wrapRuntimeException(operation string, exception *goja.Exception) error {
	if exception == nil {
		return nil
	}
	return &runtimeExceptionError{operation: operation, exception: exception}
}

// runtimeDiagnosticError retains the entire native error tree, rather than
// replacing it with the first Exception found in an interruption's cause or a
// joined sibling. Its message is captured on the owner without formatting any
// Goja value. The declared Goja dependency's Exception.Unwrap reads native state
// only, so retaining the original tree is also safe for errors.Is/As off-owner.
type runtimeDiagnosticError struct {
	cause     error
	operation string
	message   string
}

func (e *runtimeDiagnosticError) Error() string {
	return "goja-eventloop: " + e.operation + ": " + e.message
}

func (e *runtimeDiagnosticError) Unwrap() error { return e.cause }

// visitRuntimeErrors walks native wrappers and joins, but never crosses a VM
// completion into its payload. An InterruptedError caused by an Exception is
// still an interruption; a thrown GoError containing one is still an exception.
func visitRuntimeErrors(err error, visit func(error) bool) bool {
	if err == nil {
		return false
	}
	if visit(err) {
		return true
	}
	switch err.(type) {
	case *goja.Exception, *goja.InterruptedError, *goja.StackOverflowError, *runtimeExceptionError:
		return false
	}
	if runtimeExceptionCompletion(err) != nil {
		return false
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		for _, child := range wrapped.Unwrap() {
			if visitRuntimeErrors(child, visit) {
				return true
			}
		}
	case interface{ Unwrap() error }:
		return visitRuntimeErrors(wrapped.Unwrap(), visit)
	}
	return false
}

// onlyRuntimeErrors requires every non-nil leaf of a native error tree to
// match. Like visitRuntimeErrors, a VM completion is a leaf: its payload is
// data, even when it implements error. Empty wrappers are not completions.
func onlyRuntimeErrors(err error, match func(error) bool) bool {
	if err == nil {
		return false
	}
	if match(err) {
		return true
	}
	switch err.(type) {
	case *goja.Exception, *goja.InterruptedError, *goja.StackOverflowError, *runtimeExceptionError:
		return false
	}
	if runtimeExceptionCompletion(err) != nil {
		return false
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		found := false
		for _, child := range wrapped.Unwrap() {
			if child == nil {
				continue
			}
			if !onlyRuntimeErrors(child, match) {
				return false
			}
			found = true
		}
		return found
	case interface{ Unwrap() error }:
		return onlyRuntimeErrors(wrapped.Unwrap(), match)
	}
	return false
}

// runtimeUncatchableCompletion reports whether err contains an uncatchable VM
// completion, without crossing a completion into its payload.
func runtimeUncatchableCompletion(err error) bool {
	return visitRuntimeErrors(err, func(err error) bool {
		switch err.(type) {
		case *goja.InterruptedError, *goja.StackOverflowError:
			return true
		}
		return false
	})
}

// runtimeExceptionCompletion returns the exception that err itself represents,
// including one exposed by an opaque wrapper's As method. It does not unwrap.
func runtimeExceptionCompletion(err error) *goja.Exception {
	switch e := err.(type) {
	case *goja.Exception:
		return e
	case interface{ As(any) bool }:
		var exception *goja.Exception
		if e.As(&exception) {
			return exception
		}
	}
	return nil
}

// runtimeErrorDescription reports whether this tree contains a VM completion.
// Unknown native wrapper messages cannot safely be formatted around such a
// completion: a custom Error method may delegate to Exception.Error. Describe
// those wrappers by type instead, while keeping their identity in cause.
func runtimeErrorDescription(err error) (string, bool) {
	switch e := err.(type) {
	case *runtimeDiagnosticError:
		return e.message, true
	case *runtimeExceptionError:
		return "JavaScript exception", true
	case *goja.Exception:
		return "JavaScript exception", true
	case *goja.InterruptedError:
		return "JavaScript interrupted: " + interruptionCauseDescription(e.Value()), true
	case *goja.StackOverflowError:
		return "JavaScript stack overflow", true
	}
	if runtimeExceptionCompletion(err) != nil {
		return fmt.Sprintf("%T: JavaScript exception", err), true
	}
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		children := e.Unwrap()
		messages := make([]string, len(children))
		hasRuntime := false
		for i, child := range children {
			message, found := runtimeErrorDescription(child)
			messages[i] = message
			hasRuntime = hasRuntime || found
		}
		if !hasRuntime {
			return "", false
		}
		result := messages[:0]
		for i, child := range children {
			if child == nil {
				continue
			}
			message := messages[i]
			if message == "" {
				message = child.Error()
			}
			result = append(result, message)
		}
		return strings.Join(result, "\n"), true
	case interface{ Unwrap() error }:
		if message, found := runtimeErrorDescription(e.Unwrap()); found {
			return fmt.Sprintf("%T: %s", err, message), true
		}
	}
	return "", false
}

// Interrupt accepts any Go value. fmt would recursively call methods on values
// inside containers, so only built-in scalar causes are rendered. Errors and
// other host payloads retain their identity but are described by type, without
// invoking Error, String, Format, reflection getters, or JavaScript coercion.
func interruptionCauseDescription(cause any) string {
	switch cause.(type) {
	case nil, string, bool,
		int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, uintptr,
		float32, float64, complex64, complex128:
		return fmt.Sprint(cause)
	case goja.Value:
		return "JavaScript value"
	default:
		return fmt.Sprintf("Go value (%T)", cause)
	}
}

func wrapRuntimeExceptionError(operation string, err error) error {
	switch e := err.(type) {
	case *goja.Exception:
		return wrapRuntimeException(operation, e)
	case *runtimeExceptionError:
		if e == nil || e.exception == nil {
			return err
		}
		return wrapRuntimeException(operation, e.exception)
	}
	if message, found := runtimeErrorDescription(err); found {
		return &runtimeDiagnosticError{cause: err, operation: operation, message: message}
	}
	return err
}

func wrapRuntimeValue(runtime *goja.Runtime, operation string, value goja.Value) error {
	if runtime == nil {
		return &runtimeExceptionError{operation: operation}
	}
	if value == nil {
		value = goja.Undefined()
	}
	exception := runtime.Try(func() { panic(value) })
	if exception == nil {
		return &runtimeExceptionError{operation: operation}
	}
	return wrapRuntimeException(operation, exception)
}

func wrapRuntimeError(operation string, err error) error {
	err = wrapRuntimeExceptionError(operation, err)
	switch err.(type) {
	case nil, *runtimeExceptionError, *runtimeDiagnosticError:
		return err
	}
	return fmt.Errorf("goja-eventloop: %s: %w", operation, err)
}
