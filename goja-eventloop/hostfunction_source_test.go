package gojaeventloop

import (
	"strings"
	"testing"
)

func TestHostNativeFunctionsPreserveDeclaredSourceName(t *testing.T) {
	a := newBoundAdapterForNode26Test(t)
	vm := a.runtime

	const script = `
		(() => {
			const stringify = Function.prototype.toString;
			const desc = Object.getOwnPropertyDescriptor;
			let calls = 0;
			function observed() { calls++; throw new Error("name getter observed"); }

			const sampleEvent = new Event("sample");
			const cases = [
				// Native globals
				["atob", atob, "atob"],
				["btoa", btoa, "btoa"],
				["delay", delay, "delay"],
				["structuredClone", structuredClone, "structuredClone"],
				["AbortSignal", AbortSignal, "AbortSignal"],
				["Crypto", Crypto, "Crypto"],
				["Performance", Performance, "Performance"],

				// Global accessors
				["globalThis.performance.get", desc(globalThis, "performance").get, "get performance"],
				["globalThis.performance.set", desc(globalThis, "performance").set, "set performance"],
				["globalThis.crypto.get", desc(globalThis, "crypto").get, "get crypto"],
				["globalThis.process.get", desc(globalThis, "process").get, "get"],
				["globalThis.process.set", desc(globalThis, "process").set, "set"],

				// AbortController / AbortSignal
				["AbortController.prototype.signal.get", desc(AbortController.prototype, "signal").get, "get signal"],
				["AbortController.prototype.abort", AbortController.prototype.abort, "abort"],
				["AbortSignal.abort", AbortSignal.abort, "abort"],
				["AbortSignal.any", AbortSignal.any, "any"],
				["AbortSignal.timeout", AbortSignal.timeout, "timeout"],
				["AbortSignal.prototype.aborted.get", desc(AbortSignal.prototype, "aborted").get, "get aborted"],
				["AbortSignal.prototype.reason.get", desc(AbortSignal.prototype, "reason").get, "get reason"],
				["AbortSignal.prototype.onabort.get", desc(AbortSignal.prototype, "onabort").get, "get onabort"],
				["AbortSignal.prototype.onabort.set", desc(AbortSignal.prototype, "onabort").set, "set onabort"],
				["AbortSignal.prototype.throwIfAborted", AbortSignal.prototype.throwIfAborted, "throwIfAborted"],

				// EventTarget / Event / CustomEvent / DOMException
				["EventTarget.prototype.addEventListener", EventTarget.prototype.addEventListener, "addEventListener"],
				["EventTarget.prototype.removeEventListener", EventTarget.prototype.removeEventListener, "removeEventListener"],
				["EventTarget.prototype.dispatchEvent", EventTarget.prototype.dispatchEvent, "dispatchEvent"],
				["Event.prototype.type.get", desc(Event.prototype, "type").get, "get type"],
				["Event.prototype.cancelBubble.set", desc(Event.prototype, "cancelBubble").set, "set cancelBubble"],
				["Event.prototype.preventDefault", Event.prototype.preventDefault, "preventDefault"],
				["Event.isTrusted.get", desc(sampleEvent, "isTrusted").get, "get isTrusted"],
				["CustomEvent.prototype.detail.get", desc(CustomEvent.prototype, "detail").get, "get detail"],
				["CustomEvent.prototype.initCustomEvent", CustomEvent.prototype.initCustomEvent, "initCustomEvent"],
				["DOMException.prototype.message.get", desc(DOMException.prototype, "message").get, "get message"],
				["DOMException.prototype.name.get", desc(DOMException.prototype, "name").get, "get name"],
				["DOMException.prototype.code.get", desc(DOMException.prototype, "code").get, "get code"],

				// Performance / Crypto / console / process
				["Performance.prototype.now", Performance.prototype.now, "now"],
				["Performance.prototype.timeOrigin.get", desc(Performance.prototype, "timeOrigin").get, "get timeOrigin"],
				["Performance.prototype.toJSON", Performance.prototype.toJSON, "toJSON"],
				["Crypto.prototype.getRandomValues", Crypto.prototype.getRandomValues, "getRandomValues"],
				["Crypto.prototype.randomUUID", Crypto.prototype.randomUUID, "randomUUID"],
				["console.time", console.time, "time"],
				["console.dir", console.dir, "dir"],
				["process._exiting.get", desc(process, "_exiting").get, "get"],
				["process._exiting.set", desc(process, "_exiting").set, "set"],
				["process.exitCode.get", desc(process, "exitCode").get, "get"],
				["process.exitCode.set", desc(process, "exitCode").set, "set"],
				["process.constructor", Object.getPrototypeOf(process).constructor, "process"],
			];

			for (const [label, fn, expectedName] of cases) {
				const want = "function " + expectedName + "() { [native code] }";
				const got = stringify.call(fn);
				if (got !== want) {
					throw new Error(label + ": toString() = " + JSON.stringify(got) + ", want " + JSON.stringify(want));
				}
				Object.defineProperty(fn, "name", { configurable: true, get: observed });
				const gotPoisoned = stringify.call(fn);
				if (gotPoisoned !== want) {
					throw new Error(label + " (poisoned): toString() = " + JSON.stringify(gotPoisoned) + ", want " + JSON.stringify(want));
				}
			}

			for (const method of ["all", "race", "allSettled", "any", "withResolvers", "try"]) {
				let caught;
				try {
					Promise[method].call(atob, method === "try" ? () => {} : []);
				} catch (err) {
					caught = err;
				}
				const want = "function atob() { [native code] } is not a constructor";
				if (!(caught instanceof TypeError) || caught.message !== want) {
					throw new Error("Promise." + method + ": " + (caught && caught.message) + ", want " + want);
				}
			}

			if (calls !== 0) {
				throw new Error("name getter observed " + calls + " times");
			}
			return true;
		})()
	`
	if _, err := vm.RunString(script); err != nil {
		t.Fatal(err)
	}

	// Unhandled rejection formatting also uses Function.prototype.toString.
	reason := a.formatUnhandledRejectionReason(vm.Get("btoa"))
	want := "function btoa() { [native code] }"
	if reason != want || strings.Contains(reason, "github.com") {
		t.Fatalf("formatUnhandledRejectionReason(btoa) = %q, want %q", reason, want)
	}
}
