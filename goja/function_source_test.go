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
