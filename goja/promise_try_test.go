package goja

import "testing"

func TestPromiseTryResolution(t *testing.T) {
	for _, test := range []struct{ name, script string }{
		{
			name: "custom_capability_order",
			script: `
				for (const rejected of [false, true]) {
					const trace = [];
					const value = {};
					const promise = {};
					let settled;
					function Constructor(executor) {
						trace.push("constructor");
						executor(function(result) {
							trace.push("resolve");
							settled = result;
						}, function(reason) {
							trace.push("reject");
							settled = reason;
						});
						return promise;
					}
					const result = Promise.try.call(Constructor, function(first, second) {
						"use strict";
						trace.push("callback");
						assert.sameValue(this, undefined);
						assert.sameValue(first, value);
						assert.sameValue(second, rejected);
						if (rejected) throw first;
						return first;
					}, value, rejected);
					assert.sameValue(result, promise);
					assert.sameValue(settled, value);
					assert.sameValue(trace.join(","), "callback,constructor," + (rejected ? "reject" : "resolve"));
				}
			`,
		},
		{
			name: "promise_identity_and_constructor",
			script: `
				class SubPromise extends Promise {}
				const source = SubPromise.resolve(42);
				let reads = 0;
				Object.defineProperty(source, "constructor", {
					configurable: true,
					get() { reads++; return SubPromise; },
				});
				assert.sameValue(Promise.try.call(SubPromise, () => source), source);
				assert.sameValue(reads, 1);

				Object.defineProperty(source, "constructor", {
					get() { throw new Test262Error(); },
				});
				assert.throws(Test262Error, () => Promise.try(() => source));
			`,
		},
		{
			name: "receiver_validation_order",
			script: `
				let calls = 0;
				function callback() { calls++; }
				for (const receiver of [undefined, null, false, 0, "", Symbol(), 1n]) {
					assert.throws(TypeError, () => Promise.try.call(receiver, callback));
				}
				assert.sameValue(calls, 0);

				const receiver = {};
				assert.throws(TypeError, () => Promise.try.call(receiver, callback));
				assert.sameValue(calls, 1);

				const source = Promise.resolve(42);
				source.constructor = receiver;
				assert.sameValue(Promise.try.call(receiver, () => source), source);
			`,
		},
		{
			name: "settling_function_throw",
			script: `
				for (const rejected of [false, true]) {
					let calls = 0;
					function Constructor(executor) {
						function settle() { calls++; throw new Test262Error(); }
						executor(settle, settle);
					}
					assert.throws(Test262Error, () => Promise.try.call(Constructor, function() {
						if (rejected) throw 42;
						return 42;
					}));
					assert.sameValue(calls, 1);
				}
			`,
		},
		{
			name: "noncallable_callback",
			script: `
				let rejected;
				function Constructor(executor) {
					executor(function() { throw new Test262Error(); }, function(reason) { rejected = reason; });
				}
				const callback = {
					[Symbol.toPrimitive]() { throw new Test262Error(); },
				};
				assert(Promise.try.call(Constructor, callback) instanceof Constructor);
				assert(rejected instanceof TypeError);
			`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			testScriptWithTestLib(test.script+"\nundefined;", _undefined, t)
		})
	}
}
