# goja-eventloop agent rules

Only add a rule here if it isn't already stated in nearby code, tests, doc comments, or `README.md`, and include the reason for it. Keep everything else in those files.

## Match Node scheduling instead of adding starvation guards

JavaScript can starve other event-loop phases and `Run(ctx)` cancellation in many ways: tight JS loops, recursive `process.nextTick` / `queueMicrotask` / Promise chains, and persistently throwing timer-selection accessors with a swallowing `uncaughtException` handler. `eventloop` deliberately leaves microtask draining exhaustive and `Run(ctx)` non-preemptive, so patching one path with a local retry cap or synthetic yield breaks Node.js v26.5.0 parity without solving runaway JavaScript.

Keep host-driven scheduling and retry paths aligned with Node:

- **No ad-hoc caps or yields**: preserve exact Node.js v26.5.0 JS-visible ordering, checkpoint, and retry semantics rather than inserting arbitrary attempt limits, callback budgets, or extra phase boundaries.
- **Unified host escape hatches**: runaway JavaScript is stopped through `Adapter.Abort`, `Loop.Shutdown`, and `Loop.Close`. Any unbounded host-driven retry loop must check adapter exit/abort state and `Loop.State()` (`StateTerminating` / `StateTerminated`) on each iteration so those termination calls never deadlock.

### Trade-offs

- Persistent handled failures (such as a throwing timer `_idleStart` getter with a swallowing `uncaughtException` handler) starve microtasks, immediates, `Submit`, and `Run(ctx)` cancellation until the handler repairs selection or the host calls `Abort`, `Shutdown`, or `Close`. This matches Node and is consistent with exhaustive microtask draining and infinite JS loops.

### Testing

When changing a host-driven retry or drain path, test both sides: (1) repeated handled failures beyond any arbitrary small cap still preserve exact Node phase ordering once repaired, and (2) persistent failure terminates promptly under `Adapter.Abort`, `Loop.Shutdown`, and `Loop.Close` under `-race`.
