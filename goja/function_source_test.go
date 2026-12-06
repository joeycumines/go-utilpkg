package goja

import "testing"

func TestFunctionToStringImmutableMetadata(t *testing.T) {
	for _, function := range []struct {
		name, expression, source string
	}{
		{"native", "Math.max", "function max() { [native code] }"},
		{"templated", "Object", "function Object() { [native code] }"},
		{"function_prototype", "Function.prototype", "function () { [native code] }"},
		{"bound", "(function target() {}).bind(null)", "function () { [native code] }"},
		{"arrow", "(() => {})", "() => {}"},
		{"ordinary", "(function sample() {})", "function sample() {}"},
		{"async", "(async function sample() {})", "async function sample() {}"},
		{"generator", "(function* sample() {})", "function* sample() {}"},
		{"host_native", "hostNative", ""},
		{"host_reflected", "hostReflected", ""},
	} {
		for _, mutation := range []struct{ name, source string }{
			{"changed", `Object.defineProperty(target, "name", {value: "changed"});`},
			{"accessor", `Object.defineProperty(target, "name", {get: observed});`},
			{"object", `Object.defineProperty(target, "name", {value: {toString: observed, [Symbol.toPrimitive]: observed}});`},
			{"inherited_accessor", `delete target.name; Object.defineProperty(Function.prototype, "name", {get: observed});`},
		} {
			t.Run(function.name+"/"+mutation.name, func(t *testing.T) {
				runtime := New()
				if err := runtime.Set("hostNative", func(FunctionCall) Value { return _undefined }); err != nil {
					t.Fatal(err)
				}
				if err := runtime.Set("hostReflected", func() int { return 42 }); err != nil {
					t.Fatal(err)
				}
				want := function.source
				if want == "" {
					// Host functions start with their Go symbol's name, which
					// contains compiler-generated closure names. The source must
					// retain that initial name after the public property changes.
					name := runtime.Get(function.expression).ToObject(runtime).Get("name").String()
					want = "function " + name + "() { [native code] }"
				}
				value, err := runtime.RunString(`(() => {
					let calls = 0;
					function observed() { calls++; throw new Error("function metadata observed"); }
					const stringify = Function.prototype.toString;
					const target = ` + function.expression + `;
					Object.defineProperty(target, "toString", {get: observed});
					Object.defineProperty(target, Symbol.toPrimitive, {get: observed});
					` + mutation.source + `
					const result = Reflect.apply(stringify, target, []);
					if (calls !== 0) throw new Error("function metadata calls: " + calls);
					return result;
				})()`)
				if err != nil {
					t.Fatal(err)
				}
				// The resulting source is an immutable primitive; formatting it
				// away from the owner must not return to the receiver's hooks.
				formatted := make(chan string, 1)
				go func() { formatted <- value.String() }()
				if got := <-formatted; got != want {
					t.Fatalf("source = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestFunctionToStringCallableProxies(t *testing.T) {
	const SCRIPT = `
		(() => {
			const stringify = Function.prototype.toString;
			let calls = 0;
			function observed() { calls++; throw new Error("proxy observed"); }
			const traps = {
				get: observed,
				getPrototypeOf: observed,
				getOwnPropertyDescriptor: observed,
				ownKeys: observed,
			};
			const revokedFunction = Proxy.revocable(() => {}, traps);
			revokedFunction.revoke();
			for (const target of [
				new Proxy(() => {}, traps),
				new Proxy(new Proxy(() => {}, traps), traps),
				revokedFunction.proxy,
			]) {
				const source = Reflect.apply(stringify, target, []);
				if (source !== "function () { [native code] }") throw new Error(source);
			}
			const revokedObject = Proxy.revocable({}, traps);
			revokedObject.revoke();
			for (const target of [{}, new Proxy({}, traps), revokedObject.proxy, null, 42]) {
				let rejected = false;
				try { Reflect.apply(stringify, target, []); }
				catch (error) { rejected = error instanceof TypeError; }
				if (!rejected) throw new Error("non-callable receiver was accepted");
			}
			if (calls !== 0) throw new Error("proxy calls: " + calls);
			return true;
		})()
	`
	testScript(SCRIPT, valueTrue, t)
}

func TestNewNativeFuncAndConstructor(t *testing.T) {
	t.Run("func_metadata_and_immutability", func(t *testing.T) {
		rt := New()
		fn := rt.NewNativeFunc(func(call FunctionCall) Value {
			return rt.ToValue(call.Argument(0).ToInteger() + 1)
		}, "atob", 1)
		if err := rt.Set("atob", fn); err != nil {
			t.Fatal(err)
		}
		_, err := rt.RunString(`(() => {
			if (atob(41) !== 42) throw new Error("unexpected call result");
			const nameDesc = Object.getOwnPropertyDescriptor(atob, "name");
			if (!nameDesc || nameDesc.value !== "atob" || nameDesc.writable || nameDesc.enumerable || !nameDesc.configurable) {
				throw new Error("unexpected name descriptor");
			}
			const lenDesc = Object.getOwnPropertyDescriptor(atob, "length");
			if (!lenDesc || lenDesc.value !== 1 || lenDesc.writable || lenDesc.enumerable || !lenDesc.configurable) {
				throw new Error("unexpected length descriptor");
			}
			if (Function.prototype.toString.call(atob) !== "function atob() { [native code] }") {
				throw new Error("unexpected toString: " + Function.prototype.toString.call(atob));
			}
			let nonConstructable = false;
			try { new atob(); } catch (e) { nonConstructable = e instanceof TypeError; }
			if (!nonConstructable) throw new Error("NewNativeFunc must not be constructable");

			let calls = 0;
			Object.defineProperty(atob, "name", { get() { calls++; throw new Error("observed"); } });
			if (Function.prototype.toString.call(atob) !== "function atob() { [native code] }") {
				throw new Error("mutated name leaked into toString");
			}
			if (calls !== 0) throw new Error("name getter observed");
		})()`)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("constructor_metadata_and_immutability", func(t *testing.T) {
		rt := New()
		ctor := rt.NewNativeConstructor(func(call ConstructorCall) *Object {
			_ = call.This.Set("value", call.Argument(0))
			return call.This
		}, "SampleCtor", 2)
		if err := rt.Set("SampleCtor", ctor); err != nil {
			t.Fatal(err)
		}
		_, err := rt.RunString(`(() => {
			const inst = new SampleCtor("ok");
			if (!(inst instanceof SampleCtor) || inst.value !== "ok") {
				throw new Error("unexpected constructed instance");
			}
			const nameDesc = Object.getOwnPropertyDescriptor(SampleCtor, "name");
			if (!nameDesc || nameDesc.value !== "SampleCtor" || nameDesc.writable || nameDesc.enumerable || !nameDesc.configurable) {
				throw new Error("unexpected ctor name descriptor");
			}
			const lenDesc = Object.getOwnPropertyDescriptor(SampleCtor, "length");
			if (!lenDesc || lenDesc.value !== 2 || lenDesc.writable || lenDesc.enumerable || !lenDesc.configurable) {
				throw new Error("unexpected ctor length descriptor");
			}
			if (Function.prototype.toString.call(SampleCtor) !== "function SampleCtor() { [native code] }") {
				throw new Error("unexpected ctor toString: " + Function.prototype.toString.call(SampleCtor));
			}
			let calls = 0;
			Object.defineProperty(SampleCtor, "name", { get() { calls++; throw new Error("observed"); } });
			if (Function.prototype.toString.call(SampleCtor) !== "function SampleCtor() { [native code] }") {
				throw new Error("mutated ctor name leaked into toString");
			}
			if (calls !== 0) throw new Error("ctor name getter observed");
		})()`)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("go_iterator_return_source", func(t *testing.T) {
		rt := New()
		seq := func(yield func(int) bool) {
			_ = yield(1)
		}
		if err := rt.Set("seq", seq); err != nil {
			t.Fatal(err)
		}
		_, err := rt.RunString(`(() => {
			const iter = seq[Symbol.iterator]();
			try {
				if (iter.return.name !== "return") throw new Error("unexpected name: " + iter.return.name);
				const src = Function.prototype.toString.call(iter.return);
				if (src !== "function return() { [native code] }") {
					throw new Error("unexpected return toString: " + src);
				}
			} finally {
				iter.return();
			}
		})()`)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("invalid_arguments_panic", func(t *testing.T) {
		rt := New()
		assertPanics := func(name string, fn func()) {
			t.Helper()
			defer func() {
				if recover() == nil {
					t.Fatalf("%s: expected panic", name)
				}
			}()
			fn()
		}
		assertPanics("nil_func", func() { rt.NewNativeFunc(nil, "f", 0) })
		assertPanics("negative_func_length", func() { rt.NewNativeFunc(func(FunctionCall) Value { return _undefined }, "f", -1) })
		assertPanics("nil_ctor", func() { rt.NewNativeConstructor(nil, "C", 0) })
		assertPanics("negative_ctor_length", func() { rt.NewNativeConstructor(func(ConstructorCall) *Object { return nil }, "C", -1) })
	})
}
