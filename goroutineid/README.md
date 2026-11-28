# goroutineid

[![Go Reference](https://pkg.go.dev/badge/github.com/joeycumines/goroutineid.svg)](https://pkg.go.dev/github.com/joeycumines/goroutineid)

Retrieves the current goroutine's numeric ID with maximal performance.

## Overview

This package provides three complementary mechanisms for getting goroutine IDs:

- **`Get() int64`** — Convenience API with automatic Fast/Slow fallback (~2-5ns when supported). Uses a [sync.Pool] to reduce allocations. **Recommended for most use cases.**
- **`Fast() int64`** — Assembly-based retrieval where supported (~2-5ns). Returns `-1` on unsupported platforms.
- **`Slow(buf []byte) int64`** — Pure-Go fallback using `runtime.Stack` parsing (~1000-2000ns). Works everywhere including WASM.

## Performance

| Method | Platforms                             | Latency |
|--------|---------------------------------------|---------|
| Get    | All (uses Fast when available)        | ~2-5ns  |
| Fast   | amd64, arm64 (Linux, Darwin, Windows) | ~2-5ns  |
| Slow   | All platforms including WASM          | ~2000ns |

## Intended Use

This package is designed for low-level use cases such as re-entrancy detection. It is **not** intended for general application logic or goroutine-local storage—using goroutine IDs for state management is an anti-pattern in Go.

## Requiring the Fast Path (Compile-Time Check)

`Get()` and `Fast()` silently fall back (or return `-1`) on unsupported platforms. A program that *requires* the assembly path — and wants the **build** to fail instead of degrading at runtime — can reference the `goroutineid.RequireFastPath` constant. The constant is declared only where the fast path is compiled in, so on any unsupported target the compiler reports:

```
undefined: goroutineid.RequireFastPath
```

Go cannot attach a custom message to an "undefined symbol" error, so the explanation and remediation live in the package doc (`go doc github.com/joeycumines/goroutineid`). The check fails on WASM (js/wasip1), 386, riscv64 and other unsupported architectures, under tinygo or any non-gc compiler, and under Go releases outside the go1.26–go1.27 tag window. This module itself requires Go 1.27.4 or newer.

Reference the constant from the `package main` of a binary:

```go
package main

import "github.com/joeycumines/goroutineid"

// Compile-time assertion: this binary requires the fast path.
const _ = goroutineid.RequireFastPath
```

Where the reference goes depends on which targets must have the fast path:

- **Always required:** put it in an **untagged** file of `package main`. Any target or toolchain without the fast path fails the build.
- **Required on some targets only:** put it in a file whose `//go:build` line names those targets, such as `linux && (amd64 || arm64)`. Do **not** add toolchain clauses (`gc`, `!tinygo`, `!go1.28`) to that tag: they exclude the file on the very toolchains the check exists to reject, so the build would silently succeed.

**Guidance:** require the fast path **only** in top-level modules that produce binaries. Never put this check in a library — a library cannot know which platforms its importers target, and the check would break every downstream consumer on unsupported platforms. If the build fails, either wait for an updated `goroutineid` module that supports your target, or remove the dependency on the fast path and use `Get()`/`Slow()`.

## Quick Start

```go
package example

import "github.com/joeycumines/goroutineid"

func recommended() {
	// Get() uses Fast when available, falls back to Slow automatically
	ID := goroutineid.Get()

	// Use ID...
}

// Fast path (returns -1 if unsupported)
func alternative() {
	ID := goroutineid.Fast()
	if ID == -1 {
		// Fallback path (buffer must be >= 64 bytes)
		ID = goroutineid.Slow(make([]byte, 64))
	}

	// Use ID...
}
```

## Documentation

[https://pkg.go.dev/github.com/joeycumines/goroutineid](https://pkg.go.dev/github.com/joeycumines/goroutineid)
