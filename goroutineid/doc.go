// Package goroutineid provides mechanisms for retrieving goroutine
// identifiers with maximal performance.
//
// # ⚠️ DANGER: INTENDED USE CASE
//
// This package is explicitly designed for very specific, quite low-level use
// cases. It was implemented to address detecting re-entrancy in a Go-native
// libuv-like event loop, [github.com/joeycumines/go-eventloop].
//
// DO NOT use this package for general-purpose application logic.
//
// DO NOT use this package to implement Goroutine-Local Storage. Relying on
// goroutine IDs for state management is a fundamental anti-pattern in Go that
// leads to memory leaks, hidden concurrency bugs, and unidiomatic code.
//
// This package offers three complementary approaches:
//
//  1. [Get] - Convenience API with automatic fallback: The preferred method
//     for most use cases. Uses [Fast] for optimal performance and automatically
//     falls back to [Slow] with a [sync.Pool] buffer to reduce allocations.
//     Recommended for all use cases where you don't need custom allocation control.
//
//  2. [Fast] - Assembly-based retrieval when available: Platform-specific
//     assembly code that reads the G struct's goid field directly, achieving
//     ~2-5ns operation. Returns -1 when assembly is not supported
//     on the current platform.
//
//  3. [Slow] - Pure-Go fallback: Uses [runtime.Stack] to parse goroutine ID
//     from the stack trace. Slower (~1000-2000ns) but works on all platforms
//     including WASM.
//
// # API Design
//
// The API is intentionally simple:
//
//   - `Get() int64` - returns goroutine ID with automatic Fast/Slow fallback
//   - `Fast() int64` - returns goroutine ID fast, or -1 if unsupported
//   - `Slow(buf []byte) int64` - returns goroutine ID reliably, buffer must be >= 64 bytes
//
// The sentinel value -1 for "not supported" is intentional - goroutine IDs start at 1.
//
// # Performance Characteristics
//
// [Fast] (when supported):
//
//	amd64: ~2-5ns, direct memory read via R14 register
//	arm64: ~5-10ns, TLS register access
//
// [Slow]:
//
//	All platforms: ~1000-2000ns, stack capture + parsing
//
// # Fallback and Allocation Strategies
//
// When Fast() returns -1, you must use Slow(buf). Because Slow() relies on
// [runtime.Stack], the buffer will escape to the heap. To mitigate GC
// pressure in hot paths, choose your allocation strategy carefully:
//
// Pattern 1: One-off / Infrequent (Heap Allocation)
//
// Use only when calls are rare and allocation overhead is acceptable.
//
//	ID := goroutineid.Fast()
//	if ID == -1 {
//	    ID = goroutineid.Slow(make([]byte, 64))
//	}
//
// Pattern 2: High-throughput Concurrent (sync.Pool)
//
// Use when multiple goroutines frequently hit the fallback path.
//
//	var bufPool = sync.Pool{New: func() any {
//	    b := make([]byte, 64)
//	    return &b
//	}}
//	// ...
//	ID := goroutineid.Fast()
//	if ID == -1 {
//	    buf := bufPool.Get().(*[]byte)
//	    ID = goroutineid.Slow(*buf)
//	    bufPool.Put(buf)
//	}
//
// Pattern 3: Single-Threaded Context (Pre-allocated)
//
// Use inside a strictly single-threaded event loop struct to guarantee zero
// allocations and zero sync overhead. DANGER: Fails if accessed concurrently.
//
//	// loop.buf is initialized once as make([]byte, 64)
//	ID := goroutineid.Fast()
//	if ID == -1 {
//	    ID = goroutineid.Slow(loop.buf)
//	}
//
// # Platform Support
//
//   - [Fast] is supported on: amd64, arm64 (all on Linux, Darwin, Windows)
//   - [Fast] returns -1 on: WASM, 386, riscv64, and other unsupported platforms
//   - [Slow] works on: ALL platforms including WASM
//
// # Requiring the Fast Path (Compile-Time Check)
//
// [Get] and [Fast] silently fall back (or return -1) on unsupported
// platforms. A binary that must run only on the assembly path can instead
// fail the BUILD. [RequireFastPath] is a constant declared only where the
// assembly fast path is compiled in, so referencing it is a compile-time
// assertion with no runtime effect.
//
// # Fast Path Check Failure
//
// On any platform or toolchain where the fast path is not compiled in,
// referencing [RequireFastPath] makes the compiler report:
//
//	undefined: goroutineid.RequireFastPath
//
// With the standard gc compiler the diagnostic is prefixed by the file and
// position of the reference. Go cannot attach a custom message to an
// undefined-symbol error, so this package doc holds the explanation. The
// check fails on: WASM (js and wasip1), 386, riscv64, and other unsupported
// architectures; under tinygo or any non-gc compiler; and under Go releases
// outside the go1.26–go1.27 tag window. This module itself requires Go 1.27.4
// or newer, so an older toolchain rejects the module before it reaches the
// check. Remediation: either wait for an updated goroutineid module that
// supports your target, or remove the dependency on the fast path and use
// [Get]/[Slow].
//
// The symbol's doc comment is visible only where the symbol exists, so an
// editor hover over the undefined identifier on a failing target shows
// nothing. This package doc describes the failure on every target.
//
// # Fast Path Check Usage
//
// Reference the constant from the package main of a binary module:
//
//	package main
//
//	import "github.com/joeycumines/goroutineid"
//
//	const _ = goroutineid.RequireFastPath
//
// Where the reference goes depends on which targets must have the fast path:
//
//   - A binary that always requires it: put the reference in an UNTAGGED
//     file of package main. Any target or toolchain without the fast path
//     fails the build.
//   - A binary that requires it only on some targets (for example, a binary
//     that also builds for WASM and accepts the fallback there): put the
//     reference in a file whose //go:build line names those targets, such as
//     `linux && (amd64 || arm64)`.
//     Do NOT add toolchain clauses such as `gc`, `!tinygo`, or `!go1.28` to
//     that tag. Those clauses exclude the file on the very toolchains the check
//     exists to reject, so the build would silently succeed.
//
// # Where to Require the Fast Path
//
//   - ONLY in "top-level" modules that produce binaries (cmd/... main
//     packages). A library must never impose this check on its importers,
//     because the library cannot know which platforms the final binary
//     targets — requiring the fast path in a library would break every
//     downstream consumer on unsupported platforms.
//   - Do NOT use it in tests or in packages imported by code that must run
//     everywhere; use [Get] there instead.
package goroutineid
