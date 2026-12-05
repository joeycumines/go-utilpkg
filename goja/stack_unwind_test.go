package goja

import "testing"

func TestDirectCallThrowRestoresStackPointer(t *testing.T) {
	tests := []struct {
		name   string
		setup  string
		invoke func(*Object)
	}{
		{
			name: "throwing getter",
			setup: `
				const bad = {};
				Object.defineProperty(bad, "name", {
					get: function() { throw bad; },
				});
				bad;
			`,
			invoke: func(obj *Object) {
				_ = obj.Get("name")
			},
		},
		{
			name: "throwing toString",
			setup: `
				const bad = {};
				bad.toString = function() { throw bad; };
				bad;
			`,
			invoke: func(obj *Object) {
				_ = obj.String()
			},
		},
		{
			name: "throwing Symbol.toPrimitive",
			setup: `
				const bad = {};
				bad[Symbol.toPrimitive] = function() { throw bad; };
				bad;
			`,
			invoke: func(obj *Object) {
				_ = obj.String()
			},
		},
		{
			name: "bound Reflect.construct throwing field initializer",
			setup: `
				class BadField {
					x = (() => { throw new Error("field boom"); })();
				}
				const bad = {};
				Object.defineProperty(bad, "name", {
					get: Reflect.construct.bind(null, BadField, []),
				});
				bad;
			`,
			invoke: func(obj *Object) {
				_ = obj.Get("name")
			},
		},
		{
			name: "bound eval runtime throw",
			setup: `
				const bad = {};
				Object.defineProperty(bad, "name", {
					get: eval.bind(null, "throw new Error('eval boom')"),
				});
				bad;
			`,
			invoke: func(obj *Object) {
				_ = obj.Get("name")
			},
		},
		{
			name: "bound eval syntax error",
			setup: `
				const bad = {};
				Object.defineProperty(bad, "name", {
					get: eval.bind(null, "syntax {{{"),
				});
				bad;
			`,
			invoke: func(obj *Object) {
				_ = obj.Get("name")
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := New()
			v, err := r.RunString(tc.setup)
			if err != nil {
				t.Fatalf("setup failed: %v", err)
			}
			obj := v.ToObject(r)

			var recovered any
			func() {
				defer func() {
					recovered = recover()
				}()
				tc.invoke(obj)
			}()
			if recovered == nil {
				t.Fatal("expected panic from throwing JS callback")
			}
			if r.vm.sp != 0 {
				t.Fatalf("vm.sp = %d after direct call throw, want 0", r.vm.sp)
			}
			if len(r.vm.callStack) != 0 {
				t.Fatalf("len(vm.callStack) = %d after direct call throw, want 0", len(r.vm.callStack))
			}

			wmVal, err := r.RunString(`new WeakMap()`)
			if err != nil {
				t.Fatalf("new WeakMap() failed: %v", err)
			}
			wm := wmVal.ToObject(r)
			setFn, ok := AssertFunction(wm.Get("set"))
			if !ok {
				t.Fatal("WeakMap.prototype.set is not callable")
			}
			key := r.NewObject()
			if _, err := setFn(wm, key, r.ToValue("ok")); err != nil {
				t.Fatalf("WeakMap.set after direct call throw failed: %v", err)
			}
			if r.vm.sp != 0 {
				t.Fatalf("vm.sp = %d after AssertFunction, want 0", r.vm.sp)
			}
		})
	}
}

func TestClearStackAndLeaveResetStaleStackPointer(t *testing.T) {
	r := New()
	wmVal, err := r.RunString(`new WeakMap()`)
	if err != nil {
		t.Fatalf("new WeakMap() failed: %v", err)
	}
	wm := wmVal.ToObject(r)
	setFn, ok := AssertFunction(wm.Get("set"))
	if !ok {
		t.Fatal("WeakMap.prototype.set is not callable")
	}

	// Simulate an unwound non-returning direct call that left sp > 0 with an empty callStack.
	r.vm.stack.expand(4)
	r.vm.sp = 4

	key := r.NewObject()
	if _, err := setFn(wm, key, r.ToValue("survived")); err != nil {
		t.Fatalf("WeakMap.set with stale vm.sp failed: %v", err)
	}
	if r.vm.sp != 0 || r.vm.stack != nil {
		t.Fatalf("after runWrapped: sp=%d stackLen=%d, want sp=0 stack=nil", r.vm.sp, len(r.vm.stack))
	}

	// Also verify leaveAbrupt resets sp alongside stack.
	r.vm.stack.expand(3)
	r.vm.sp = 3
	r.leaveAbrupt()
	if r.vm.sp != 0 || r.vm.stack != nil {
		t.Fatalf("after leaveAbrupt: sp=%d stackLen=%d, want sp=0 stack=nil", r.vm.sp, len(r.vm.stack))
	}
}

func TestClearStackClampsOversizedStackPointer(t *testing.T) {
	r := New()
	r.vm.stack.expand(2)
	r.vm.sp = len(r.vm.stack) + 2
	r.vm.clearStack()
	if r.vm.sp != len(r.vm.stack) || len(r.vm.stack) != 3 {
		t.Fatalf("after clearStack: sp=%d stackLen=%d, want sp=3 stackLen=3", r.vm.sp, len(r.vm.stack))
	}
}

func TestPromiseTryNativeNilReturn(t *testing.T) {
	r := New()
	if err := r.Set("nativeNil", func(FunctionCall) Value { return nil }); err != nil {
		t.Fatalf("set nativeNil: %v", err)
	}
	v, err := r.RunString(`
		let resolvedWith = "unset";
		class CustomPromise {
			constructor(executor) {
				executor(
					function(x) { resolvedWith = Boolean(x); },
					function() {},
				);
			}
		}
		class BooleanResolvePromise {
			constructor(executor) {
				executor(Boolean, function() {});
			}
		}
		Promise.try.call(CustomPromise, nativeNil);
		Promise.try.call(BooleanResolvePromise, nativeNil);
		resolvedWith;
	`)
	if err != nil {
		t.Fatalf("Promise.try with native nil return failed: %v", err)
	}
	if v.ToBoolean() {
		t.Fatalf("resolvedWith = %v, want false", v)
	}
}

func TestDirectCallStackOverflowRestoresStackPointerAndPC(t *testing.T) {
	r := New()
	fnVal, err := r.RunString(`(function(a) { return a; })`)
	if err != nil {
		t.Fatalf("compile fn: %v", err)
	}
	fnObj := fnVal.ToObject(r)
	fn, ok := fnObj.self.assertCallable()
	if !ok {
		t.Fatal("function is not callable")
	}

	r.vm.maxCallStackSize = -1
	r.vm.pc = 7
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		fn(FunctionCall{This: _undefined, Arguments: []Value{r.ToValue(1)}})
	}()
	if _, ok := recovered.(*StackOverflowError); !ok {
		t.Fatalf("recovered = %T (%v), want *StackOverflowError", recovered, recovered)
	}
	if r.vm.sp != 0 {
		t.Fatalf("vm.sp = %d after pushCtx stack overflow, want 0", r.vm.sp)
	}
	if r.vm.pc != 7 {
		t.Fatalf("vm.pc = %d after pushCtx stack overflow, want 7", r.vm.pc)
	}
}

func TestNodeValueDescriptionMemberUnresolved(t *testing.T) {
	r := New()
	got := nodeValueDescription(memberUnresolved{valueUnresolved{r: r, ref: "missing"}})
	if got != "undefined" {
		t.Fatalf("nodeValueDescription(memberUnresolved) = %q, want %q", got, "undefined")
	}
}
