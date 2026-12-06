package gojaeventloop

import (
	"strings"
	"testing"

	"github.com/joeycumines/goja"
)

// These descriptions and the absence of receiver observations are checked
// against Node.js v26.5.0. All six wrappers share constructor validation.
func TestNodePromiseConstructorDescriptionDoesNotObserveReceiver(t *testing.T) {
	const SCRIPT = `
		(() => {
			const NativeTypeError = TypeError;
			let calls = 0;
			function observed() { calls++; throw new Error("constructor receiver observed"); }
			function poison(value) {
				for (const key of ["valueOf", Symbol.toPrimitive]) {
					Object.defineProperty(value, key, {configurable: true, get: observed});
				}
				return value;
			}
			function poisonName(value) {
				Object.defineProperty(value, "name", {configurable: true, get: observed});
				return poison(value);
			}
			const traps = {
				get: observed,
				getPrototypeOf: observed,
				getOwnPropertyDescriptor: observed,
				ownKeys: observed,
			};
			function revoked(value) {
				const pair = Proxy.revocable(value, traps);
				pair.revoke();
				return pair.proxy;
			}
			const cases = [
				["object", poison({}), "#<Object>"],
				["null_prototype", poison(Object.create(null)), "[object Object]"],
				["array", poison([]), "[object Array]"],
				["arrow", poison(() => {}), "() => {}"],
				["arrow_to_string", Object.defineProperty(poison(() => {}), "toString", {get: observed}), "() => {}"],
				["method", poison({method() {}}.method), "method() {}"],
				["async", poison(async function receiver() {}), "async function receiver() {}"],
				["generator", poison(function* receiver() {}), "function* receiver() {}"],
				["bound", poison((() => {}).bind(null)), "function () { [native code] }"],
				["native", poison(Math.max), "function max() { [native code] }"],
				["arrow_name", poisonName(() => {}), "() => {}"],
				["bound_name", poisonName((() => {}).bind(null)), "function () { [native code] }"],
				["native_name", poisonName(Math.min), "function min() { [native code] }"],
				["proxy", new Proxy(poison({}), traps), "#<Object>"],
				["proxy_null_prototype", new Proxy(poison(Object.create(null)), traps), "[object Object]"],
				["proxy_array", new Proxy(poison([]), traps), "[object Array]"],
				["proxy_arrow", new Proxy(poison(() => {}), traps), "() => {}"],
				["nested_proxy", new Proxy(new Proxy(poison(() => {}), traps), traps), "() => {}"],
				["revoked_object", revoked({}), "null"],
				["revoked_arrow", revoked(() => {}), "null"],
			];
			globalThis.TypeError = observed;
			Function.prototype.toString = observed;
			let lastError;
			for (const method of ["all", "race", "allSettled", "any", "withResolvers", "try"]) {
				for (const [name, receiver, description] of cases) {
					let error;
					try { Promise[method].call(receiver, method === "try" ? observed : []); }
					catch (caught) { error = caught; }
					const expected = description + " is not a constructor";
					if (!(error instanceof NativeTypeError) || error.message !== expected) {
						throw new Error(method + "/" + name + ": " + (error && error.message) + "; want " + expected);
					}
					if (Object.getPrototypeOf(error) !== NativeTypeError.prototype) {
						throw new Error(method + "/" + name + ": wrong TypeError prototype");
					}
					lastError = error;
				}
			}
			if (calls !== 0) throw new Error("receiver observations: " + calls);
			throw lastError;
		})()
	`
	runtime := newNodePromiseRuntime(t)
	_, err := runtime.RunString(SCRIPT)
	if err == nil {
		t.Fatal("expected the final constructor TypeError")
	}
	exception, ok := err.(*goja.Exception)
	if !ok || exception.Value().ToObject(runtime).Get("message").String() != "null is not a constructor" {
		t.Fatalf("constructor descriptions: %v", err)
	}
	// Host diagnostics may be formatted away from the runtime owner. The
	// resulting wrapper must retain the failure without inspecting receivers.
	wrapped := wrapRuntimeError("invalid Promise constructor", err)
	formatted := make(chan string, 1)
	go func() { formatted <- wrapped.Error() }()
	if message := <-formatted; !strings.Contains(message, "invalid Promise constructor") {
		t.Fatalf("diagnostic context missing: %q", message)
	}
}
