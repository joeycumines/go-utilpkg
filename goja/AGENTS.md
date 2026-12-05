# goja agent rules

Only add a rule here if it isn't already stated in nearby code, tests, doc comments, or `README.md`, and include the reason for it. Keep everything else in those files.

## Don't trigger JS on these paths

Operations in goja can indirectly run JS from the script via `toString`/`valueOf`/`Symbol.toPrimitive` coercions, getters and setters, Proxy traps, `then` lookups, species constructors, and iterator `return`. The same happens in Go APIs that coerce or inspect objects: `Value.String`, `ToString`, and `ToNumber` on an `*Object`, property `Get`, and `Exception.Error`/`Exception.String` (which stringify the thrown value).

The following paths must only read and write Go state and never run JS:

- **Errors and diagnostics** (builtin error messages, `Exception.Unwrap`, and handling uncatchable completions): format values without coercing objects, using primitive text or type names as `nodeValueDescription` does. A throwing or re-entrant `toString` can replace the original error or run mid-throw, and hosts often format errors on other goroutines where running JS is a data race. `Exception.Error` can still run JS, so formatting an exception from another goroutine must describe it by type instead.
- **Cleanup after `Abort`**: native rejection, iterator release, job forwarding, and `ObserveSettlement` observers must clean up without running JS. `Abort` stops JS permanently, so running JS during cleanup would either get interrupted partway through or happen after the host expects JS to have stopped.
- **Uncatchable unwinds**: uncatchable completions skip `catch` and `finally`. Restore VM registers (`sp`, `pc`, `stack`, call stack) before anything can re-enter, or a hook or re-entrant call running on stale VM state will corrupt the runtime.
- **Goroutine-safe entry points** (`Interrupt`, `Abort`, `ClearInterrupt`): only touch synchronized Go state.

Normal ECMAScript coercions on the runtime's goroutine (such as `String(obj)` or `Array.prototype.join`) still run JS as the spec requires.

### Trade-offs

- Error messages don't coerce objects: you get `object is not a function` instead of calling `toString`. This matches V8 (`number 42 is not a function`) and replaces upstream goja's behavior of coercing objects in error text.
- The first `Abort` is permanent: later `Abort` calls don't override it, and neither `Interrupt` nor `ClearInterrupt` can undo it.

### Testing

When changing any of the paths above, add a test with JS hooks (`toString`, `Symbol.toPrimitive`, getters, Proxy traps, as relevant) that increment a counter, and check that the counter stays 0. In the same test, format the resulting value from another goroutine under `-race`.
