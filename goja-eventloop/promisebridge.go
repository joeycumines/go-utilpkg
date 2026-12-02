package gojaeventloop

import (
	"errors"
	"sync/atomic"

	"github.com/joeycumines/goja"
)

var errPromiseResultExit = errors.New("goja-eventloop: promise result callback exited")

// PromiseSettler admits exactly one Promise result. Its value-producing
// callbacks always run under the logical adapter owner and receive the exact
// claimed runtime. If settlement conversion encounters a Goja value owned by
// another runtime, the Promise is rejected with the resulting TypeError. The
// fields are intentionally private so callers cannot split the shared
// exactly-once admission state from the native Promise settlement. Resolve or
// Reject on a nil pointer or zero value returns ErrAdapterInvalid; calls after
// the first admitted attempt return ErrPromiseSettled.
type PromiseSettler struct {
	state *promiseSettlementState
}

type promiseSettlementState struct {
	payload atomic.Pointer[promiseSettlementPayload]
}

type promiseSettlementPayload struct {
	adapter *Adapter
	promise *goja.Promise
	resolve func(any) error
	reject  func(any) error
}

// NewPromise creates a native Goja Promise on the runtime owner and returns an
// exactly-once settler safe to call from another goroutine. NewPromise must be
// called by the runtime owner, either under the logical callback-owner role or
// during exclusive setup before the loop starts, and must never run
// concurrently with other Goja access. It panics for an invalid or unbound
// adapter.
func (a *Adapter) NewPromise() (goja.Value, *PromiseSettler) {
	a.mustOriginalReceiver("NewPromise")
	if a.state() != adapterStateBound || !a.claimed() {
		panic("goja-eventloop: NewPromise requires a bound adapter on its runtime owner")
	}
	promise, resolve, reject := a.runtime.NewPromise()
	state := new(promiseSettlementState)
	state.payload.Store(&promiseSettlementPayload{
		adapter: a,
		promise: promise,
		resolve: resolve,
		reject:  reject,
	})
	settler := &PromiseSettler{state: state}
	return a.runtime.ToValue(promise), settler
}

// Resolve admits a fulfillment callback. It panics if result is nil, including
// for a nil or zero receiver. A nil or zero receiver with a non-nil result
// returns ErrAdapterInvalid. The sole settlement attempt is consumed even when
// owner submission fails.
func (s *PromiseSettler) Resolve(result func(*goja.Runtime) any) error {
	return s.settle(result, false)
}

// Reject admits a rejection callback. It has the same nil receiver and nil
// result behavior as Resolve. Resolve and Reject share one exactly-once
// admission state.
func (s *PromiseSettler) Reject(result func(*goja.Runtime) any) error {
	return s.settle(result, true)
}

func (s *PromiseSettler) settle(result func(*goja.Runtime) any, rejected bool) error {
	if result == nil {
		panic("goja-eventloop: promise result callback must not be nil")
	}
	if s == nil || s.state == nil {
		return ErrAdapterInvalid
	}
	payload := s.state.payload.Swap(nil)
	if payload == nil {
		return ErrPromiseSettled
	}
	if payload.adapter == nil || payload.resolve == nil || payload.reject == nil {
		return ErrAdapterInvalid
	}
	return payload.adapter.Submit(func(runtime *goja.Runtime) {
		payload.adapter.runPromiseSettlement(runtime, result, rejected, payload.promise, payload.resolve, payload.reject)
	})
}

func (a *Adapter) runPromiseSettlement(
	runtime *goja.Runtime,
	result func(*goja.Runtime) any,
	rejected bool,
	promise *goja.Promise,
	resolve func(any) error,
	reject func(any) error,
) {
	returned := false
	settling := false
	defer func() {
		if returned {
			return
		}
		reason := recover()
		if a.hostAborted() {
			// Abort owns the pending result now. Do not publish its VM
			// interruption (or a late native failure) as a Promise value;
			// tracked promises are disposed by the terminal owner. Genuine
			// failures remain observable through the existing error boundary.
			if err, ok := reason.(error); ok {
				a.reportPromiseJobError(wrapRuntimeError("produce adapter promise result", err))
			} else if reason != nil {
				panic(reason)
			}
			return
		}
		if settling && promise != nil && promise.State() != goja.PromiseStatePending {
			// A native failure after settlement (for example in a settlement
			// observer) cannot reject the promise; keep it observable through
			// the event loop's callback panic boundary. Goexit keeps unwinding.
			if reason != nil {
				panic(reason)
			}
			return
		}
		if err, ok := reason.(error); ok && runtimeUncatchableCompletion(err) {
			// An uncatchable VM completion is not a JavaScript value. Leave the
			// promise pending and let the Submit boundary apply the adapter's
			// completion policy (process.exit, interruption, stack overflow).
			panic(reason)
		}
		if reason == nil {
			// Goexit still unwinds the callback after this deferred disposal;
			// the event loop contains and reports that goroutine exit.
			reason = errPromiseResultExit
		}
		if err := reject(reason); err != nil {
			a.handlePromiseSettlementError(promise, reject, "reject adapter promise result", err)
		}
	}()
	value := result(runtime)
	if a.hostAborted() {
		// A native producer can finish after Abort returns. Its continuation
		// must observe cancellation before entering either resolving function.
		returned = true
		return
	}
	settling = true
	var err error
	if rejected {
		err = reject(value)
	} else {
		err = resolve(value)
	}
	returned = true
	if err != nil {
		a.handlePromiseSettlementError(promise, reject, "settle adapter promise", err)
	}
}

func (a *Adapter) handlePromiseSettlementError(
	promise *goja.Promise,
	reject func(any) error,
	context string,
	err error,
) {
	if a.hostAborted() {
		a.reportPromiseJobError(wrapRuntimeError(context, err))
		return
	}
	// A settlement value that cannot cross into this runtime (for example a
	// goja.Value owned by another runtime) must reject the still-pending
	// promise with the resulting TypeError rather than merely report a job
	// error, so the bridge keeps its exactly-once, loop-surviving contract.
	// Use a direct type assertion so *goja.InterruptedError wrapping a
	// *goja.Exception is never misclassified as a catchable conversion error,
	// and only reject when the promise is still pending so post-settlement
	// hook exceptions are not silently dropped.
	if exception, ok := err.(*goja.Exception); ok && exception != nil &&
		exception.Value() != nil && promise != nil && promise.State() == goja.PromiseStatePending {
		if rerr := reject(exception.Value()); rerr != nil {
			a.reportPromiseJobError(wrapRuntimeError("reject adapter promise result", rerr))
		}
		return
	}
	a.reportPromiseJobError(wrapRuntimeError(context, err))
}
