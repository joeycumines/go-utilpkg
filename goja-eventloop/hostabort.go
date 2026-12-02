package gojaeventloop

import (
	"context"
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

// Error describes a VM-completion cause by type: its Error method would
// coerce the JavaScript payload, possibly off-owner. Unwrap keeps identity.
func (a *adapterAbort) Error() string {
	if message, ok := runtimeErrorDescription(a.cause); ok {
		return message
	}
	return a.cause.Error()
}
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
	if request == nil {
		return false
	}
	return onlyHostAbortInterruption(err, request)
}

// Suppress only a tree consisting entirely of this abort's interruptions.
// A joined native failure must remain observable, even beside cancellation.
func onlyHostAbortInterruption(err error, request *adapterAbort) bool {
	switch e := err.(type) {
	case *goja.InterruptedError:
		return e.Value() == request
	case *goja.Exception, *goja.StackOverflowError, *runtimeExceptionError:
		return false
	case interface{ Unwrap() []error }:
		found := false
		for _, child := range e.Unwrap() {
			if child == nil {
				continue
			}
			if !onlyHostAbortInterruption(child, request) {
				return false
			}
			found = true
		}
		return found
	case interface{ Unwrap() error }:
		return onlyHostAbortInterruption(e.Unwrap(), request)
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
