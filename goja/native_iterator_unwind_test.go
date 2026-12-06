package goja

import (
	"errors"
	"iter"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestIterPullForwardsGoexit(t *testing.T) {
	src := func(yield func(int) bool) {
		defer runtime.Goexit()
		yield(1)
	}
	next, stop := iter.Pull(src)
	returned := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		next()
		stop()
		returned = true
	}()
	<-done
	if returned {
		t.Fatal("iter.Pull did not forward runtime.Goexit from stop")
	}
}

func TestPanicAfterNativeCleanupPrecedence(t *testing.T) {
	rt := New()
	nativePrimary := errors.New("native primary")
	secondary := errors.New("secondary cleanup panic")
	interruptPrimary := &InterruptedError{iface: "interrupt primary"}
	overflowPrimary := &StackOverflowError{}
	jsObjPrimary := rt.NewTypeError("js object primary")
	_, jsExErr := rt.RunString(`throw new TypeError("js exception primary")`)
	jsExPrimary := jsExErr.(*Exception)

	type cleanupMode int
	const (
		cleanupReturn cleanupMode = iota
		cleanupPanic
		cleanupGoexit
	)

	cases := []struct {
		name      string
		primary   any
		mode      cleanupMode
		wantPanic any // nil means expect Goexit (goroutine exits without recovering)
	}{
		{"native/return", nativePrimary, cleanupReturn, nativePrimary},
		{"native/panic", nativePrimary, cleanupPanic, nativePrimary},
		{"native/goexit", nativePrimary, cleanupGoexit, nativePrimary},
		{"interrupt/return", interruptPrimary, cleanupReturn, interruptPrimary},
		{"interrupt/panic", interruptPrimary, cleanupPanic, interruptPrimary},
		{"interrupt/goexit", interruptPrimary, cleanupGoexit, nil},
		{"overflow/return", overflowPrimary, cleanupReturn, overflowPrimary},
		{"overflow/panic", overflowPrimary, cleanupPanic, overflowPrimary},
		{"overflow/goexit", overflowPrimary, cleanupGoexit, nil},
		{"js_object/return", jsObjPrimary, cleanupReturn, jsObjPrimary},
		{"js_object/panic", jsObjPrimary, cleanupPanic, jsObjPrimary},
		{"js_object/goexit", jsObjPrimary, cleanupGoexit, nil},
		{"js_exception/return", jsExPrimary, cleanupReturn, jsExPrimary},
		{"js_exception/panic", jsExPrimary, cleanupPanic, jsExPrimary},
		{"js_exception/goexit", jsExPrimary, cleanupGoexit, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var recovered any
			var cleanupRan bool
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer func() { recovered = recover() }()
				panicAfterNativeCleanup(tc.primary, func() {
					cleanupRan = true
					switch tc.mode {
					case cleanupPanic:
						panic(secondary)
					case cleanupGoexit:
						runtime.Goexit()
					}
				})
			}()
			<-done
			if !cleanupRan {
				t.Fatal("cleanup did not run")
			}
			if recovered != tc.wantPanic {
				t.Fatalf("recovered = %#v (%T), want %#v (%T)", recovered, recovered, tc.wantPanic, tc.wantPanic)
			}
		})
	}
}

func TestCloseIteratorsUnwindContracts(t *testing.T) {
	t.Run("native_panic_with_stop_goexit", func(t *testing.T) {
		rt := New()
		primary := errors.New("return getter native panic")
		var order []int
		makeRecord := func(id int, panicReturn, stopGoexit bool) *iteratorRecord {
			src := func(yield func(int) bool) {
				defer func() {
					order = append(order, id)
					if stopGoexit {
						runtime.Goexit()
					}
				}()
				yield(1)
			}
			obj := rt.newGoIter(rt.wrapIterSeq(reflect.ValueOf(src)))
			rec := rt.getIteratorDirect(obj)
			_, ok := rec.stepValue()
			if !ok {
				t.Fatal("iterator did not yield")
			}
			if panicReturn {
				if err := obj.DefineAccessorProperty("return", rt.ToValue(func(FunctionCall) Value {
					panic(primary)
				}), nil, FLAG_TRUE, FLAG_TRUE); err != nil {
					t.Fatal(err)
				}
			}
			return rec
		}

		a := makeRecord(0, false, false)
		b := makeRecord(1, true, true) // closed first in reverse order
		var recovered any
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { recovered = recover() }()
			closeIterators([]*iteratorRecord{a, b}, nil)
		}()
		<-done
		if recovered != primary {
			t.Errorf("recovered = %v, want primary native panic %v", recovered, primary)
		}
		if !slices.Equal(order, []int{1, 0}) {
			t.Errorf("stop order = %v, want [1 0]", order)
		}
		if n := len(rt.nativeIterators); n != 0 {
			t.Errorf("nativeIterators = %d, want 0", n)
		}
		assertPromiseBoundaryClean(t, rt)
	})

	t.Run("js_return_error_then_native_panic_drains_all", func(t *testing.T) {
		rt := New()
		primary := errors.New("lower iterator native panic")
		stoppedA, stoppedB := 0, 0
		makeSeq := func(stopped *int, stopGoexit bool) *Object {
			src := func(yield func(int) bool) {
				defer func() {
					*stopped++
					if stopGoexit {
						runtime.Goexit()
					}
				}()
				yield(1)
			}
			return rt.newGoIter(rt.wrapIterSeq(reflect.ValueOf(src)))
		}
		objA := makeSeq(&stoppedA, false)
		objB := makeSeq(&stoppedB, true)
		recA := rt.getIteratorDirect(objA)
		recB := rt.getIteratorDirect(objB)
		recA.stepValue()
		recB.stepValue()
		if err := objB.DefineAccessorProperty("return", rt.ToValue(func(FunctionCall) Value {
			panic(rt.NewTypeError("js return failure"))
		}), nil, FLAG_TRUE, FLAG_TRUE); err != nil {
			t.Fatal(err)
		}
		if err := objA.DefineAccessorProperty("return", rt.ToValue(func(FunctionCall) Value {
			panic(primary)
		}), nil, FLAG_TRUE, FLAG_TRUE); err != nil {
			t.Fatal(err)
		}

		var recovered any
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { recovered = recover() }()
			closeIterators([]*iteratorRecord{recA, recB}, nil)
		}()
		<-done
		if recovered != primary {
			t.Errorf("recovered = %v, want %v", recovered, primary)
		}
		if stoppedA != 1 || stoppedB != 1 || len(rt.nativeIterators) != 0 {
			t.Errorf("stoppedA=%d stoppedB=%d registered=%d, want 1/1/0", stoppedA, stoppedB, len(rt.nativeIterators))
		}
	})

	t.Run("js_return_error_then_goexit_drains_all", func(t *testing.T) {
		rt := New()
		stoppedA, stoppedB := 0, 0
		makeSeq := func(stopped *int) *Object {
			src := func(yield func(int) bool) {
				defer func() { *stopped++ }()
				yield(1)
			}
			return rt.newGoIter(rt.wrapIterSeq(reflect.ValueOf(src)))
		}
		objA := makeSeq(&stoppedA)
		objB := makeSeq(&stoppedB)
		recA := rt.getIteratorDirect(objA)
		recB := rt.getIteratorDirect(objB)
		recA.stepValue()
		recB.stepValue()
		if err := objB.DefineAccessorProperty("return", rt.ToValue(func(FunctionCall) Value {
			panic(rt.NewTypeError("js return failure"))
		}), nil, FLAG_TRUE, FLAG_TRUE); err != nil {
			t.Fatal(err)
		}
		if err := objA.DefineAccessorProperty("return", rt.ToValue(func(FunctionCall) Value {
			runtime.Goexit()
			return nil
		}), nil, FLAG_TRUE, FLAG_TRUE); err != nil {
			t.Fatal(err)
		}

		returned := false
		done := make(chan struct{})
		go func() {
			defer close(done)
			closeIterators([]*iteratorRecord{recA, recB}, nil)
			returned = true
		}()
		<-done
		if returned {
			t.Error("Goexit was swallowed")
		}
		if stoppedA != 1 || stoppedB != 1 || len(rt.nativeIterators) != 0 {
			t.Errorf("stoppedA=%d stoppedB=%d registered=%d, want 1/1/0", stoppedA, stoppedB, len(rt.nativeIterators))
		}
	})

	t.Run("normal_return_live_generator_preserved_on_lower_panic", func(t *testing.T) {
		rt := New()
		primary := errors.New("lower native panic")
		val, err := rt.RunString(`
			const g = (function* () {
				try {
					yield 1;
				} finally {
					yield 2;
					yield 3;
				}
			})();
			g.next();
			g;
		`)
		if err != nil {
			t.Fatal(err)
		}
		genObj := val.(*Object)
		stoppedA := 0
		objA := rt.newGoIter(rt.wrapIterSeq(reflect.ValueOf(func(yield func(int) bool) {
			defer func() { stoppedA++ }()
			yield(1)
		})))
		recA := rt.getIteratorDirect(objA)
		recA.stepValue()
		if err := objA.DefineAccessorProperty("return", rt.ToValue(func(FunctionCall) Value {
			panic(primary)
		}), nil, FLAG_TRUE, FLAG_TRUE); err != nil {
			t.Fatal(err)
		}
		recGen := rt.getIteratorDirect(genObj)

		var recovered any
		func() {
			defer func() { recovered = recover() }()
			closeIterators([]*iteratorRecord{recA, recGen}, nil)
		}()
		if recovered != primary {
			t.Fatalf("recovered = %v, want %v", recovered, primary)
		}
		if stoppedA != 1 || len(rt.nativeIterators) != 0 {
			t.Fatalf("stoppedA=%d registered=%d", stoppedA, len(rt.nativeIterators))
		}
		// recGen.returnIter() succeeded normally (yielding 2 from finally);
		// the later panic on recA must NOT have closed the still-live generator.
		nextVal, err := rt.RunString(`g.next().value`)
		if err != nil || nextVal.ToInteger() != 3 {
			t.Fatalf("live generator after lower panic: value=%v err=%v, want 3", nextVal, err)
		}
	})

	t.Run("direct_goexit_in_return_drains_remaining", func(t *testing.T) {
		rt := New()
		var order []int
		makeRec := func(id int, goexit bool) *iteratorRecord {
			src := func(yield func(int) bool) {
				defer func() {
					order = append(order, id)
					if goexit {
						runtime.Goexit()
					}
				}()
				yield(1)
			}
			rec := rt.getIteratorDirect(rt.newGoIter(rt.wrapIterSeq(reflect.ValueOf(src))))
			rec.stepValue()
			return rec
		}
		a, b := makeRec(0, false), makeRec(1, true)
		returned := false
		done := make(chan struct{})
		go func() {
			defer close(done)
			closeIterators([]*iteratorRecord{a, b}, nil)
			returned = true
		}()
		<-done
		if returned {
			t.Error("Goexit was swallowed")
		}
		if !slices.Equal(order, []int{1, 0}) {
			t.Errorf("order = %v, want [1 0]", order)
		}
		if len(rt.nativeIterators) != 0 {
			t.Errorf("nativeIterators = %d, want 0", len(rt.nativeIterators))
		}
	})
}

func TestRestoreStacksUnwindContracts(t *testing.T) {
	t.Run("direct_goexit_drains_remaining", func(t *testing.T) {
		rt := New()
		var order []int
		makeRec := func(id int, goexit bool) *iteratorRecord {
			src := func(yield func(int) bool) {
				defer func() {
					order = append(order, id)
					if goexit {
						runtime.Goexit()
					}
				}()
				yield(1)
			}
			rec := rt.getIteratorDirect(rt.newGoIter(rt.wrapIterSeq(reflect.ValueOf(src))))
			rec.stepValue()
			return rec
		}
		a, b := makeRec(0, false), makeRec(1, true)
		rt.vm.iterStack = append(rt.vm.iterStack, iterStackItem{iter: a}, iterStackItem{iter: b})
		returned := false
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = rt.vm.restoreStacks(0, 0)
			returned = true
		}()
		<-done
		if returned {
			t.Error("Goexit was swallowed")
		}
		if !slices.Equal(order, []int{1, 0}) {
			t.Errorf("order = %v, want [1 0]", order)
		}
		if len(rt.vm.iterStack) != 0 || len(rt.nativeIterators) != 0 {
			t.Errorf("iterStack=%d nativeIterators=%d, want 0/0", len(rt.vm.iterStack), len(rt.nativeIterators))
		}
	})

	t.Run("js_return_error_then_outer_native_panic_drains_both", func(t *testing.T) {
		rt := New()
		primary := errors.New("outer return native panic")
		stoppedOuter, stoppedInner := 0, 0
		if err := rt.Set("outerSeq", func(yield func(int) bool) {
			defer func() {
				stoppedOuter++
				runtime.Goexit()
			}()
			yield(1)
		}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("innerSeq", func(yield func(int) bool) {
			defer func() { stoppedInner++ }()
			yield(1)
		}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("failOuter", func() { panic(primary) }); err != nil {
			t.Fatal(err)
		}
		var recovered any
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { recovered = recover() }()
			_, _ = rt.RunString(`
				const outerIter = outerSeq[Symbol.iterator]();
				Object.defineProperty(outerIter, "return", { get: failOuter });
				const innerIter = innerSeq[Symbol.iterator]();
				Object.defineProperty(innerIter, "return", { get() { throw new Error("inner js fail"); } });
				try {
					for (const o of { [Symbol.iterator]() { return outerIter; } }) {
						for (const i of { [Symbol.iterator]() { return innerIter; } }) {
							throw "unwind";
						}
					}
				} catch {}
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
	})

	t.Run("normal_return_live_generator_preserved_on_outer_panic", func(t *testing.T) {
		rt := New()
		primary := errors.New("outer native panic")
		stoppedOuter := 0
		if err := rt.Set("outerSeq", func(yield func(int) bool) {
			defer func() { stoppedOuter++ }()
			yield(1)
		}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("failOuter", func() { panic(primary) }); err != nil {
			t.Fatal(err)
		}
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_, _ = rt.RunString(`
				const outerIter = outerSeq[Symbol.iterator]();
				Object.defineProperty(outerIter, "return", { get: failOuter });
				globalThis.innerGen = (function* () {
					try {
						yield 1;
					} finally {
						yield 2;
						yield 3;
					}
				})();
				try {
					for (const o of { [Symbol.iterator]() { return outerIter; } }) {
						for (const i of innerGen) {
							throw "unwind";
						}
					}
				} catch {}
			`)
		}()
		if recovered != primary {
			t.Fatalf("recovered = %v, want %v", recovered, primary)
		}
		if stoppedOuter != 1 || len(rt.nativeIterators) != 0 {
			t.Fatalf("stoppedOuter=%d registered=%d", stoppedOuter, len(rt.nativeIterators))
		}
		v, err := rt.RunString(`innerGen.next().value`)
		if err != nil || v.ToInteger() != 3 {
			t.Fatalf("innerGen.next().value = %v err=%v, want 3", v, err)
		}
	})
}

func TestGoIteratorNextResultVMBoundaryStopGoexit(t *testing.T) {
	t.Run("seq2_error_through_vm_no_js_hooks_mid_goexit", func(t *testing.T) {
		rt := New()
		stopped, outerReturns, caught := 0, 0, 0
		if err := rt.Set("seq", func(yield func(int, error) bool) {
			defer func() {
				stopped++
				runtime.Goexit()
			}()
			yield(1, errors.New("seq2 yielded error"))
		}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("onOuterReturn", func() { outerReturns++ }); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("onCatch", func() { caught++ }); err != nil {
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
				try {
					for (const o of outer) {
						seq[Symbol.iterator]().next();
					}
				} catch (e) {
					onCatch();
				}
			`)
			returned = true
		}()
		<-done
		if returned {
			t.Error("Goexit from stop was swallowed")
		}
		if recovered != nil {
			t.Errorf("unexpected panic above Goexit: %v (%T)", recovered, recovered)
		}
		if outerReturns != 0 {
			t.Errorf("outer JS return() ran %d times mid-Goexit, want 0", outerReturns)
		}
		if caught != 0 {
			t.Errorf("JS catch ran %d times mid-Goexit, want 0", caught)
		}
		if stopped != 1 || len(rt.nativeIterators) != 0 {
			t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
		}
		assertPromiseBoundaryClean(t, rt)
		if v, err := rt.RunString(`21 + 21`); err != nil || v.ToInteger() != 42 {
			t.Errorf("runtime reuse failed: v=%v err=%v", v, err)
		}
	})

	t.Run("to_value_type_error_through_vm_no_js_hooks_mid_goexit", func(t *testing.T) {
		rt := New()
		foreign := New().NewObject()
		stopped, outerReturns := 0, 0
		if err := rt.Set("seq", func(yield func(*Object) bool) {
			defer func() {
				stopped++
				runtime.Goexit()
			}()
			yield(foreign)
		}); err != nil {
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
				for (const o of outer) {
					seq[Symbol.iterator]().next();
				}
			`)
			returned = true
		}()
		<-done
		if returned {
			t.Error("Goexit from stop was swallowed")
		}
		if recovered != nil {
			t.Errorf("unexpected panic above Goexit: %v (%T)", recovered, recovered)
		}
		if outerReturns != 0 {
			t.Errorf("outer JS return() ran %d times mid-Goexit, want 0", outerReturns)
		}
		if stopped != 1 || len(rt.nativeIterators) != 0 {
			t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
		}
		assertPromiseBoundaryClean(t, rt)
		if v, err := rt.RunString(`21 + 21`); err != nil || v.ToInteger() != 42 {
			t.Errorf("runtime reuse failed: v=%v err=%v", v, err)
		}
	})

	t.Run("native_panic_in_next_preserved_through_vm_across_stop_goexit", func(t *testing.T) {
		rt := New()
		primary := errors.New("native next panic")
		stopped, outerReturns := 0, 0
		iterObj := rt.newGoIter(
			func(Value) (Value, bool) { panic(primary) },
			func() {
				stopped++
				runtime.Goexit()
			},
		)
		if err := rt.Set("iterObj", iterObj); err != nil {
			t.Fatal(err)
		}
		if err := rt.Set("onOuterReturn", func() { outerReturns++ }); err != nil {
			t.Fatal(err)
		}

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
				for (const o of outer) {
					for (const v of { [Symbol.iterator]() { return iterObj; } }) {}
				}
			`)
		}()
		<-done
		if recovered != primary {
			t.Errorf("recovered = %v, want %v", recovered, primary)
		}
		if outerReturns != 0 {
			t.Errorf("outer JS return() ran %d times during native panic, want 0", outerReturns)
		}
		if stopped != 1 || len(rt.nativeIterators) != 0 {
			t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
		}
		assertPromiseBoundaryClean(t, rt)
		if v, err := rt.RunString(`21 + 21`); err != nil || v.ToInteger() != 42 {
			t.Errorf("runtime reuse failed: v=%v err=%v", v, err)
		}
	})

	t.Run("to_value_type_error_preserved_across_stop_panic", func(t *testing.T) {
		rt := New()
		foreign := New().NewObject()
		stopped := 0
		if err := rt.Set("seq", func(yield func(*Object) bool) {
			defer func() {
				stopped++
				panic("secondary stop panic")
			}()
			yield(foreign)
		}); err != nil {
			t.Fatal(err)
		}
		_, err := rt.RunString(`for (const v of seq) {}`)
		var ex *Exception
		if !errors.As(err, &ex) || !strings.Contains(ex.Value().String(), "Illegal runtime transition") {
			t.Fatalf("err = %v, want Illegal runtime transition TypeError", err)
		}
		if stopped != 1 || len(rt.nativeIterators) != 0 {
			t.Errorf("stopped=%d registered=%d, want 1/0", stopped, len(rt.nativeIterators))
		}
		assertPromiseBoundaryClean(t, rt)
	})
}

func TestIteratorRecordIterateNativePanicAcrossInnerStopGoexit(t *testing.T) {
	rt := New()
	primary := errors.New("inner native panic in iterate step")
	stoppedOuter, stoppedInner := 0, 0
	if err := rt.Set("outerSeq", func(yield func(int) bool) {
		defer func() { stoppedOuter++ }()
		yield(1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Set("innerSeq", func(yield func(int) bool) {
		defer func() {
			stoppedInner++
			runtime.Goexit()
		}()
		yield(1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Set("fail", func() { panic(primary) }); err != nil {
		t.Fatal(err)
	}

	var recovered any
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { recovered = recover() }()
		_, _ = rt.RunString(`
			Promise.resolve = function () {
				for (const x of innerSeq) {
					fail();
				}
			};
			Promise.all(outerSeq);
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
