package goja

import (
	"errors"
	"runtime"
	"testing"
)

func runScriptBoundary(rt *Runtime, src string) (val Value, err error, recovered any, returned bool) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { recovered = recover() }()
		val, err = rt.RunString(src)
		returned = true
	}()
	<-done
	return
}

func makeFailHook(rt *Runtime, mode string, primary error) func() {
	return func() {
		switch mode {
		case "native_panic":
			panic(primary)
		case "goexit":
			runtime.Goexit()
		case "interrupt":
			rt.Interrupt(primary)
			if _, err := rt.RunString(`1`); err != nil {
				panic(err)
			}
		case "js_throw":
			panic(rt.NewTypeError("js failure"))
		}
	}
}

func makeStopSeq(stopped *int, stopGoexit bool, count int) func(func(int) bool) {
	return func(yield func(int) bool) {
		defer func() {
			*stopped++
			if stopGoexit {
				runtime.Goexit()
			}
		}()
		for i := range count {
			if !yield(i + 1) {
				return
			}
		}
	}
}

func TestGetIteratorDirectAbruptReleasesNativeSource(t *testing.T) {
	primary := errors.New("getIteratorDirect next getter failure")
	for _, entry := range []struct{ name, script string }{
		{"iterator_from", `Iterator.from(iter);`},
		{"for_of", `for (const v of { [Symbol.iterator]() { return iter; } }) {}`},
	} {
		for _, mode := range []string{"native_panic", "goexit", "interrupt", "js_throw"} {
			t.Run(entry.name+"/"+mode, func(t *testing.T) {
				rt := New()
				stopped := 0
				if err := rt.Set("seq", makeStopSeq(&stopped, mode == "native_panic", 3)); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("fail", makeFailHook(rt, mode, primary)); err != nil {
					t.Fatal(err)
				}
				_, err, recovered, returned := runScriptBoundary(rt, `
					const iter = seq[Symbol.iterator]();
					iter.next();
					Object.defineProperty(iter, "next", { get: fail });
					`+entry.script)
				switch mode {
				case "native_panic":
					if recovered != primary {
						t.Errorf("recovered = %v, want %v", recovered, primary)
					}
					if stopped != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
					}
				case "goexit":
					if returned {
						t.Error("Goexit was swallowed")
					}
					if stopped != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
					}
				case "interrupt":
					if !errors.Is(err, primary) {
						t.Errorf("err = %v, want %v", err, primary)
					}
					if stopped != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
					}
				case "js_throw":
					var ex *Exception
					if !errors.As(err, &ex) {
						t.Errorf("err = %v, want *Exception", err)
					}
					if stopped != 0 || len(rt.nativeIterators) != 1 {
						t.Errorf("JS throw must not close native source: stopped=%d registered=%d", stopped, len(rt.nativeIterators))
					}
					rt.Abort("cleanup")
					_ = rt.RunPromiseJob(func() {})
					return
				}
				assertPromiseBoundaryClean(t, rt)
			})
		}
	}
}

func TestWrapForValidIteratorReturnAndNextUnwind(t *testing.T) {
	primary := errors.New("wrapper method failure")

	t.Run("return", func(t *testing.T) {
		for _, mode := range []string{"native_panic", "goexit", "interrupt", "js_throw", "normal_non_closing"} {
			t.Run(mode, func(t *testing.T) {
				rt := New()
				stopped := 0
				if err := rt.Set("seq", makeStopSeq(&stopped, mode == "native_panic", 3)); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("fail", makeFailHook(rt, mode, primary)); err != nil {
					t.Fatal(err)
				}
				var script string
				if mode == "normal_non_closing" {
					script = `
						const iter = seq[Symbol.iterator]();
						const wrapped = Iterator.from(iter);
						wrapped.next();
						iter.return = function () { return { value: 99, done: false }; };
						const r = wrapped.return();
						if (r.value !== 99 || r.done !== false) throw new Error("unexpected return result");
						wrapped.next().value;
					`
				} else {
					script = `
						const iter = seq[Symbol.iterator]();
						const wrapped = Iterator.from(iter);
						wrapped.next();
						Object.defineProperty(iter, "return", { get: fail });
						wrapped.return();
					`
				}
				val, err, recovered, returned := runScriptBoundary(rt, script)
				switch mode {
				case "native_panic":
					if recovered != primary {
						t.Errorf("recovered = %v, want %v", recovered, primary)
					}
					if stopped != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
					}
				case "goexit":
					if returned {
						t.Error("Goexit was swallowed")
					}
					if stopped != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
					}
				case "interrupt":
					if !errors.Is(err, primary) {
						t.Errorf("err = %v, want %v", err, primary)
					}
					if stopped != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
					}
				case "js_throw":
					var ex *Exception
					if !errors.As(err, &ex) {
						t.Errorf("err = %v, want *Exception", err)
					}
					if stopped != 0 || len(rt.nativeIterators) != 1 {
						t.Errorf("JS throw must not close natively: stopped=%d registered=%d", stopped, len(rt.nativeIterators))
					}
					rt.Abort("cleanup")
					_ = rt.RunPromiseJob(func() {})
					return
				case "normal_non_closing":
					if err != nil || val.ToInteger() != 2 {
						t.Fatalf("val=%v err=%v, want 2", val, err)
					}
					if stopped != 0 || len(rt.nativeIterators) != 1 {
						t.Errorf("normal return prematurely closed source: stopped=%d registered=%d", stopped, len(rt.nativeIterators))
					}
					rt.Abort("cleanup")
					_ = rt.RunPromiseJob(func() {})
					return
				}
				assertPromiseBoundaryClean(t, rt)
			})
		}
	})

	t.Run("next_wrapped", func(t *testing.T) {
		for _, mode := range []string{"native_panic", "goexit", "interrupt", "js_throw", "normal"} {
			t.Run(mode, func(t *testing.T) {
				rt := New()
				stopped := 0
				if err := rt.Set("seq", makeStopSeq(&stopped, mode == "native_panic", 3)); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("fail", makeFailHook(rt, mode, primary)); err != nil {
					t.Fatal(err)
				}
				call2 := `fail();`
				if mode == "normal" {
					call2 = `return origNext.call(this);`
				}
				val, err, recovered, returned := runScriptBoundary(rt, `
					const iter = seq[Symbol.iterator]();
					const origNext = iter.next;
					let calls = 0;
					iter.next = function () {
						if (++calls === 1) return origNext.call(this);
						`+call2+`
					};
					const wrapped = Iterator.from(iter);
					wrapped.next();
					wrapped.next().value;
				`)
				switch mode {
				case "native_panic":
					if recovered != primary {
						t.Errorf("recovered = %v, want %v", recovered, primary)
					}
					if stopped != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
					}
				case "goexit":
					if returned {
						t.Error("Goexit was swallowed")
					}
					if stopped != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
					}
				case "interrupt":
					if !errors.Is(err, primary) {
						t.Errorf("err = %v, want %v", err, primary)
					}
					if stopped != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
					}
				case "js_throw":
					var ex *Exception
					if !errors.As(err, &ex) {
						t.Errorf("err = %v, want *Exception", err)
					}
					if stopped != 0 || len(rt.nativeIterators) != 1 {
						t.Errorf("JS throw must not close natively: stopped=%d registered=%d", stopped, len(rt.nativeIterators))
					}
					rt.Abort("cleanup")
					_ = rt.RunPromiseJob(func() {})
					return
				case "normal":
					if err != nil || val.ToInteger() != 2 {
						t.Fatalf("val=%v err=%v, want 2", val, err)
					}
					if stopped != 0 || len(rt.nativeIterators) != 1 {
						t.Errorf("normal wrapped next stopped source: stopped=%d registered=%d", stopped, len(rt.nativeIterators))
					}
					rt.Abort("cleanup")
					_ = rt.RunPromiseJob(func() {})
					return
				}
				assertPromiseBoundaryClean(t, rt)
			})
		}
	})
}

func TestCloseOnThrowAndEagerConsumersUnwind(t *testing.T) {
	primary := errors.New("eager consumer failure")

	t.Run("closeOnThrow_goexit_and_panic", func(t *testing.T) {
		for _, consumer := range []struct{ name, expr string }{
			{"reduce", `Iterator.from(seq).reduce(fail, 0)`},
			{"forEach", `Iterator.from(seq).forEach(fail)`},
			{"some", `Iterator.from(seq).some(fail)`},
			{"every", `Iterator.from(seq).every(fail)`},
			{"find", `Iterator.from(seq).find(fail)`},
			{"take_limit", `const it = seq[Symbol.iterator](); it.next(); Iterator.from(it).take({ valueOf: fail });`},
			{"drop_limit", `const it = seq[Symbol.iterator](); it.next(); Iterator.from(it).drop({ valueOf: fail });`},
		} {
			for _, mode := range []string{"native_panic", "goexit"} {
				t.Run(consumer.name+"/"+mode, func(t *testing.T) {
					rt := New()
					stopped := 0
					if err := rt.Set("seq", makeStopSeq(&stopped, mode == "native_panic", 3)); err != nil {
						t.Fatal(err)
					}
					if err := rt.Set("fail", makeFailHook(rt, mode, primary)); err != nil {
						t.Fatal(err)
					}
					_, _, recovered, returned := runScriptBoundary(rt, consumer.expr)
					if mode == "native_panic" {
						if recovered != primary {
							t.Errorf("recovered = %v, want %v", recovered, primary)
						}
					} else if returned {
						t.Error("Goexit was swallowed")
					}
					if stopped != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
					}
					assertPromiseBoundaryClean(t, rt)
				})
			}
		}
	})

	t.Run("closeOnThrow_js_exception_preserves_custom_return", func(t *testing.T) {
		rt := New()
		stopped, customReturnCalls := 0, 0
		if err := rt.Set("seq", makeStopSeq(&stopped, false, 3)); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("onCustomReturn", func() { customReturnCalls++ }); err != nil {
			t.Fatal(err)
		}
		_, err := rt.RunString(`
			const iter = seq[Symbol.iterator]();
			iter.return = function () { onCustomReturn(); return { value: undefined, done: false }; };
			Iterator.from(iter).forEach(() => { throw new Error("boom"); });
		`)
		var ex *Exception
		if !errors.As(err, &ex) || ex.Value().ToObject(rt).Get("message").String() != "boom" {
			t.Fatalf("err = %v, want boom", err)
		}
		if customReturnCalls != 1 || stopped != 0 {
			t.Errorf("customReturnCalls=%d stopped=%d, want 1/0", customReturnCalls, stopped)
		}
		rt.Abort("cleanup")
		_ = rt.RunPromiseJob(func() {})
	})

	t.Run("eager_stepValue_wrapped_next", func(t *testing.T) {
		for _, consumer := range []struct{ name, call string }{
			{"reduce", `Iterator.from(iter).reduce((a, b) => a + b)`},
			{"toArray", `Iterator.from(iter).toArray()`},
			{"forEach", `Iterator.from(iter).forEach(() => {})`},
			{"some", `Iterator.from(iter).some(() => false)`},
			{"every", `Iterator.from(iter).every(() => true)`},
			{"find", `Iterator.from(iter).find(() => false)`},
		} {
			for _, mode := range []string{"native_panic", "goexit", "interrupt", "js_throw"} {
				t.Run(consumer.name+"/"+mode, func(t *testing.T) {
					rt := New()
					stopped, returnGets := 0, 0
					if err := rt.Set("seq", makeStopSeq(&stopped, mode == "native_panic", 3)); err != nil {
						t.Fatal(err)
					}
					if err := rt.Set("fail", makeFailHook(rt, mode, primary)); err != nil {
						t.Fatal(err)
					}
					if err := rt.Set("onReturnGet", func() { returnGets++ }); err != nil {
						t.Fatal(err)
					}
					_, err, recovered, returned := runScriptBoundary(rt, `
						const iter = seq[Symbol.iterator]();
						Object.defineProperty(iter, "return", { get: onReturnGet });
						const origNext = iter.next;
						let calls = 0;
						iter.next = function () {
							if (++calls === 1) return origNext.call(this);
							fail();
						};
						`+consumer.call)
					switch mode {
					case "native_panic":
						if recovered != primary {
							t.Errorf("recovered = %v, want %v", recovered, primary)
						}
						if stopped != 1 || len(rt.nativeIterators) != 0 || returnGets != 0 {
							t.Errorf("stopped=%d registered=%d returnGets=%d, want 1/0/0", stopped, len(rt.nativeIterators), returnGets)
						}
					case "goexit":
						if returned {
							t.Error("Goexit was swallowed")
						}
						if stopped != 1 || len(rt.nativeIterators) != 0 || returnGets != 0 {
							t.Errorf("stopped=%d registered=%d returnGets=%d, want 1/0/0", stopped, len(rt.nativeIterators), returnGets)
						}
					case "interrupt":
						if !errors.Is(err, primary) {
							t.Errorf("err = %v, want %v", err, primary)
						}
						if stopped != 1 || len(rt.nativeIterators) != 0 || returnGets != 0 {
							t.Errorf("stopped=%d registered=%d returnGets=%d, want 1/0/0", stopped, len(rt.nativeIterators), returnGets)
						}
					case "js_throw":
						var ex *Exception
						if !errors.As(err, &ex) {
							t.Errorf("err = %v, want *Exception", err)
						}
						if stopped != 0 || returnGets != 0 {
							t.Errorf("JS stepValue throw must not close iterator: stopped=%d returnGets=%d", stopped, returnGets)
						}
						rt.Abort("cleanup")
						_ = rt.RunPromiseJob(func() {})
						return
					}
					assertPromiseBoundaryClean(t, rt)
				})
			}
		}
	})
}

func TestIteratorZipAndZipKeyedUnwind(t *testing.T) {
	primary := errors.New("zip failure")

	t.Run("zip_inputIter_failure", func(t *testing.T) {
		for _, mode := range []string{"native_panic", "goexit", "interrupt", "js_throw"} {
			t.Run(mode, func(t *testing.T) {
				rt := New()
				inputStopped, stopped1, stopped2 := 0, 0, 0
				if err := rt.Set("inputSeq", makeStopSeq(&inputStopped, false, 4)); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("seq1", makeStopSeq(&stopped1, mode == "native_panic", 3)); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("seq2", makeStopSeq(&stopped2, false, 3)); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("fail", makeFailHook(rt, mode, primary)); err != nil {
					t.Fatal(err)
				}
				_, err, recovered, returned := runScriptBoundary(rt, `
					const s1 = seq1[Symbol.iterator](); s1.next();
					const s2 = seq2[Symbol.iterator](); s2.next();
					const inputIter = inputSeq[Symbol.iterator]();
					const origNext = inputIter.next;
					const items = [s1, s2];
					let idx = 0;
					inputIter.next = function () {
						origNext.call(this);
						if (idx < items.length) return { value: items[idx++], done: false };
						fail();
					};
					Iterator.zip({ [Symbol.iterator]() { return inputIter; } });
				`)
				switch mode {
				case "native_panic":
					if recovered != primary {
						t.Errorf("recovered = %v, want %v", recovered, primary)
					}
					if inputStopped != 1 || stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stops=%d/%d/%d registered=%d, want 1/1/1/0", inputStopped, stopped1, stopped2, len(rt.nativeIterators))
					}
				case "goexit":
					if returned {
						t.Error("Goexit was swallowed")
					}
					if inputStopped != 1 || stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stops=%d/%d/%d registered=%d, want 1/1/1/0", inputStopped, stopped1, stopped2, len(rt.nativeIterators))
					}
				case "interrupt":
					if !errors.Is(err, primary) {
						t.Errorf("err = %v, want %v", err, primary)
					}
					if inputStopped != 1 || stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stops=%d/%d/%d registered=%d, want 1/1/1/0", inputStopped, stopped1, stopped2, len(rt.nativeIterators))
					}
				case "js_throw":
					var ex *Exception
					if !errors.As(err, &ex) {
						t.Errorf("err = %v, want *Exception", err)
					}
					if inputStopped != 0 || stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 1 {
						t.Errorf("JS throw: stops=%d/%d/%d registered=%d, want 0/1/1/1", inputStopped, stopped1, stopped2, len(rt.nativeIterators))
					}
					rt.Abort("cleanup")
					_ = rt.RunPromiseJob(func() {})
					return
				}
				assertPromiseBoundaryClean(t, rt)
			})
		}
	})

	t.Run("zip_getIteratorFlattenable_goexit", func(t *testing.T) {
		rt := New()
		inputStopped, stopped1 := 0, 0
		if err := rt.Set("inputSeq", makeStopSeq(&inputStopped, false, 4)); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("seq1", makeStopSeq(&stopped1, true, 3)); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("goexit", func() { runtime.Goexit() }); err != nil {
			t.Fatal(err)
		}
		_, _, _, returned := runScriptBoundary(rt, `
			const s1 = seq1[Symbol.iterator](); s1.next();
			const inputIter = inputSeq[Symbol.iterator]();
			const origNext = inputIter.next;
			const items = [s1, { [Symbol.iterator]: goexit }];
			let idx = 0;
			inputIter.next = function () {
				origNext.call(this);
				return { value: items[idx++], done: false };
			};
			Iterator.zip({ [Symbol.iterator]() { return inputIter; } });
		`)
		if returned {
			t.Error("Goexit was swallowed")
		}
		if inputStopped != 1 || stopped1 != 1 || len(rt.nativeIterators) != 0 {
			t.Errorf("inputStopped=%d stopped1=%d registered=%d, want 1/1/0", inputStopped, stopped1, len(rt.nativeIterators))
		}
		assertPromiseBoundaryClean(t, rt)
	})

	t.Run("zip_paddingIter_failure", func(t *testing.T) {
		for _, mode := range []string{"native_panic", "goexit", "interrupt", "js_throw"} {
			t.Run(mode, func(t *testing.T) {
				rt := New()
				paddingStopped, stopped1, stopped2 := 0, 0, 0
				if err := rt.Set("padSeq", makeStopSeq(&paddingStopped, false, 4)); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("seq1", makeStopSeq(&stopped1, mode == "native_panic", 3)); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("seq2", makeStopSeq(&stopped2, false, 3)); err != nil {
					t.Fatal(err)
				}
				if err := rt.Set("fail", makeFailHook(rt, mode, primary)); err != nil {
					t.Fatal(err)
				}
				_, err, recovered, returned := runScriptBoundary(rt, `
					const s1 = seq1[Symbol.iterator](); s1.next();
					const s2 = seq2[Symbol.iterator](); s2.next();
					const padIter = padSeq[Symbol.iterator]();
					const origNext = padIter.next;
					let calls = 0;
					padIter.next = function () {
						if (++calls === 1) return origNext.call(this);
						fail();
					};
					Iterator.zip([s1, s2], { mode: "longest", padding: { [Symbol.iterator]() { return padIter; } } });
				`)
				switch mode {
				case "native_panic":
					if recovered != primary {
						t.Errorf("recovered = %v, want %v", recovered, primary)
					}
					if paddingStopped != 1 || stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stops=%d/%d/%d registered=%d, want 1/1/1/0", paddingStopped, stopped1, stopped2, len(rt.nativeIterators))
					}
				case "goexit":
					if returned {
						t.Error("Goexit was swallowed")
					}
					if paddingStopped != 1 || stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stops=%d/%d/%d registered=%d, want 1/1/1/0", paddingStopped, stopped1, stopped2, len(rt.nativeIterators))
					}
				case "interrupt":
					if !errors.Is(err, primary) {
						t.Errorf("err = %v, want %v", err, primary)
					}
					if paddingStopped != 1 || stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stops=%d/%d/%d registered=%d, want 1/1/1/0", paddingStopped, stopped1, stopped2, len(rt.nativeIterators))
					}
				case "js_throw":
					var ex *Exception
					if !errors.As(err, &ex) {
						t.Errorf("err = %v, want *Exception", err)
					}
					if paddingStopped != 0 || stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 1 {
						t.Errorf("JS throw: stops=%d/%d/%d registered=%d, want 0/1/1/1", paddingStopped, stopped1, stopped2, len(rt.nativeIterators))
					}
					rt.Abort("cleanup")
					_ = rt.RunPromiseJob(func() {})
					return
				}
				assertPromiseBoundaryClean(t, rt)
			})
		}
	})

	t.Run("zipKeyed_setup_failure", func(t *testing.T) {
		for _, where := range []string{"iterables", "padding"} {
			for _, mode := range []string{"native_panic", "goexit"} {
				t.Run(where+"/"+mode, func(t *testing.T) {
					rt := New()
					stopped1, stopped2 := 0, 0
					if err := rt.Set("seq1", makeStopSeq(&stopped1, mode == "native_panic", 3)); err != nil {
						t.Fatal(err)
					}
					if err := rt.Set("seq2", makeStopSeq(&stopped2, false, 3)); err != nil {
						t.Fatal(err)
					}
					if err := rt.Set("fail", makeFailHook(rt, mode, primary)); err != nil {
						t.Fatal(err)
					}
					script := `
						const s1 = seq1[Symbol.iterator](); s1.next();
						const s2 = seq2[Symbol.iterator](); s2.next();
						const obj = { a: s1, b: s2 };
						Object.defineProperty(obj, "c", { enumerable: true, get: fail });
						Iterator.zipKeyed(obj);
					`
					if where == "padding" {
						script = `
							const s1 = seq1[Symbol.iterator](); s1.next();
							const s2 = seq2[Symbol.iterator](); s2.next();
							const pad = {};
							Object.defineProperty(pad, "a", { enumerable: true, get: fail });
							Iterator.zipKeyed({ a: s1, b: s2 }, { mode: "longest", padding: pad });
						`
					}
					_, _, recovered, returned := runScriptBoundary(rt, script)
					if mode == "native_panic" {
						if recovered != primary {
							t.Errorf("recovered = %v, want %v", recovered, primary)
						}
					} else if returned {
						t.Error("Goexit was swallowed")
					}
					if stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
						t.Errorf("stopped1=%d stopped2=%d registered=%d, want 1/1/0", stopped1, stopped2, len(rt.nativeIterators))
					}
					assertPromiseBoundaryClean(t, rt)
				})
			}
		}
	})

	t.Run("iteratorZip_step_failure", func(t *testing.T) {
		for _, zipMode := range []string{"shortest", "longest", "strict"} {
			for _, mode := range []string{"native_panic", "goexit", "interrupt", "js_throw"} {
				t.Run(zipMode+"/"+mode, func(t *testing.T) {
					rt := New()
					stopped1, stopped2 := 0, 0
					if err := rt.Set("seq1", makeStopSeq(&stopped1, mode == "native_panic", 3)); err != nil {
						t.Fatal(err)
					}
					if err := rt.Set("seq2", makeStopSeq(&stopped2, false, 3)); err != nil {
						t.Fatal(err)
					}
					if err := rt.Set("fail", makeFailHook(rt, mode, primary)); err != nil {
						t.Fatal(err)
					}
					// For strict mode, prepend a 1-element array so step 2
					// exhausts iters[0] and enters the strict stepDone() loop
					// on iters[1] (failing) and iters[2] (seq1, stop->Goexit).
					inputs := `[seq1, { [Symbol.iterator]() { return i2; } }]`
					if zipMode == "strict" {
						inputs = `[[1], { [Symbol.iterator]() { return i2; } }, seq1]`
					}
					_, err, recovered, returned := runScriptBoundary(rt, `
						const i2 = seq2[Symbol.iterator]();
						const origNext = i2.next;
						let calls = 0;
						i2.next = function () {
							if (++calls === 1) return origNext.call(this);
							fail();
						};
						const z = Iterator.zip(`+inputs+`, { mode: "`+zipMode+`" });
						z.next();
						z.next();
					`)
					switch mode {
					case "native_panic":
						if recovered != primary {
							t.Errorf("recovered = %v, want %v", recovered, primary)
						}
						if stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
							t.Errorf("stopped1=%d stopped2=%d registered=%d, want 1/1/0", stopped1, stopped2, len(rt.nativeIterators))
						}
					case "goexit":
						if returned {
							t.Error("Goexit was swallowed")
						}
						if stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
							t.Errorf("stopped1=%d stopped2=%d registered=%d, want 1/1/0", stopped1, stopped2, len(rt.nativeIterators))
						}
					case "interrupt":
						if !errors.Is(err, primary) {
							t.Errorf("err = %v, want %v", err, primary)
						}
						if stopped1 != 1 || stopped2 != 1 || len(rt.nativeIterators) != 0 {
							t.Errorf("stopped1=%d stopped2=%d registered=%d, want 1/1/0", stopped1, stopped2, len(rt.nativeIterators))
						}
					case "js_throw":
						var ex *Exception
						if !errors.As(err, &ex) {
							t.Errorf("err = %v, want *Exception", err)
						}
						if stopped1 != 1 || stopped2 != 0 || len(rt.nativeIterators) != 1 {
							t.Errorf("JS throw: stopped1=%d stopped2=%d registered=%d, want 1/0/1", stopped1, stopped2, len(rt.nativeIterators))
						}
						rt.Abort("cleanup")
						_ = rt.RunPromiseJob(func() {})
						return
					}
					assertPromiseBoundaryClean(t, rt)
				})
			}
		}
	})
}

func TestIteratorHelperDirectGoexitMarksCompleted(t *testing.T) {
	rt := New()
	stopped := 0
	if err := rt.Set("seq", makeStopSeq(&stopped, false, 3)); err != nil {
		t.Fatal(err)
	}
	if err := rt.Set("goexit", func() { runtime.Goexit() }); err != nil {
		t.Fatal(err)
	}
	_, _, _, returned := runScriptBoundary(rt, `
		globalThis.helper = Iterator.from(seq).map(goexit);
		helper.next();
	`)
	if returned {
		t.Error("Goexit was swallowed")
	}
	if stopped != 1 || len(rt.nativeIterators) != 0 {
		t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
	}
	assertPromiseBoundaryClean(t, rt)
	doneVal, err := rt.RunString(`helper.next().done`)
	if err != nil || !doneVal.ToBoolean() {
		t.Errorf("helper after Goexit: done=%v err=%v, want true/nil", doneVal, err)
	}
}

func TestIteratorFromHasInstanceAbruptClosesNativeIterator(t *testing.T) {
	modes := []string{"native_panic", "goexit", "interrupt", "overflow", "js_throw"}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			rt := New()
			rt.SetMaxCallStackSize(64)
			stopped := 0
			sentinel := errors.New("getPrototypeOf boom")
			if err := rt.Set("seq", makeStopSeq(&stopped, false, 3)); err != nil {
				t.Fatal(err)
			}
			if err := rt.Set("fail", func() {
				switch mode {
				case "native_panic":
					panic(sentinel)
				case "goexit":
					runtime.Goexit()
				case "interrupt":
					rt.Interrupt(sentinel)
					if _, err := rt.RunString("1"); err != nil {
						panic(err)
					}
				case "overflow":
					if _, err := rt.RunString(`(function r() { return r(); })()`); err != nil {
						panic(err)
					}
				case "js_throw":
					panic(rt.NewTypeError("js getPrototypeOf"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			_, err, recovered, returned := runScriptBoundary(rt, `
				const iter = seq[Symbol.iterator]();
				iter.next();
				const poison = new Proxy({}, { getPrototypeOf() { fail(); } });
				Object.setPrototypeOf(iter, poison);
				Iterator.from(iter);
			`)
			switch mode {
			case "native_panic":
				if recovered != any(sentinel) {
					t.Errorf("recovered = %#v, want sentinel", recovered)
				}
				if stopped != 1 || len(rt.nativeIterators) != 0 {
					t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
				}
			case "goexit":
				if returned {
					t.Error("Goexit was swallowed")
				}
				if stopped != 1 || len(rt.nativeIterators) != 0 {
					t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
				}
			case "interrupt":
				var ie *InterruptedError
				if !errors.As(err, &ie) {
					t.Errorf("err = %v, want *InterruptedError", err)
				}
				if stopped != 1 || len(rt.nativeIterators) != 0 {
					t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
				}
				rt.ClearInterrupt()
			case "overflow":
				var so *StackOverflowError
				if !errors.As(err, &so) {
					t.Errorf("err = %v, want *StackOverflowError", err)
				}
				if stopped != 1 || len(rt.nativeIterators) != 0 {
					t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
				}
			case "js_throw":
				var ex *Exception
				if !errors.As(err, &ex) {
					t.Errorf("err = %v, want *Exception", err)
				}
				if stopped != 0 || len(rt.nativeIterators) != 1 {
					t.Errorf("JS throw should leave iterator open: stopped=%d registered=%d, want 0/1", stopped, len(rt.nativeIterators))
				}
				rt.Abort("cleanup")
				_ = rt.RunPromiseJob(func() {})
				if stopped != 1 || len(rt.nativeIterators) != 0 {
					t.Errorf("after cleanup abort: stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
				}
				return
			}
			assertPromiseBoundaryClean(t, rt)
		})
	}
}
