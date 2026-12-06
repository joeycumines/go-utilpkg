package gojaeventloop

import (
	"runtime"
	"time"
	"weak"

	"github.com/joeycumines/goja"
)

type adapterTimerRegistry struct {
	states map[weak.Pointer[adapterTimer]]struct{}
}

type adapterTimerCleanup struct {
	adapter weak.Pointer[Adapter]
	state   weak.Pointer[adapterTimer]
}

func newAdapterTimerRegistry() *adapterTimerRegistry {
	return &adapterTimerRegistry{states: make(map[weak.Pointer[adapterTimer]]struct{})}
}

func cleanupAdapterTimerRegistration(token adapterTimerCleanup) {
	adapter := token.adapter.Value()
	if adapter == nil {
		return
	}
	adapter.timersMu.Lock()
	delete(adapter.timerRegistry.states, token.state)
	adapter.timersMu.Unlock()
}

func (a *Adapter) registerTimerState(state *adapterTimer) bool {
	if a == nil || state == nil {
		return false
	}
	pointer := weak.Make(state)
	a.timersMu.Lock()
	if a.exiting.Load() {
		retireTimerState(state)
		a.timersMu.Unlock()
		return false
	}
	a.timerRegistry.states[pointer] = struct{}{}
	a.timersMu.Unlock()
	if !state.cleanupSet.CompareAndSwap(false, true) {
		return true
	}
	runtime.AddCleanup(state, cleanupAdapterTimerRegistration, adapterTimerCleanup{
		adapter: weak.Make(a),
		state:   pointer,
	})
	if hooks := a.timerBackendHooks; hooks != nil && hooks.afterCleanupRegistration != nil {
		hooks.afterCleanupRegistration()
	}
	return true
}

func retireTimerState(state *adapterTimer) *adapterTimerPayload {
	if state == nil {
		return nil
	}
	state.canceled.Store(true)
	state.active.Store(false)
	state.executing.Store(false)
	state.refed.Store(false)
	return state.payload.Swap(nil)
}

var timerRootNames = [...]string{
	"knownTimersById", "timerListMap", "timerListQueue",
	"immediateHead", "immediateTail", "immediateOutstanding", "immediatePrevious",
}

// retireTimerRoots severs private retention without executing JavaScript.
// Each cell was sealed as a writable own data property at Bind; the object is
// inaccessible to scripts. Redefinition cannot invoke user accessors or traps.
func (a *Adapter) retireTimerRoots() {
	if a.timerRoots == nil {
		return
	}
	for _, name := range timerRootNames {
		if err := a.timerRoots.DefineDataProperty(name, goja.Null(), goja.FLAG_TRUE, goja.FLAG_FALSE, goja.FLAG_FALSE); err != nil {
			panic("goja-eventloop: invalid private timer root: " + name)
		}
	}
}

// terminateCleanup runs as the terminal runtime owner. Ordinary completion
// clears observable timer fields. Register native finalization before any
// settlement observer or timer accessor can unwind through panic or Goexit;
// the loop still owns reporting that original native completion.
func (a *Adapter) terminateCleanup() {
	if a == nil {
		return
	}
	a.exiting.Store(true)
	timersCleared := false
	defer func() { a.finalizeTerminalCleanup(timersCleared) }()
	timersCleared = a.terminateJavaScript()
}

// terminateJavaScript is the observing phase. A false result means the timer
// terminator did not complete; its private roots still need native retirement.
func (a *Adapter) terminateJavaScript() bool {
	a.settleTerminalDelays()
	if a.timerTerminator == nil || a.hostAborted() {
		return false
	}
	a.timersMu.Lock()
	timerHandles := make([]any, 0, len(a.timerRegistry.states))
	for wp := range a.timerRegistry.states {
		state := wp.Value()
		if state == nil {
			continue
		}
		if payload := state.payload.Load(); payload != nil && payload.object != nil {
			timerHandles = append(timerHandles, payload.object)
		}
	}
	a.timersMu.Unlock()
	a.immediatesMu.Lock()
	immediateHandles := make([]any, 0, len(a.immediates))
	for _, immediate := range a.immediates {
		if immediate != nil && immediate.object != nil {
			immediateHandles = append(immediateHandles, immediate.object)
		}
	}
	a.immediatesMu.Unlock()
	if _, err := a.timerTerminator(
		goja.Undefined(),
		a.runtime.NewArray(timerHandles...),
		a.runtime.NewArray(immediateHandles...),
	); err != nil {
		a.handleHostCallbackResult("timer.terminate", err)
		return false
	}
	return true
}

// finalizeTerminalCleanup does not evaluate JavaScript or visit user-controlled
// timer properties. Native Promise observers retain their settlement contract.
func (a *Adapter) finalizeTerminalCleanup(timersCleared bool) {
	// Abort may arrive while the ordinary terminator is running. Join its
	// complete gate/VM publication before native disposal, then seal further
	// abort requests. All remaining operations avoid user property access and
	// JavaScript execution, including if the terminator skipped its finally.
	aborted := a.retireHostJavaScript()
	if aborted || !timersCleared {
		a.retireTimerRoots()
	}
	a.retireTimerBackendCarrier()

	a.timersMu.Lock()
	for wp := range a.timerRegistry.states {
		state := wp.Value()
		if payload := retireTimerState(state); payload != nil {
			payload.object = nil
		}
		delete(a.timerRegistry.states, wp)
	}
	a.timers = make(map[uint64]*adapterTimer)
	a.timeoutBackendRefed = false
	a.genericImmediateRefs = 0
	a.genericImmediateRefID = 0
	a.timersMu.Unlock()

	a.immediatesMu.Lock()
	for _, immediate := range a.immediates {
		retireImmediateState(immediate)
	}
	a.immediates = make(map[uint64]*adapterImmediate)
	a.immediatesMu.Unlock()

	a.processEmitterCore = nil
	a.processMu.Lock()
	clear(a.pendingRejectionOrder)
	a.pendingRejectionOrder = nil
	clear(a.pendingRejections)
	a.pendingRejections = make(map[*goja.Promise]goja.Value)
	a.rejectionCheckScheduled = false
	a.processMu.Unlock()

	a.consoleTimersMu.Lock()
	a.consoleTimers = make(map[string]time.Time)
	a.consoleTimersMu.Unlock()
	a.consoleCountersMu.Lock()
	a.consoleCounters = make(map[string]int)
	a.consoleCountersMu.Unlock()
	a.consoleIndentMu.Lock()
	a.consoleIndent = 0
	a.consoleIndentMu.Unlock()

	// These helpers exist only to construct or roll back the atomic Bind
	// transaction. Installed functions do not depend on them afterward.
	a.processClone = nil
	a.propertyRestore = nil
	a.webConstructorFactory = nil
	a.ordinaryFunctionFactory = nil

	a.dispatchJSEvents.Range(func(key, _ any) bool {
		a.dispatchJSEvents.Delete(key)
		return true
	})

	// Release passive state before invoking native cleanup and settlement
	// observers. A Go iterator's stop may call runtime.Goexit, so register
	// Promise disposal before entering the runtime-owner cleanup boundary.
	defer a.sweepTrackedBridges()
	if aborted {
		// The retirement fence above joins Abort's permanent VM publication.
		// RunPromiseJob therefore rejects this empty native job before invoking
		// it and runs Goja's native abort cleanup on this terminal owner. Even
		// an idle runtime with no timers or tracked results must cross that
		// boundary to stop its suspended Go iterators before Done closes.
		a.handleHostCallbackResult("abort.finalize", a.runtime.RunPromiseJob(func() {}))
	}
}
