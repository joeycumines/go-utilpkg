package gojaeventloop

import "github.com/joeycumines/goja"

// runHostOperation is the outer completion boundary for native loop callbacks
// that enter JavaScript. Unlike Goja callables, direct value operations can
// panic with an uncatchable VM completion, which Runtime.Try does not catch.
// Return those completions for the adapter's error policy; ordinary native
// panics and runtime.Goexit retain the event loop's callback contract.
func (a *Adapter) runHostOperation(fn func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			completion, ok := recovered.(error)
			if !ok || !runtimeUncatchableCompletion(completion) {
				panic(recovered)
			}
			err = completion
		}
	}()
	if exception := a.runtime.Try(func() { err = fn() }); exception != nil {
		err = exception
	}
	return
}

func processExitCode(err error) (code int, ok bool) {
	signal, ok := processExitSignalOf(err)
	return signal.code, ok
}

func processExitSignalOf(err error) (signal processExitSignal, ok bool) {
	visitRuntimeErrors(err, func(err error) bool {
		signal, ok = processExitCompletion(err)
		return ok
	})
	return
}

func processExitCompletion(err error) (processExitSignal, bool) {
	// process.exit publishes this exact native payload. Do not search an
	// arbitrary interrupt cause or a catchable GoError for control signals.
	if interrupted, ok := err.(*goja.InterruptedError); ok {
		err, _ = interrupted.Value().(error)
	}
	signal, ok := err.(processExitSignal)
	return signal, ok
}

// ownProcessExit reports whether err carries this adapter's process.exit
// request, rather than one forwarded from another adapter's runtime.
func (a *Adapter) ownProcessExit(err error) bool {
	return visitRuntimeErrors(err, func(err error) bool {
		signal, ok := processExitCompletion(err)
		return ok && signal.adapter == a
	})
}

// handleRuntimeControl separates terminal control from diagnostic suppression.
// An own exit ends dispatch even when joined with a failure; only trees made
// entirely of this adapter's exit/abort completions can be suppressed. Keep
// the original tree for reporting so native wrappers and siblings survive.
func (a *Adapter) handleRuntimeControl(err error) (terminal, report bool) {
	exit := a.ownProcessExit(err)
	request := a.hostAbort.Load()
	if !exit && request == nil {
		return false, false
	}
	if exit {
		a.runtime.ClearInterrupt()
	}
	return true, err != nil && !onlyRuntimeErrors(err, func(err error) bool {
		if signal, ok := processExitCompletion(err); ok {
			return signal.adapter == a
		}
		interrupted, ok := err.(*goja.InterruptedError)
		return ok && request != nil && interrupted.Value() == request
	})
}
