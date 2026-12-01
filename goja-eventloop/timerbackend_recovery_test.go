package gojaeventloop

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joeycumines/goja"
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

// Synchronous selection retries starve every other phase. A handler that never
// repairs selection within the pass must not deny the loop its other work, and
// yielding must not lose the timer.
func TestTimerBackendPersistentThrowYields(t *testing.T) {
	const script = `
		globalThis.events = [];
		const handle = setTimeout(function() { events.push("timer"); }, 1);
		const start = handle._idleStart;
		Object.defineProperty(handle, "_idleStart", {
			configurable: true,
			get() { throw new Error("persistent timer selection failure"); }
		});
		function fix() {
			Object.defineProperty(handle, "_idleStart", {
				value: start, writable: true, configurable: true
			});
		}
	`
	for _, test := range []struct{ name, handler string }{
		{"microtask", `queueMicrotask(fix);`},
		{"immediate", `setImmediate(fix);`},
		{"unrefed_microtask", `handle.unref(); queueMicrotask(function() { fix(); handle.ref(); });`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, loop, runtime, adapter := newAutoExitAdapter(t)
			// Rescue a synchronous-retry regression: Abort alone can stop it.
			defer time.AfterFunc(3*time.Second, func() { _ = adapter.Abort(nil) }).Stop()
			if _, err := runtime.RunString(script + `process.on("uncaughtException", function() {` + test.handler + `});`); err != nil {
				t.Fatal(err)
			}
			if err := loop.Run(ctx); err != nil {
				t.Fatalf("Run: %v", err)
			}
			value, err := runtime.RunString(`events.join(",")`)
			if err != nil {
				t.Fatalf("read events: %v", err)
			}
			if got, want := value.String(), "timer"; got != want {
				t.Fatalf("events = %q, want %q", got, want)
			}
		})
	}

	t.Run("context_and_submit", func(t *testing.T) {
		_, loop, runtime, adapter := newAutoExitAdapter(t)
		if _, err := runtime.RunString(script + `process.on("uncaughtException", function() {});`); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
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
		submitted := make(chan struct{})
		if err := adapter.Submit(func(*goja.Runtime) { close(submitted) }); err != nil {
			t.Fatal(err)
		}
		awaitTimerBackendTestSignal(t, submitted, "initial submission")
		// The first selection failure is at most the 1ms timer away; a second
		// submission observes the loop while it is failing persistently.
		time.Sleep(20 * time.Millisecond)
		starved := make(chan struct{})
		if err := adapter.Submit(func(*goja.Runtime) { close(starved) }); err != nil {
			t.Fatal(err)
		}
		awaitTimerBackendTestSignal(t, starved, "submission during persistent timer throws")
		cancel()
		awaitTimerBackendTestSignal(t, stopped, "context cancellation during persistent timer throws")
		if err := <-runDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("Run = %v, want context.Canceled", err)
		}
	})
}

// Every handler that repairs selection within the retry limit stays in the pass.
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
			if (failures < 100) return;
			Object.defineProperty(handle, "_idleStart", {
				value: start, writable: true, configurable: true
			});
		});
	`)
	if want := "timer,microtask"; got != want {
		t.Fatalf("repeated handled timer recovery = %q, want %q", got, want)
	}
}
