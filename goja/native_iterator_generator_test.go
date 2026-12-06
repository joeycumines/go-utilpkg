package goja

import (
	"errors"
	"runtime"
	"testing"
)

type failingAsyncContextTracker struct {
	onGrab func() any
}

func (f *failingAsyncContextTracker) Grab() any {
	if f.onGrab != nil {
		return f.onGrab()
	}
	return nil
}

func (f *failingAsyncContextTracker) Resumed(any) {}
func (f *failingAsyncContextTracker) Exited()     {}

func TestAsyncRunnerStartPostAwaitAbruptReleasesSuspendedIterators(t *testing.T) {
	primary := errors.New("async start post-await failure")
	for _, tc := range []struct {
		name string
		kind string // "then_panic", "then_goexit", "enqueuer_panic", "enqueuer_goexit", "enqueuer_js", "grab_panic", "grab_goexit", "then_interrupt"
	}{
		{"then_panic", "then_panic"},
		{"then_goexit", "then_goexit"},
		{"enqueuer_panic", "enqueuer_panic"},
		{"enqueuer_goexit", "enqueuer_goexit"},
		{"enqueuer_js", "enqueuer_js"},
		{"grab_panic", "grab_panic"},
		{"grab_goexit", "grab_goexit"},
		{"then_interrupt", "then_interrupt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := New()
			stopped1, stopped2, returnGetterCalls := 0, 0, 0
			if err := rt.Set("seq1", func(yield func(int) bool) {
				defer func() {
					stopped1++
					runtime.Goexit()
				}()
				for i := range 3 {
					if !yield(i) {
						return
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := rt.Set("seq2", func(yield func(int) bool) {
				defer func() { stopped2++ }()
				for i := range 3 {
					if !yield(i) {
						return
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := rt.Set("onReturnGet", func() { returnGetterCalls++ }); err != nil {
				t.Fatal(err)
			}

			awaitExpr := `1`
			switch tc.kind {
			case "then_panic", "then_goexit", "then_interrupt":
				thenable := rt.NewObject()
				if err := thenable.DefineAccessorProperty("then", rt.ToValue(func(FunctionCall) Value {
					switch tc.kind {
					case "then_panic":
						panic(primary)
					case "then_goexit":
						runtime.Goexit()
					case "then_interrupt":
						rt.Interrupt(primary)
						if _, err := rt.RunString(`1`); err != nil {
							panic(err)
						}
					}
					return _undefined
				}), nil, FLAG_TRUE, FLAG_TRUE); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("target", thenable); err != nil {
					t.Fatal(err)
				}
				awaitExpr = `target`
			case "enqueuer_panic":
				rt.SetPromiseJobEnqueuer(func(func()) { panic(primary) })
			case "enqueuer_goexit":
				rt.SetPromiseJobEnqueuer(func(func()) { runtime.Goexit() })
			case "enqueuer_js":
				rt.SetPromiseJobEnqueuer(func(func()) { panic(rt.NewTypeError("host hook js error")) })
			case "grab_panic":
				rt.SetAsyncContextTracker(&failingAsyncContextTracker{onGrab: func() any { panic(primary) }})
			case "grab_goexit":
				rt.SetAsyncContextTracker(&failingAsyncContextTracker{onGrab: func() any { runtime.Goexit(); return nil }})
			}

			var recovered any
			var runErr error
			returned := false
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer func() { recovered = recover() }()
				_, runErr = rt.RunString(`
					const i1 = seq1[Symbol.iterator]();
					Object.defineProperty(i1, "return", { get: onReturnGet });
					const i2 = seq2[Symbol.iterator]();
					Object.defineProperty(i2, "return", { get: onReturnGet });
					(async () => {
						for (const a of { [Symbol.iterator]() { return i1; } }) {
							for (const b of { [Symbol.iterator]() { return i2; } }) {
								await ` + awaitExpr + `;
							}
						}
					})();
				`)
				returned = true
			}()
			<-done

			switch tc.kind {
			case "then_panic", "enqueuer_panic", "grab_panic":
				if recovered != primary {
					t.Errorf("recovered = %v, want %v", recovered, primary)
				}
			case "then_goexit", "enqueuer_goexit", "grab_goexit", "enqueuer_js", "then_interrupt":
				// seq1's stop calls Goexit; for Goexit, interrupt, and JS hook panic
				// (which must not re-panic JS above stop's Goexit), Goexit propagates.
				if returned {
					t.Errorf("expected Goexit unwinding, got returned=true err=%v", runErr)
				}
			}
			if stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
				t.Errorf("stopped1=%d stopped2=%d registered=%d, want 1/1/0", stopped1, stopped2, len(rt.nativeIterators))
			}
			if returnGetterCalls != 0 {
				t.Errorf("JS return getter called %d times, want 0", returnGetterCalls)
			}
			assertPromiseBoundaryClean(t, rt)
			rt.SetPromiseJobEnqueuer(nil)
			rt.SetAsyncContextTracker(nil)
			if v, err := rt.RunString(`21 + 21`); err != nil || v.ToInteger() != 42 {
				t.Errorf("runtime reuse failed: v=%v err=%v", v, err)
			}
		})
	}
}

func TestAsyncRunnerResumePostAwaitAbruptReleasesSuspendedIterators(t *testing.T) {
	primary := errors.New("async resume post-await failure")
	for _, rejectFirst := range []bool{false, true} {
		mode := "onFulfilled"
		if rejectFirst {
			mode = "onRejected"
		}
		for _, goexitFailure := range []bool{false, true} {
			sub := mode + "/panic"
			if goexitFailure {
				sub = mode + "/goexit"
			}
			t.Run(sub, func(t *testing.T) {
				rt := New()
				stopped1, stopped2, returnGetterCalls := 0, 0, 0
				var runnerDuringStop *asyncRunner
				if err := rt.Set("seq1", func(yield func(int) bool) {
					defer func() {
						stopped1++
						runnerDuringStop = rt.vm.curAsyncRunner
						_ = rt.CaptureCallStack(10, nil)
						runtime.Goexit()
					}()
					for i := range 3 {
						if !yield(i) {
							return
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("seq2", func(yield func(int) bool) {
					defer func() { stopped2++ }()
					for i := range 3 {
						if !yield(i) {
							return
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("onReturnGet", func() { returnGetterCalls++ }); err != nil {
					t.Fatal(err)
				}

				var jobs []func()
				failNextEnqueue := false
				rt.SetPromiseJobEnqueuer(func(job func()) {
					if failNextEnqueue {
						if goexitFailure {
							runtime.Goexit()
						}
						panic(primary)
					}
					jobs = append(jobs, job)
				})
				firstAwait := `Promise.resolve(1)`
				if rejectFirst {
					firstAwait = `Promise.reject("boom")`
				}
				if _, err := rt.RunString(`
					const i1 = seq1[Symbol.iterator]();
					Object.defineProperty(i1, "return", { get: onReturnGet });
					const i2 = seq2[Symbol.iterator]();
					Object.defineProperty(i2, "return", { get: onReturnGet });
					(async () => {
						try {
							await ` + firstAwait + `;
						} catch {}
						for (const a of { [Symbol.iterator]() { return i1; } }) {
							for (const b of { [Symbol.iterator]() { return i2; } }) {
								await 2;
							}
						}
					})();
				`); err != nil {
					t.Fatal(err)
				}
				if len(jobs) != 1 {
					t.Fatalf("queued jobs = %d, want 1", len(jobs))
				}
				failNextEnqueue = true
				var recovered any
				returned := false
				done := make(chan struct{})
				go func() {
					defer close(done)
					defer func() { recovered = recover() }()
					_ = rt.RunPromiseJob(jobs[0])
					returned = true
				}()
				<-done

				if goexitFailure {
					if returned {
						t.Error("Goexit was swallowed")
					}
				} else if recovered != primary {
					t.Errorf("recovered = %v, want %v", recovered, primary)
				}
				if runnerDuringStop != nil {
					t.Errorf("vm.curAsyncRunner was not restored before stop ran: %p", runnerDuringStop)
				}
				if stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
					t.Errorf("stopped1=%d stopped2=%d registered=%d, want 1/1/0", stopped1, stopped2, len(rt.nativeIterators))
				}
				if returnGetterCalls != 0 {
					t.Errorf("JS return getter called %d times, want 0", returnGetterCalls)
				}
				assertPromiseBoundaryClean(t, rt)
				rt.SetPromiseJobEnqueuer(nil)
				if v, err := rt.RunString(`21 + 21`); err != nil || v.ToInteger() != 42 {
					t.Errorf("runtime reuse failed: v=%v err=%v", v, err)
				}
			})
		}
	}
}

func TestVMResumeClearsStaleContext(t *testing.T) {
	rt := New()
	primary := errors.New("enqueuer panic during final resolve")
	var jobs []func()
	failEnqueue := false
	rt.SetPromiseJobEnqueuer(func(job func()) {
		if failEnqueue {
			panic(primary)
		}
		jobs = append(jobs, job)
	})
	if _, err := rt.RunString(`
		globalThis.inner = (function* () {
			try {
				yield 1;
			} finally {
				yield 2;
				yield 3;
			}
		})();
		const p = (async () => {
			for (const x of inner) {
				await 1;
				break;
			}
			return 42;
		})();
		p.then(() => {});
	`); err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want 1", len(jobs))
	}
	failEnqueue = true
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = rt.RunPromiseJob(jobs[0])
	}()
	if recovered != primary {
		t.Fatalf("recovered = %v, want %v", recovered, primary)
	}
	rt.SetPromiseJobEnqueuer(nil)
	// break called inner.return(), advancing inner to yield 2; inner must
	// still be suspended and yield 3 on the next call.
	v, err := rt.RunString(`inner.next().value`)
	if err != nil || v.ToInteger() != 3 {
		t.Fatalf("inner.next().value = %v err=%v, want 3 (stale ctx.iterStack closed live generator)", v, err)
	}
}

func TestGeneratorReturnYieldStarInFinallyAbruptReleasesSuspendedIterators(t *testing.T) {
	primary := errors.New("yield* delegation failure in finally")
	for _, mode := range []string{"native_panic", "goexit", "interrupt", "overflow", "js_throw", "reentrant_stop"} {
		t.Run(mode, func(t *testing.T) {
			rt := New()
			stopped1, stopped2, returnGetterCalls := 0, 0, 0
			reentrantNextDone := false
			reentrantReturnDone := false
			reentrantEvalOK := false
			var reentrantCallStackLen int

			if err := rt.Set("seq1", func(yield func(int) bool) {
				defer func() {
					stopped1++
					if mode == "reentrant_stop" {
						reentrantCallStackLen = len(rt.vm.callStack)
						if res, err := rt.RunString(`g.next().done`); err == nil && res.ToBoolean() {
							reentrantNextDone = true
						}
						if res, err := rt.RunString(`g.return(99).done`); err == nil && res.ToBoolean() {
							reentrantReturnDone = true
						}
						if res, err := rt.RunString(`1 + 1`); err == nil && res.ToInteger() == 2 {
							reentrantEvalOK = true
						}
					}
					if mode == "native_panic" || mode == "reentrant_stop" {
						runtime.Goexit()
					}
				}()
				for i := range 3 {
					if !yield(i) {
						return
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := rt.Set("seq2", func(yield func(int) bool) {
				defer func() { stopped2++ }()
				for i := range 3 {
					if !yield(i) {
						return
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := rt.Set("onReturnGet", func() { returnGetterCalls++ }); err != nil {
				t.Fatal(err)
			}
			if err := rt.Set("fail", func() {
				switch mode {
				case "native_panic", "reentrant_stop":
					panic(primary)
				case "goexit":
					runtime.Goexit()
				case "interrupt":
					rt.Interrupt(primary)
					if _, err := rt.RunString(`1`); err != nil {
						panic(err)
					}
				case "overflow":
					rt.SetMaxCallStackSize(0)
					if _, err := rt.RunString(`1`); err != nil {
						panic(err)
					}
				case "js_throw":
					panic(rt.NewTypeError("js delegation error"))
				}
			}); err != nil {
				t.Fatal(err)
			}

			var recovered any
			var runErr error
			returned := false
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer func() { recovered = recover() }()
				_, runErr = rt.RunString(`
					const i1 = seq1[Symbol.iterator]();
					Object.defineProperty(i1, "return", { get: onReturnGet });
					const i2 = seq2[Symbol.iterator]();
					Object.defineProperty(i2, "return", { get: onReturnGet });
					globalThis.g = (function* () {
						try {
							yield 1;
						} finally {
							for (const a of { [Symbol.iterator]() { return i1; } }) {
								for (const b of { [Symbol.iterator]() { return i2; } }) {
									yield* { [Symbol.iterator]: fail };
								}
							}
						}
					})();
					g.next();
					g.return("done");
				`)
				returned = true
			}()
			<-done

			switch mode {
			case "native_panic", "reentrant_stop":
				if recovered != primary {
					t.Errorf("recovered = %v, want %v", recovered, primary)
				}
				if stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
					t.Errorf("stopped1=%d stopped2=%d registered=%d, want 1/1/0", stopped1, stopped2, len(rt.nativeIterators))
				}
				if returnGetterCalls != 0 {
					t.Errorf("JS return getter called %d times, want 0", returnGetterCalls)
				}
				if mode == "reentrant_stop" {
					if !reentrantNextDone || !reentrantReturnDone || !reentrantEvalOK {
						t.Errorf("reentrant stop checks: nextDone=%t returnDone=%t evalOK=%t", reentrantNextDone, reentrantReturnDone, reentrantEvalOK)
					}
					if reentrantCallStackLen > 2 {
						t.Errorf("stale callStack frames during stop: len=%d", reentrantCallStackLen)
					}
				}
			case "goexit":
				if returned {
					t.Error("Goexit was swallowed")
				}
				if stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
					t.Errorf("stopped1=%d stopped2=%d registered=%d, want 1/1/0", stopped1, stopped2, len(rt.nativeIterators))
				}
				if returnGetterCalls != 0 {
					t.Errorf("JS return getter called %d times, want 0", returnGetterCalls)
				}
			case "interrupt":
				if !errors.Is(runErr, primary) {
					t.Errorf("err = %v, want %v", runErr, primary)
				}
				if stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
					t.Errorf("stopped1=%d stopped2=%d registered=%d, want 1/1/0", stopped1, stopped2, len(rt.nativeIterators))
				}
				if returnGetterCalls != 0 {
					t.Errorf("JS return getter called %d times, want 0", returnGetterCalls)
				}
			case "overflow":
				var overflow *StackOverflowError
				if !errors.As(runErr, &overflow) {
					t.Errorf("err = %v, want *StackOverflowError", runErr)
				}
				if stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
					t.Errorf("stopped1=%d stopped2=%d registered=%d, want 1/1/0", stopped1, stopped2, len(rt.nativeIterators))
				}
				if returnGetterCalls != 0 {
					t.Errorf("JS return getter called %d times, want 0", returnGetterCalls)
				}
			case "js_throw":
				var ex *Exception
				if !errors.As(runErr, &ex) {
					t.Fatalf("err = %v, want *Exception", runErr)
				}
				// JS delegation error in finally unwinds the for-of loops via JS
				// return protocol (calling onReturnGet), NOT native-only cleanup.
				if returnGetterCalls != 2 {
					t.Errorf("JS return getter calls = %d, want 2", returnGetterCalls)
				}
				gObj := rt.Get("g").ToObject(rt).self.(*generatorObject)
				if gObj.state != genStateCompleted {
					t.Errorf("generator state = %v, want genStateCompleted", gObj.state)
				}
				// Clean up the JS-abandoned iterators (whose custom return getter returned undefined).
				rt.Abort("cleanup")
				_ = rt.RunPromiseJob(func() {})
				return
			}
			rt.SetMaxCallStackSize(1024)
			assertPromiseBoundaryClean(t, rt)
			if v, err := rt.RunString(`21 + 21`); err != nil || v.ToInteger() != 42 {
				t.Errorf("runtime reuse failed: v=%v err=%v", v, err)
			}
		})
	}
}

func TestRestoreOnAbruptDrainsBothVMAndSuspendedIterStacks(t *testing.T) {
	rt := New()
	primary := errors.New("chained iterStack failure")
	stoppedOuter, stoppedInner := 0, 0
	if err := rt.Set("seqOuter", func(yield func(int) bool) {
		defer func() {
			stoppedOuter++
			runtime.Goexit()
		}()
		yield(1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Set("seqInner", func(yield func(int) bool) {
		defer func() { stoppedInner++ }()
		yield(1)
	}); err != nil {
		t.Fatal(err)
	}
	rt.SetPromiseJobEnqueuer(func(func()) { panic(primary) })

	var recovered any
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { recovered = recover() }()
		_, _ = rt.RunString(`
			for (const o of seqOuter) {
				(async () => {
					for (const i of seqInner) {
						await 1;
					}
				})();
			}
		`)
	}()
	<-done
	if recovered != primary {
		t.Errorf("recovered = %v, want %v", recovered, primary)
	}
	if stoppedOuter != 1 || stoppedInner != 1 || len(rt.nativeIterators) != 0 {
		t.Errorf("stoppedOuter=%d stoppedInner=%d registered=%d, want 1/1/0", stoppedOuter, stoppedInner, len(rt.nativeIterators))
	}
	assertPromiseBoundaryClean(t, rt)
}

func TestGeneratorThrowAndReturnCompletedReleaseContext(t *testing.T) {
	t.Run("throw_completed", func(t *testing.T) {
		rt := New()
		if _, err := rt.RunString(`var g = (function* () { yield 1; })(); g.next(); g.return(0);`); err != nil {
			t.Fatal(err)
		}
		g := rt.Get("g").ToObject(rt).self.(*generatorObject)
		func() {
			defer func() { _ = recover() }()
			g.throw(intToValue(1))
		}()
		if g.gen.ctx.stack != nil || g.gen.ctx.iterStack != nil || g.gen.returning != nil || g.delegated != nil {
			t.Errorf("completed generator retained context after throw")
		}
	})

	t.Run("throw_suspended_start", func(t *testing.T) {
		rt := New()
		if _, err := rt.RunString(`var g = (function* () { let secret = {}; yield secret; })();`); err != nil {
			t.Fatal(err)
		}
		g := rt.Get("g").ToObject(rt).self.(*generatorObject)
		func() {
			defer func() { _ = recover() }()
			g.throw(intToValue(1))
		}()
		if g.gen.ctx.stack != nil || g.gen.ctx.prg != nil || g.gen.ctx.stash != nil || g.gen.returning != nil {
			t.Errorf("suspended-start generator retained context after throw: stack=%v prg=%v stash=%v",
				g.gen.ctx.stack, g.gen.ctx.prg, g.gen.ctx.stash)
		}
	})

	t.Run("return_suspended_start", func(t *testing.T) {
		rt := New()
		if _, err := rt.RunString(`var g = (function* () { let secret = {}; yield secret; })(); g.return(0);`); err != nil {
			t.Fatal(err)
		}
		g := rt.Get("g").ToObject(rt).self.(*generatorObject)
		if g.gen.ctx.stack != nil || g.gen.ctx.prg != nil || g.gen.ctx.stash != nil || g.gen.returning != nil {
			t.Errorf("suspended-start generator retained context after return: stack=%v prg=%v stash=%v",
				g.gen.ctx.stack, g.gen.ctx.prg, g.gen.ctx.stash)
		}
	})
}
