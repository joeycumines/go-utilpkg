package gojaeventloop

import (
	"errors"
	"fmt"

	"github.com/joeycumines/goja"
)

// runtimeExceptionError preserves a Goja exception for errors.As without
// coercing its thrown value while formatting the surrounding Go error.
// Exception.Error may execute JavaScript ToPrimitive on object values.
type runtimeExceptionError struct {
	exception *goja.Exception
	operation string
}

// runtimeInterruptedError retains the control signal instead of extracting an
// Exception from its cause. Formatting a Goja-owned cause must also stay outside
// the interpreter, just as it does for a catchable exception.
type runtimeInterruptedError struct {
	interrupted *goja.InterruptedError
	operation   string
}

func (e *runtimeInterruptedError) Error() string {
	reason := e.interrupted.Value()
	if err, ok := reason.(error); ok {
		reason = wrapRuntimeExceptionError("interrupt cause", err)
	} else if _, ok := reason.(goja.Value); ok {
		reason = "JavaScript value"
	}
	return fmt.Sprintf("goja-eventloop: %s: JavaScript interrupted: %v", e.operation, reason)
}

func (e *runtimeInterruptedError) Unwrap() error { return e.interrupted }

// runtimeInterruption stops at the first Goja boundary. An interruption's
// native cause can itself be an Exception, and a thrown GoError can contain an
// InterruptedError; neither changes which kind of completion the VM produced.
func runtimeInterruption(err error) *goja.InterruptedError {
	for err != nil {
		switch cause := err.(type) {
		case *goja.InterruptedError:
			return cause
		case *goja.Exception, *runtimeExceptionError:
			return nil
		}
		err = errors.Unwrap(err)
	}
	return nil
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

func wrapRuntimeExceptionError(operation string, err error) error {
	if err == nil {
		return nil
	}
	if interrupted := runtimeInterruption(err); interrupted != nil {
		return &runtimeInterruptedError{operation: operation, interrupted: interrupted}
	}
	if exception, ok := errors.AsType[*goja.Exception](err); ok {
		return wrapRuntimeException(operation, exception)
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
	case nil, *runtimeExceptionError, *runtimeInterruptedError:
		return err
	}
	return fmt.Errorf("goja-eventloop: %s: %w", operation, err)
}
