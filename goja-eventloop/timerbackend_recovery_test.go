package gojaeventloop

import (
	"errors"
	"sync"
	"testing"
)

func TestTimerBackendHandledErrorRecovery(t *testing.T) {
	// Node v26.5.0 retries processTimers within the same native timer pass.
	// A recovered selection error must not introduce a new phase boundary,
	// even when the exception handler removes the last timer reference.
	for _, test := range []struct {
		name    string
		handler string
		want    string
	}{
		{
			name:    "unref",
			handler: `handle.unref();`,
			want:    "error,timer",
		},
		{
			name: "checkpoint_and_immediate",
			handler: `
				process.nextTick(function() { events.push("tick"); });
				queueMicrotask(function() { events.push("microtask"); });
				setImmediate(function() { events.push("immediate"); });
			`,
			want: "error,timer,tick,microtask,immediate",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := runAutoExitProcessScript(t, `
				globalThis.events = [];
				const handle = setTimeout(function() { events.push("timer"); }, 1);
				const start = handle._idleStart;
				Object.defineProperty(handle, "_idleStart", {
					configurable: true,
					get() { throw new Error("timer selection"); }
				});
				process.on("uncaughtException", function() {
					events.push("error");
					Object.defineProperty(handle, "_idleStart", {
						value: start, writable: true, configurable: true
					});
					`+test.handler+`
				});
			`)
			if got != test.want {
				t.Fatalf("handled timer recovery = %q, want %q", got, test.want)
			}
		})
	}
}

func TestTimerBackendHandledErrorPreservesPassTime(t *testing.T) {
	ctx, loop, runtime, adapter := newAutoExitAdapter(t)
	now := float64(0)
	adapter.timerBackendHooks = &timerBackendTestHooks{
		performanceNow: func() float64 { return now },
	}
	if err := runtime.Set("advanceClock", func() { now = 20 }); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.RunString(`
		globalThis.events = [];
		const handle = setTimeout(function() { events.push("first"); }, 1);
		const start = handle._idleStart;
		Object.defineProperty(handle, "_idleStart", {
			configurable: true,
			get() { throw new Error("timer selection"); }
		});
		process.on("uncaughtException", function() {
			events.push("error");
			Object.defineProperty(handle, "_idleStart", {
				value: start, writable: true, configurable: true
			});
			advanceClock();
			setImmediate(function() { events.push("immediate"); });
		});
		setTimeout(function() { events.push("later"); }, 10);
	`); err != nil {
		t.Fatalf("RunString: %v", err)
	}
	// Both the initial pass and its retries use this selection time. The
	// handler advances the clock beyond the later timer, which must wait for
	// a subsequent pass, after the handler's immediate.
	now = 1
	if err := loop.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}
	value, err := runtime.RunString(`events.join(",")`)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	if got, want := value.String(), "error,first,immediate,later"; got != want {
		t.Fatalf("timer recovery selection time = %q, want %q", got, want)
	}
}

// Node v26.5.0 retries processTimers within the same pass without an arbitrary
// retry cap. A handler that repairs selection after hundreds of failures still
// runs the timer before microtasks queued during the pass.
func TestTimerBackendRepeatedHandledErrorsStayInPass(t *testing.T) {
	got := runAutoExitProcessScript(t, `
		globalThis.events = [];
		const handle = setTimeout(function() { events.push("timer"); }, 1);
		const start = handle._idleStart;
		Object.defineProperty(handle, "_idleStart", {
			configurable: true,
			get() { throw new Error("timer selection"); }
		});
		let failures = 0;
		process.on("uncaughtException", function() {
			if (++failures === 1) queueMicrotask(function() { events.push("microtask"); });
			if (failures < 500) return;
			Object.defineProperty(handle, "_idleStart", {
				value: start, writable: true, configurable: true
			});
		});
	`)
	if want := "timer,microtask"; got != want {
		t.Fatalf("repeated handled timer recovery = %q, want %q", got, want)
	}
}

// Host cancellation via Abort must stop a persistently throwing timer selection
// pass promptly, matching how Abort stops other unbounded JS loops.
func TestTimerBackendPersistentThrowStoppedByAbort(t *testing.T) {
	ctx, loop, runtime, adapter := newAutoExitAdapter(t)
	var throwOnce sync.Once
	threw := make(chan struct{})
	if err := runtime.Set("onThrow", func() {
		throwOnce.Do(func() { close(threw) })
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.RunString(`
		process.on("uncaughtException", onThrow);
		const handle = setTimeout(function() {}, 1);
		Object.defineProperty(handle, "_idleStart", {
			get() { throw new Error("persistent timer selection failure"); }
		});
	`); err != nil {
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	stopped := make(chan struct{})
	go func() {
		runDone <- loop.Run(ctx)
		close(stopped)
	}()
	t.Cleanup(func() {
		_ = adapter.Abort(nil)
		awaitTimerBackendTestSignal(t, stopped, "timer owner cleanup")
	})

	awaitTimerBackendTestSignal(t, threw, "persistent timer selection throw")
	abortCause := errors.New("stop runaway timer selection")
	if err := adapter.Abort(abortCause); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	awaitTimerBackendTestSignal(t, stopped, "Run exit after Abort")
	if err := <-runDone; err != nil {
		t.Fatalf("Run: %v", err)
	}
	awaitTimerBackendTestSignal(t, adapter.Done(), "adapter Done after Abort")
}
