package gojaeventloop

import (
	"runtime"
	"sync"
	"sync/atomic"

	goeventloop "github.com/joeycumines/go-eventloop"
	"github.com/joeycumines/goja"
)

var abortInterruptProbe = goja.MustCompile("", "", false)

type abortAlgorithm struct {
	callback func()
	cleanup  *abortAlgorithmCleanup
	removed  atomic.Bool
}

type abortAlgorithmCleanup struct {
	state     *abortSignalState
	algorithm *abortAlgorithm
	mu        sync.Mutex
}

type abortSignalDispatch struct {
	state      *abortSignalState
	algorithms []*abortAlgorithm
	completed  bool
}

type abortSignalDispatchState struct {
	adapter        *Adapter
	value          any
	exitingAtStart bool
	panicked       bool
	processExit    bool
	uncatchable    bool
}

// TrackAbortSignal registers callback for signal abort and returns a cleanup
// function that may be called from any goroutine. The signal value must come
// from this adapter's AbortSignal implementation; non-signals return ok=false.
// Callback must not be nil. The returned cleanup is idempotent and may be
// called from any goroutine.
// TrackAbortSignal itself must be called on the bound original Adapter by the
// runtime owner, either under the current logical adapter callback-owner role or
// during exclusive setup before the loop starts. Violating that ownership
// precondition panics.
func (a *Adapter) TrackAbortSignal(signal goja.Value, callback func()) (cleanup func(), aborted bool, ok bool) {
	a.mustOriginalReceiver("TrackAbortSignal")
	if a.state() != adapterStateBound || !a.claimed() {
		panic("goja-eventloop: TrackAbortSignal requires a bound adapter on its runtime owner")
	}
	if callback == nil {
		panic("goja-eventloop: TrackAbortSignal callback must not be nil")
	}
	state, ok := a.abortSignalStateValue(signal)
	if !ok {
		return nil, false, false
	}
	cleanup, aborted = a.addAbortAlgorithm(state, callback)
	runtime.KeepAlive(signal)
	return cleanup, aborted, true
}

func (a *Adapter) addAbortAlgorithm(state *abortSignalState, callback func()) (cleanup func(), aborted bool) {
	if state == nil {
		return nil, false
	}
	algorithm := &abortAlgorithm{callback: callback}
	cleanupState := &abortAlgorithmCleanup{state: state, algorithm: algorithm}
	algorithm.cleanup = cleanupState
	state.mu.Lock()
	if state.aborted {
		state.mu.Unlock()
		return nil, true
	}
	wasObserved := state.observers != 0
	state.algorithms = append(state.algorithms, algorithm)
	state.observers++
	state.mu.Unlock()
	if !wasObserved {
		updateAbortSignalRetention(state)
	}
	return cleanupState.run, false
}

func (cleanup *abortAlgorithmCleanup) run() {
	if cleanup == nil {
		return
	}
	cleanup.mu.Lock()
	state := cleanup.state
	algorithm := cleanup.algorithm
	cleanup.state = nil
	cleanup.algorithm = nil
	cleanup.mu.Unlock()
	removeAbortAlgorithm(state, algorithm)
}

func (algorithm *abortAlgorithm) detachCleanup() {
	if algorithm == nil {
		return
	}
	cleanup := algorithm.cleanup
	algorithm.cleanup = nil
	if cleanup == nil {
		return
	}
	cleanup.mu.Lock()
	cleanup.state = nil
	cleanup.algorithm = nil
	cleanup.mu.Unlock()
}

func removeAbortAlgorithm(state *abortSignalState, target *abortAlgorithm) bool {
	if state == nil || target == nil || target.removed.Swap(true) {
		return false
	}
	target.callback = nil
	target.detachCleanup()
	state.mu.Lock()
	removed := false
	for i, algorithm := range state.algorithms {
		if algorithm == target {
			copy(state.algorithms[i:], state.algorithms[i+1:])
			state.algorithms[len(state.algorithms)-1] = nil
			state.algorithms = state.algorithms[:len(state.algorithms)-1]
			if len(state.algorithms) == 0 {
				state.algorithms = nil
			}
			state.observers--
			removed = true
			break
		}
	}
	unobserved := removed && state.observers == 0 && !state.aborted
	state.mu.Unlock()
	if unobserved {
		updateAbortSignalRetention(state)
	}
	return removed
}

func (a *Adapter) abortSignalState(state *abortSignalState, reason goja.Value) {
	if state == nil {
		return
	}
	if reason == nil {
		reason = a.abortDefaultReason()
	}
	root, dependents, ok := beginAbortSignal(state, reason)
	if !ok {
		return
	}
	dispatches := []*abortSignalDispatch{root}
	seen := map[*abortSignalState]struct{}{state: {}}
	for len(dependents) != 0 {
		dependent := dependents[0]
		dependents = dependents[1:]
		if dependent == nil {
			continue
		}
		if _, exists := seen[dependent]; exists {
			continue
		}
		seen[dependent] = struct{}{}
		dispatch, nested, marked := beginAbortSignal(dependent, reason)
		if !marked {
			continue
		}
		dispatches = append(dispatches, dispatch)
		dependents = append(dependents, nested...)
	}
	a.runAbortSignalDispatches(dispatches)
}

func beginAbortSignal(state *abortSignalState, reason goja.Value) (*abortSignalDispatch, []*abortSignalState, bool) {
	state.mu.Lock()
	if state.aborted {
		state.mu.Unlock()
		return nil, nil, false
	}
	state.aborted = true
	state.reason = reason
	algorithms := state.algorithms
	state.algorithms = nil
	state.observers -= len(algorithms)
	sourceLinks := state.sourceLinks
	state.sourceLinks = nil
	dependentLinks := state.dependentLinks
	state.dependentLinks = nil
	timeout := state.timeout
	state.timeout = nil
	state.mu.Unlock()

	for index, link := range sourceLinks {
		sourceLinks[index] = nil
		unlinkAbortSignal(link)
	}
	dependents := make([]*abortSignalState, 0, len(dependentLinks))
	for index, link := range dependentLinks {
		dependentLinks[index] = nil
		if dependent := activeAbortSignalLinkDependent(link); dependent != nil {
			dependents = append(dependents, dependent)
		}
		unlinkAbortSignal(link)
	}
	if timeout != nil {
		timeout.retained.Store(nil)
		stopAbortTimeoutCleanup(timeout, state)
	}
	return &abortSignalDispatch{state: state, algorithms: algorithms}, dependents, true
}

func (a *Adapter) runAbortSignalDispatches(dispatches []*abortSignalDispatch) {
	state := abortSignalDispatchState{adapter: a, exitingAtStart: a.exiting.Load()}
	completed := false
	defer func() {
		for _, dispatch := range dispatches {
			dispatch.abandon()
		}
		if !completed {
			// A runtime.Goexit from an abort step is unwinding; clear any
			// superseded process.exit interrupt and preserve only true native
			// Go panics (re-panicking a catchable JS exception or uncatchable
			// VM completion above Goexit would enter VM recovery mid-Goexit
			// before Go's runtime.recovery discards it and resumes Goexit).
			if state.panicked && !isCatchableJSPanic(state.value) && !isUncatchableVMPanic(state.value) {
				state.clearSupersededProcessExit()
				panic(state.value)
			}
			if state.processExit {
				a.runtime.ClearInterrupt()
			}
		}
	}()

	for _, dispatch := range dispatches {
		if state.stopped() {
			break
		}
		a.runAbortSignalDispatch(dispatch, &state)
	}
	completed = true
	if state.panicked {
		if a.hostAborted() && isCatchableJSPanic(state.value) {
			if _, err := a.runtime.RunProgram(abortInterruptProbe); err != nil {
				panic(err)
			}
			return
		}
		state.clearSupersededProcessExit()
		panic(state.value)
	}
}

func (a *Adapter) runAbortSignalDispatch(dispatch *abortSignalDispatch, state *abortSignalDispatchState) {
	if dispatch == nil || dispatch.state == nil || dispatch.completed {
		return
	}
	for index, algorithm := range dispatch.algorithms {
		if state.stopped() {
			return
		}
		dispatch.algorithms[index] = nil
		if algorithm == nil || algorithm.removed.Swap(true) {
			continue
		}
		callback := algorithm.callback
		algorithm.callback = nil
		algorithm.detachCleanup()
		if callback != nil {
			state.invokeAlgorithm(callback)
		}
	}
	dispatch.algorithms = nil
	if state.stopped() {
		return
	}
	state.invokeEvent(func() {
		event := goeventloop.NewEvent("abort", goeventloop.EventInit{})
		eventObj := a.wrapEvent(event).(*goja.Object)
		_, eventState := a.eventStateArgument(eventObj)
		a.dispatchJSEvent(dispatch.state.target, eventObj, eventState)
	})
	// The abort event has been dispatched: the signal is aborted, the
	// retention condition has ended, and the JS object must become
	// collectible again (unless something else retains it). Release the
	// object pin only now — the dispatch above required the exact object
	// identity, and a GC between the aborted transition and this point must
	// not sweep it.
	dispatch.state.mu.Lock()
	dispatch.state.retainedObject = nil
	dispatch.state.mu.Unlock()
	dispatch.completed = true
}

func (dispatch *abortSignalDispatch) abandon() {
	if dispatch == nil || dispatch.completed {
		return
	}
	for index, algorithm := range dispatch.algorithms {
		if algorithm != nil && !algorithm.removed.Swap(true) {
			algorithm.callback = nil
			algorithm.detachCleanup()
		}
		dispatch.algorithms[index] = nil
	}
	dispatch.algorithms = nil
	// The dispatch never ran: the aborted state no longer needs its object
	// pin (the abort event will not fire), so release it.
	if dispatch.state != nil {
		dispatch.state.mu.Lock()
		dispatch.state.retainedObject = nil
		dispatch.state.mu.Unlock()
	}
	dispatch.completed = true
	dispatch.state = nil
}

// An exit handler may abort a signal synchronously while exiting is already
// set. A new exit transition, an own exit completion (including nested
// process.exit), irreversible host abort, a stack overflow, or any uncatchable
// listener completion stops remaining dispatches. A TrackAbortSignal algorithm
// panicking a foreign *goja.InterruptedError does not halt the chain (matching
// TestAbortDispatchNonHostInterruptDoesNotHaltChain), though it still supersedes
// an earlier catchable JS exception.
func (state *abortSignalDispatchState) stopped() bool {
	return state.adapter.hostAborted() || state.processExit || state.uncatchable ||
		(!state.exitingAtStart && state.adapter.exiting.Load())
}

func (state *abortSignalDispatchState) invokeAlgorithm(callback func()) {
	state.invoke(callback, false)
}

func (state *abortSignalDispatchState) invokeEvent(callback func()) {
	state.invoke(callback, true)
}

func (state *abortSignalDispatchState) invoke(callback func(), haltOnAnyUncatchable bool) {
	value, panicked := invokeAbortSignalStep(callback)
	if !panicked {
		return
	}
	// Classify every completion even after retaining an earlier failure.
	// Do not clear a VM interrupt here unless a different failure wins when
	// runAbortSignalDispatches unwinds.
	uncatchable := false
	halt := false
	if err, ok := value.(error); ok {
		if state.adapter.ownProcessExit(err) {
			state.processExit = true
			uncatchable = true
			halt = true
		} else if runtimeUncatchableCompletion(err) {
			uncatchable = true
			if haltOnAnyUncatchable || isStackOverflowError(err) {
				halt = true
			}
		}
	}
	if halt {
		state.uncatchable = true
	}
	if !state.panicked || (uncatchable && isCatchableJSPanic(state.value)) {
		state.value = value
		state.panicked = true
	}
}

func isStackOverflowError(err error) bool {
	return visitRuntimeErrors(err, func(err error) bool {
		_, ok := err.(*goja.StackOverflowError)
		return ok
	})
}

func (state *abortSignalDispatchState) clearSupersededProcessExit() {
	if !state.processExit {
		return
	}
	if err, ok := state.value.(error); ok && state.adapter.ownProcessExit(err) {
		return
	}
	state.adapter.runtime.ClearInterrupt()
}

func isCatchableJSPanic(value any) bool {
	switch value.(type) {
	case goja.Value, *goja.Exception:
		return true
	}
	return false
}

func isUncatchableVMPanic(value any) bool {
	err, ok := value.(error)
	return ok && runtimeUncatchableCompletion(err)
}

func invokeAbortSignalStep(callback func()) (value any, panicked bool) {
	completed := false
	defer func() {
		if completed {
			return
		}
		value = recover()
		if value == nil {
			value = new(runtime.PanicNilError)
		}
		panicked = true
	}()
	callback()
	completed = true
	return nil, false
}
