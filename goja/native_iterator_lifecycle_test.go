package goja

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func TestNativeIteratorLifecycle(t *testing.T) {
	for name, expression := range map[string]string{
		"direct":    `sequence`,
		"delegated": `(function* () { yield* sequence; })()`,
		"map":       `Iterator.from(sequence).map(x => x)`,
		"flatMap":   `(function* () { yield 0; })().flatMap(() => sequence)`,
		"concat":    `Iterator.concat(sequence)`,
		"zip":       `Iterator.zip([sequence, [0, 1, 2]])`,
		"borrowed_next": `(() => { const i = sequence[Symbol.iterator](); return {
			[Symbol.iterator]() { return this; }, next: i.next, return: i.return,
		}; })()`,
	} {
		for _, mode := range []string{"exhaust", "break", "throw", "panic", "interrupt", "overflow", "abort"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				rt := New()
				started, stopped := 0, 0
				sequence := func(yield func(int) bool) {
					started++
					defer func() { stopped++ }()
					for n := range 3 {
						if !yield(n) {
							return
						}
					}
				}
				if err := rt.Set("sequence", sequence); err != nil {
					t.Fatal(err)
				}
				primary := errors.New("native iterator exit")
				if err := rt.Set("fail", func() {
					switch mode {
					case "panic":
						panic(primary)
					case "interrupt":
						rt.Interrupt(primary)
					case "overflow":
						rt.SetMaxCallStackSize(0)
						if _, err := rt.RunString(`1`); err != nil {
							panic(err)
						}
					case "abort":
						rt.Abort(primary)
					}
				}); err != nil {
					t.Fatal(err)
				}
				body := `fail();`
				switch mode {
				case "exhaust":
					body = ``
				case "break":
					body = `break;`
				case "throw":
					body = `throw "expected";`
				}
				var err error
				panicked := tryFunc(func() {
					_, err = rt.RunString(fmt.Sprintf(`for (const value of %s) { %s }`, expression, body))
				})
				switch mode {
				case "panic":
					if panicked != primary || err != nil {
						t.Fatalf("panic=%v err=%v", panicked, err)
					}
				case "interrupt", "abort":
					if panicked != nil || !errors.Is(err, primary) {
						t.Fatalf("panic=%v err=%v", panicked, err)
					}
				case "overflow":
					var overflow *StackOverflowError
					if panicked != nil || !errors.As(err, &overflow) {
						t.Fatalf("panic=%v err=%v", panicked, err)
					}
				case "throw":
					var exception *Exception
					if panicked != nil || !errors.As(err, &exception) || exception.Value().String() != "expected" {
						t.Fatalf("panic=%v err=%v", panicked, err)
					}
				default:
					if panicked != nil || err != nil {
						t.Fatalf("panic=%v err=%v", panicked, err)
					}
				}
				if started != 1 || stopped != 1 || len(rt.nativeIterators) != 0 {
					t.Fatalf("started=%d stopped=%d registered=%d", started, stopped, len(rt.nativeIterators))
				}
				assertPromiseBoundaryClean(t, rt)
			})
		}
	}
}

func TestNativeIteratorInterruptPreservesUnrelatedSuspension(t *testing.T) {
	rt := New()
	stopped := 0
	if err := rt.Set("sequence", func(yield func(int) bool) {
		defer func() { stopped++ }()
		for i := range 3 {
			if !yield(i) {
				return
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RunString(`var saved = sequence[Symbol.iterator](); saved.next();`); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("interrupt current loop")
	if err := rt.Set("interrupt", func() { rt.Interrupt(cause) }); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RunString(`for (const value of sequence) interrupt();`); !errors.Is(err, cause) {
		t.Fatalf("got %v", err)
	}
	if stopped != 1 || len(rt.nativeIterators) != 1 {
		t.Fatalf("stopped=%d registered=%d", stopped, len(rt.nativeIterators))
	}
	if _, err := rt.RunString(`if (saved.next().value !== 1) throw "saved iterator lost"; saved.return();`); err != nil {
		t.Fatal(err)
	}
	if stopped != 2 || len(rt.nativeIterators) != 0 {
		t.Fatalf("stopped=%d registered=%d", stopped, len(rt.nativeIterators))
	}
	assertPromiseBoundaryClean(t, rt)
}

func TestNativeIteratorAbortSuspendedForAwait(t *testing.T) {
	rt := New()
	pending, _, _ := rt.NewPromise()
	stopped := 0
	if err := rt.Set("sequence", func(yield func(Value) bool) {
		defer func() { stopped++ }()
		yield(rt.ToValue(pending))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RunString(`(async () => { for await (const value of sequence) throw "must not run"; })()`); err != nil {
		t.Fatal(err)
	}
	if stopped != 0 || len(rt.nativeIterators) != 1 {
		t.Fatalf("before abort: stopped=%d registered=%d", stopped, len(rt.nativeIterators))
	}
	cause := errors.New("abort suspended await")
	rt.Abort(cause)
	if _, err := rt.RunString(`1`); !errors.Is(err, cause) {
		t.Fatalf("got %v", err)
	}
	if stopped != 1 || len(rt.nativeIterators) != 0 {
		t.Fatalf("after abort: stopped=%d registered=%d", stopped, len(rt.nativeIterators))
	}
	assertPromiseBoundaryClean(t, rt)
}

func TestNativeIteratorAbortStopGoexit(t *testing.T) {
	rt := New()
	stopped, observed := 0, 0
	if err := rt.Set("sequence", func(yield func(int) bool) {
		defer func() {
			stopped++
			runtime.Goexit()
		}()
		yield(1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Set("observe", func() { observed++ }); err != nil {
		t.Fatal(err)
	}
	var jobs []func()
	rt.SetPromiseJobEnqueuer(func(job func()) { jobs = append(jobs, job) })
	if _, err := rt.RunString(`
		globalThis.iterators = [];
		for (let i = 0; i < 3; i++) {
			const iterator = sequence[Symbol.iterator]();
			Object.defineProperty(iterator, "return", { get() { observe(); } });
			iterator.next();
			iterators.push(iterator);
		}
		Promise.resolve().then(observe);
	`); err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || len(rt.nativeIterators) != 3 || stopped != 0 {
		t.Fatalf("fixture: jobs=%d iterators=%d stopped=%d", len(jobs), len(rt.nativeIterators), stopped)
	}
	cause := errors.New("abort before job")
	rt.Abort(cause)
	boundary := func() (returned bool) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = rt.RunPromiseJob(jobs[0])
			returned = true
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("native iterator stop did not finish")
		}
		return
	}
	// A failed first attempt must not leave the other suspended coroutines
	// behind. Each additional boundary can stop at least one fixture resource.
	defer func() {
		for range 2 {
			boundary()
		}
	}()
	if boundary() {
		t.Error("native iterator runtime.Goexit was swallowed")
	}
	if stopped != 3 || len(rt.nativeIterators) != 0 || observed != 0 {
		t.Errorf("after abort: stopped=%d iterators=%d JavaScript calls=%d", stopped, len(rt.nativeIterators), observed)
	}
	if rt.nativeCallDepth != 0 {
		t.Errorf("native call depth = %d after Goexit, want 0", rt.nativeCallDepth)
	}
	assertPromiseBoundaryClean(t, rt)
}

func TestNativeIteratorAbortCleanupPreservesNativePanic(t *testing.T) {
	for _, boundary := range []string{"program", "callable", "promise_job"} {
		for _, nesting := range []int{0, 1, 2} {
			for _, stopGoexit := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/nesting=%d/goexit=%t", boundary, nesting, stopGoexit), func(t *testing.T) {
					rt := New()
					stopped := 0
					if err := rt.Set("sequence", func(yield func(int) bool) {
						defer func() {
							stopped++
							if stopGoexit {
								runtime.Goexit()
							}
						}()
						yield(1)
					}); err != nil {
						t.Fatal(err)
					}
					primary := errors.New("native callback failed after abort")
					cause := errors.New("abort native callback")
					if err := rt.Set("fail", func() {
						rt.Abort(cause)
						panic(primary)
					}); err != nil {
						t.Fatal(err)
					}
					var jobs []func()
					rt.SetPromiseJobEnqueuer(func(job func()) { jobs = append(jobs, job) })
					setup := `globalThis.iterator = sequence[Symbol.iterator](); iterator.next();`
					body := `fail();`
					if nesting != 0 {
						setup = ""
						for range nesting {
							body = `for (const value of sequence) { ` + body + ` }`
						}
					}
					value, err := rt.RunString(setup + `
					function callFail() { ` + body + ` }
					Promise.resolve().then(callFail);
					callFail;
				`)
					if err != nil {
						t.Fatal(err)
					}
					call, ok := AssertFunction(value)
					if !ok || len(jobs) != 1 {
						t.Fatal("native panic fixture was not initialized")
					}
					var recovered any
					done := make(chan struct{})
					go func() {
						defer close(done)
						defer func() { recovered = recover() }()
						switch boundary {
						case "program":
							_, _ = rt.RunString(`callFail()`)
						case "callable":
							_, _ = call(Undefined())
						case "promise_job":
							_ = rt.RunPromiseJob(jobs[0])
						}
					}()
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						t.Fatal("native panic boundary did not finish")
					}
					if recovered != primary {
						t.Errorf("cleanup replaced the primary native panic: recovered=%v", recovered)
					}
					if stopped != max(1, nesting) || len(rt.nativeIterators) != 0 || rt.nativeCallDepth != 0 {
						t.Errorf("after panic: stopped=%d iterators=%d native calls=%d", stopped, len(rt.nativeIterators), rt.nativeCallDepth)
					}
					assertPromiseBoundaryClean(t, rt)
				})
			}
		}
	}
}

func TestNativeIteratorConsumerCleanupPreservesNativePanic(t *testing.T) {
	for _, consumer := range []struct {
		name, source string
		stops        int
	}{
		{"for_of", `consumeNative();`, 1},
		{"promise_all", `Promise.resolve = fail; Promise.all(sequence);`, 1},
		{"iterator_map", `Iterator.from(sequence).map(fail).next();`, 1},
		{"iterator_zip", `Iterator.zip([sequence, sequence]).map(fail).next();`, 2},
		{"iterator_flat_map", `Iterator.from(sequence).flatMap(() => sequence).map(fail).next();`, 2},
		{"generator_body", `
			const generator = (function* () { for (const value of sequence) { yield value; fail(); } })();
			generator.next();
			generator.next();
		`, 1},
		{"generator_throw", `
			const iterator = sequence[Symbol.iterator]();
			Object.defineProperty(iterator, "throw", { get: fail });
			const generator = (function* () {
				for (const outer of sequence) { yield* { [Symbol.iterator]() { return iterator; } }; }
			})();
			generator.next();
			generator.throw("resume");
		`, 2},
		{"for_of_break_return", `
			const iterator = sequence[Symbol.iterator]();
			Object.defineProperty(iterator, "return", { get: fail });
			for (const value of { [Symbol.iterator]() { return iterator; } }) { break; }
		`, 1},
		{"for_of_restore_stacks", `
			const iterator = sequence[Symbol.iterator]();
			Object.defineProperty(iterator, "return", { get: fail });
			try {
				for (const outer of sequence) {
					for (const inner of { [Symbol.iterator]() { return iterator; } }) {
						throw "unwind";
					}
				}
			} catch {}
		`, 2},
		{"generator_throw_restore", `
			const iterator = sequence[Symbol.iterator]();
			Object.defineProperty(iterator, "return", { get: fail });
			const generator = (function* () {
				for (const outer of sequence) {
					try {
						for (const inner of { [Symbol.iterator]() { return iterator; } }) {
							yield inner;
						}
					} catch {}
				}
			})();
			generator.next();
			generator.throw("unwind");
		`, 2},
		{"generator_return_restore", `
			const iterator = sequence[Symbol.iterator]();
			Object.defineProperty(iterator, "return", { get: fail });
			const generator = (function* () {
				for (const outer of sequence) {
					try {
						for (const inner of { [Symbol.iterator]() { return iterator; } }) {
							yield inner;
						}
					} finally {}
				}
			})();
			generator.next();
			generator.return("done");
		`, 2},
		{"iterator_some_return", `
			const iterator = sequence[Symbol.iterator]();
			Object.defineProperty(iterator, "return", { get: fail });
			Iterator.from({ [Symbol.iterator]() { return iterator; } }).some(() => true);
		`, 1},
	} {
		for _, abort := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/abort=%t", consumer.name, abort), func(t *testing.T) {
				rt := New()
				stopped := 0
				if err := rt.Set("sequence", func(yield func(int) bool) {
					defer func() {
						stopped++
						runtime.Goexit()
					}()
					yield(1)
				}); err != nil {
					t.Fatal(err)
				}
				primary := errors.New("native consumer failure")
				fail := func() {
					if abort {
						rt.Abort("abort native consumer")
					}
					panic(primary)
				}
				if err := rt.Set("fail", fail); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("consumeNative", func() {
					rt.ForOf(rt.Get("sequence"), func(Value) bool {
						fail()
						return false
					})
				}); err != nil {
					t.Fatal(err)
				}
				var recovered any
				done := make(chan struct{})
				go func() {
					defer close(done)
					defer func() { recovered = recover() }()
					_, _ = rt.RunString(consumer.source)
				}()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("native consumer did not finish")
				}
				// Keep a failed cleanup assertion from leaking a suspended source.
				t.Cleanup(func() {
					rt.Abort("release failed fixture")
					done := make(chan struct{})
					go func() {
						defer close(done)
						_ = rt.RunPromiseJob(func() {})
					}()
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						t.Error("fixture native cleanup did not finish")
					}
				})
				if recovered != primary {
					t.Errorf("consumer cleanup replaced the primary native panic: recovered=%v", recovered)
				}
				if stopped != consumer.stops || len(rt.nativeIterators) != 0 {
					t.Errorf("after consumer: stopped=%d iterators=%d", stopped, len(rt.nativeIterators))
				}
				assertPromiseBoundaryClean(t, rt)
				if !abort {
					if value, err := rt.RunString(`21 + 21`); err != nil || value.ToInteger() != 42 {
						t.Errorf("native panic corrupted runtime reuse: value=%v err=%v", value, err)
					}
				}
			})
		}
	}
}

func TestNativeIteratorStopDeferredDuringNext(t *testing.T) {
	rt := New()
	stopped := 0
	source := func(yield func(int) bool) {
		defer func() { stopped++ }()
		// Model owner cleanup reentered from a currently running source.
		rt.Abort("stop")
		rt.closeNativeIterators()
		if stopped != 0 {
			t.Error("stop ran before source suspended")
		}
		yield(42)
	}
	obj := rt.newGoIter(rt.wrapIterSeq(reflect.ValueOf(source)))
	i := obj.self.(*goIteratorObject)
	i.nextResult(_undefined)
	i.closeOnAbrupt()
	if stopped != 1 || len(rt.nativeIterators) != 0 || i.stopPending || i.inNext {
		t.Fatalf("stopped=%d registered=%d pending=%v inNext=%v", stopped, len(rt.nativeIterators), i.stopPending, i.inNext)
	}
}

func TestNativeIteratorSecondaryStopPanicPreservesFrame(t *testing.T) {
	rt := New()
	primary, secondary := errors.New("body panic"), errors.New("stop panic")
	if err := rt.Set("secondary", func() { panic(secondary) }); err != nil {
		t.Fatal(err)
	}
	v, err := rt.RunString(`({ get value() { for (const x of [1]) secondary(); } })`)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := v.(*Object)
	stopped := 0
	if err := rt.Set("sequence", func(yield func(int) bool) {
		defer func() {
			stopped++
			cleanup.Get("value")
		}()
		yield(1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Set("primary", func() { panic(primary) }); err != nil {
		t.Fatal(err)
	}
	got := tryFunc(func() { _, _ = rt.RunString(`for (const x of sequence) primary();`) })
	if got != primary || stopped != 1 || len(rt.nativeIterators) != 0 {
		t.Fatalf("panic=%v stopped=%d registered=%d", got, stopped, len(rt.nativeIterators))
	}
	assertPromiseBoundaryClean(t, rt)
	if _, err := rt.RunString(`21 + 21`); err != nil {
		t.Fatal(err)
	}
}

func TestNativeIteratorEagerConsumerPanic(t *testing.T) {
	for _, api := range []string{"Promise.all", "ForOf"} {
		t.Run(api, func(t *testing.T) {
			rt := New()
			primary := errors.New("eager iterator consumer")
			stopped := 0
			source := rt.ToValue(func(yield func(int) bool) {
				defer func() { stopped++ }()
				yield(42)
			})
			if err := rt.Set("sequence", source); err != nil {
				t.Fatal(err)
			}
			if err := rt.Set("fail", func() { panic(primary) }); err != nil {
				t.Fatal(err)
			}
			panicked := tryFunc(func() {
				if api == "ForOf" {
					rt.ForOf(source, func(Value) bool { panic(primary) })
				} else {
					_, _ = rt.RunString(`Promise.resolve = fail; Promise.all(sequence);`)
				}
			})
			if panicked != primary || stopped != 1 || len(rt.nativeIterators) != 0 {
				t.Fatalf("panic=%v stopped=%d registered=%d", panicked, stopped, len(rt.nativeIterators))
			}
			assertPromiseBoundaryClean(t, rt)
		})
	}
}

func TestNativeIteratorSeq2ErrorPrecedesStopPanic(t *testing.T) {
	for _, catchable := range []bool{false, true} {
		t.Run(fmt.Sprintf("catchable=%v", catchable), func(t *testing.T) {
			rt := New()
			var primary error
			if catchable {
				_, primary = rt.RunString(`throw "yielded error";`)
			} else {
				rt.Interrupt("yielded interruption")
				_, primary = rt.RunString(`0`)
			}
			secondary := errors.New("stop panic")
			stopped := 0
			if err := rt.Set("sequence", func(yield func(int, error) bool) {
				defer func() {
					stopped++
					panic(secondary)
				}()
				yield(42, primary)
			}); err != nil {
				t.Fatal(err)
			}
			var err error
			panicked := tryFunc(func() { _, err = rt.RunString(`for (const value of sequence) {}`) })
			matchesPrimary := err == primary
			if catchable {
				var exception *Exception
				matchesPrimary = errors.As(err, &exception) && exception.Value().SameAs(primary.(*Exception).Value())
			}
			if panicked != nil || !matchesPrimary || stopped != 1 || len(rt.nativeIterators) != 0 {
				t.Fatalf("panic=%v err=%v want=%v stopped=%d registered=%d", panicked, err, primary, stopped, len(rt.nativeIterators))
			}
			assertPromiseBoundaryClean(t, rt)
		})
	}
}

// TestNativeIteratorNextResultPreservesPrimaryOnStopGoexit covers the
// goIteratorState.nextResult path across the VM boundary: a true native Go
// panic from next stays primary even when the source's stop calls
// runtime.Goexit, while catchable JS exceptions (seq2 yielded error, toValue
// TypeError) let a stop Goexit propagate cleanly without running outer JS
// unwind hooks mid-Goexit, and a direct runtime.Goexit inside next releases
// the iterator registration and marks it done.
func TestNativeIteratorNextResultPreservesPrimaryOnStopGoexit(t *testing.T) {
	t.Run("native_panic_in_next", func(t *testing.T) {
		rt := New()
		stopped := 0
		primary := errors.New("native next failure")
		obj := rt.newGoIter(
			func(Value) (Value, bool) { panic(primary) },
			func() {
				stopped++
				runtime.Goexit()
			},
		)
		i := obj.self.(*goIteratorObject)
		if err := rt.Set("iterObj", obj); err != nil {
			t.Fatal(err)
		}
		var recovered any
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { recovered = recover() }()
			_, _ = rt.RunString(`iterObj.next()`)
		}()
		<-done
		if recovered != primary {
			t.Fatalf("recovered=%v (%T), want primary native panic %v", recovered, recovered, primary)
		}
		if !i.done {
			t.Error("iterator not marked done after native panic")
		}
		if stopped != 1 || len(rt.nativeIterators) != 0 {
			t.Errorf("after native panic: stopped=%d iterators=%d", stopped, len(rt.nativeIterators))
		}
		assertPromiseBoundaryClean(t, rt)
		if value, err := rt.RunString(`21 + 21`); err != nil || value.ToInteger() != 42 {
			t.Errorf("native panic corrupted runtime reuse: value=%v err=%v", value, err)
		}
	})

	t.Run("seq2_error_stop_goexit", func(t *testing.T) {
		rt := New()
		stopped, outerReturns := 0, 0
		primary := errors.New("seq2 yielded failure")
		src := func(yield func(int, error) bool) {
			defer func() {
				stopped++
				runtime.Goexit()
			}()
			yield(1, primary)
		}
		obj := rt.newGoIter(rt.wrapIterSeq2(reflect.ValueOf(src)))
		i := obj.self.(*goIteratorObject)
		if err := rt.Set("iterObj", obj); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("onOuterReturn", func() { outerReturns++ }); err != nil {
			t.Fatal(err)
		}
		returned := false
		var recovered any
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { recovered = recover() }()
			_, _ = rt.RunString(`
				const outer = {
					[Symbol.iterator]() {
						return {
							next() { return { value: 1, done: false }; },
							return() { onOuterReturn(); return { value: undefined, done: true }; },
						};
					},
				};
				for (const o of outer) { iterObj.next(); }
			`)
			returned = true
		}()
		<-done
		if returned {
			t.Error("stop runtime.Goexit was swallowed")
		}
		if recovered != nil {
			t.Fatalf("recovered=%v (%T), want nil (clean Goexit propagation)", recovered, recovered)
		}
		if outerReturns != 0 {
			t.Errorf("outer JS return() ran %d times mid-Goexit, want 0", outerReturns)
		}
		if !i.done {
			t.Error("iterator not marked done after seq2 error + stop Goexit")
		}
		if stopped != 1 || len(rt.nativeIterators) != 0 {
			t.Errorf("after seq2 error: stopped=%d iterators=%d", stopped, len(rt.nativeIterators))
		}
		assertPromiseBoundaryClean(t, rt)
		if value, err := rt.RunString(`21 + 21`); err != nil || value.ToInteger() != 42 {
			t.Errorf("seq2 error corrupted runtime reuse: value=%v err=%v", value, err)
		}
	})

	t.Run("to_value_type_error_stop_goexit", func(t *testing.T) {
		rt := New()
		foreign := New().NewObject()
		stopped, outerReturns := 0, 0
		src := func(yield func(*Object) bool) {
			defer func() {
				stopped++
				runtime.Goexit()
			}()
			yield(foreign)
		}
		obj := rt.newGoIter(rt.wrapIterSeq(reflect.ValueOf(src)))
		i := obj.self.(*goIteratorObject)
		if err := rt.Set("iterObj", obj); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("onOuterReturn", func() { outerReturns++ }); err != nil {
			t.Fatal(err)
		}
		returned := false
		var recovered any
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { recovered = recover() }()
			_, _ = rt.RunString(`
				const outer = {
					[Symbol.iterator]() {
						return {
							next() { return { value: 1, done: false }; },
							return() { onOuterReturn(); return { value: undefined, done: true }; },
						};
					},
				};
				for (const o of outer) { iterObj.next(); }
			`)
			returned = true
		}()
		<-done
		if returned {
			t.Error("stop runtime.Goexit was swallowed")
		}
		if recovered != nil {
			t.Fatalf("recovered=%v (%T), want nil (clean Goexit propagation)", recovered, recovered)
		}
		if outerReturns != 0 {
			t.Errorf("outer JS return() ran %d times mid-Goexit, want 0", outerReturns)
		}
		if !i.done {
			t.Error("iterator not marked done after toValue error + stop Goexit")
		}
		if stopped != 1 || len(rt.nativeIterators) != 0 {
			t.Errorf("after toValue error: stopped=%d iterators=%d", stopped, len(rt.nativeIterators))
		}
		assertPromiseBoundaryClean(t, rt)
		if value, err := rt.RunString(`21 + 21`); err != nil || value.ToInteger() != 42 {
			t.Errorf("toValue error corrupted runtime reuse: value=%v err=%v", value, err)
		}
	})

	t.Run("direct_goexit_in_next", func(t *testing.T) {
		rt := New()
		started := 0
		src := func(yield func(int) bool) {
			started++
			runtime.Goexit()
		}
		obj := rt.newGoIter(rt.wrapIterSeq(reflect.ValueOf(src)))
		i := obj.self.(*goIteratorObject)
		if err := rt.Set("iterObj", obj); err != nil {
			t.Fatal(err)
		}
		returned := false
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = rt.RunString(`iterObj.next()`)
			returned = true
		}()
		<-done
		if returned {
			t.Error("direct runtime.Goexit inside iterator next was swallowed")
		}
		if !i.done {
			t.Error("iterator not marked done after direct Goexit")
		}
		if started != 1 || len(rt.nativeIterators) != 0 || rt.nativeCallDepth != 0 {
			t.Errorf("after direct Goexit: started=%d iterators=%d native calls=%d", started, len(rt.nativeIterators), rt.nativeCallDepth)
		}
		if rt.vm.sp != 0 || len(rt.vm.callStack) != 0 || len(rt.vm.tryStack) != 0 || len(rt.vm.iterStack) != 0 {
			t.Errorf("dirty VM after direct Goexit: sp=%d callStack=%d tryStack=%d iterStack=%d",
				rt.vm.sp, len(rt.vm.callStack), len(rt.vm.tryStack), len(rt.vm.iterStack))
		}
		assertPromiseBoundaryClean(t, rt)
		if value, err := rt.RunString(`21 + 21`); err != nil || value.ToInteger() != 42 {
			t.Errorf("direct Goexit corrupted runtime reuse: value=%v err=%v", value, err)
		}
	})
}
