package gojaeventloop

import (
	"context"
	"errors"
	"runtime"

	goeventloop "github.com/joeycumines/go-eventloop"
	"github.com/joeycumines/goja"
)

// adapterAbort is published once. cause is immutable; requestErr is protected
// by hostAbortMu. The pointer is also the VM interruption's identity, so an
// ordinary callback error wrapping context.Canceled is never mistaken for it.
type adapterAbort struct {
	cause      error
	requestErr error
}

func (a *adapterAbort) Error() string { return a.cause.Error() }
func (a *adapterAbort) Unwrap() error { return a.cause }

// Abort permanently stops JavaScript execution and requests graceful loop
// shutdown without joining it. It is safe from any goroutine, including a
// callback or a native worker that the loop must join. A nil cause selects
// context.Canceled. The first accepted cause wins; later calls return the
// first shutdown request's result without changing the cause.
//
// A nil result acknowledges the graceful shutdown request, not completion.
// Done closes after accepted native work and terminal cleanup complete. Abort
// does not cancel contexts owned by callers: cancel native operations before
// waiting on Done. Native Go code, including a blocking Go callback already
// running on the owner, must cooperate with cancellation.
//
// Abort closes adapter callback admission before irreversibly aborting its
// Goja runtime. Queued adapter callbacks and JavaScript jobs are
// discarded; accepted native Go work retains the loop's graceful join policy.
// Script exit metadata is preserved and no process exit events are emitted.
// A first Abort after JavaScript retirement returns ErrLoopTerminated without
// interrupting the retired runtime; Done still joins any native cleanup tail.
// If immediate loop closure won first, the shutdown request returns
// ErrLoopTerminated but JavaScript is still aborted.
//
// Like Submit, a nil, zero, or copied receiver panics. An unbound or failed
// adapter returns its lifecycle error without changing the runtime.
func (a *Adapter) Abort(cause error) error {
	a.mustOriginalReceiver("Abort")
	switch a.state() {
	case adapterStateFailed:
		return ErrAdapterFailed
	case adapterStateReady:
		return ErrAdapterUnbound
	case adapterStateBinding:
		return ErrAdapterBinding
	case adapterStateBound:
		if !a.claimed() {
			return ErrAdapterInvalid
		}
	default:
		return ErrAdapterInvalid
	}

	a.hostAbortMu.Lock()
	defer a.hostAbortMu.Unlock()
	defer runtime.KeepAlive(a)
	if previous := a.hostAbort.Load(); previous != nil {
		return previous.requestErr
	}
	if a.hostRetired {
		return goeventloop.ErrLoopTerminated
	}
	if cause == nil {
		cause = context.Canceled
	}
	request := &adapterAbort{cause: cause}
	a.hostAbort.Store(request)
	a.exiting.Store(true)
	a.runtime.Abort(request)
	request.requestErr = a.loop.Requests().Shutdown()
	return request.requestErr
}

func (a *Adapter) hostAborted() bool {
	return a != nil && a.hostAbort.Load() != nil
}

func (a *Adapter) hostAbortInterruption(err error) bool {
	request := a.hostAbort.Load()
	if request == nil || err == nil {
		return false
	}
	// Walk the chain directly instead of using errors.AsType: Exception.Unwrap
	// inspects a runtime-owned thrown object (which may run JavaScript), and a
	// deliberate Abort cause may itself be or wrap a *goja.Exception. Match our
	// interruption by identity and stop at an Exception boundary.
	for err != nil {
		if interrupted, ok := err.(*goja.InterruptedError); ok {
			return interrupted.Value() == request
		}
		if _, ok := err.(*goja.Exception); ok {
			return false
		}
		err = errors.Unwrap(err)
	}
	return false
}

// retireHostJavaScript linearizes terminal JS retirement with Abort. Holding
// this mutex joins publication of both the adapter gate and VM abort before
// native promise disposal inspects either. No JavaScript or native callback is
// invoked under the mutex; after this fence cleanup must remain non-observing.
func (a *Adapter) retireHostJavaScript() bool {
	a.hostAbortMu.Lock()
	defer a.hostAbortMu.Unlock()
	a.hostRetired = true
	return a.hostAbort.Load() != nil
}
