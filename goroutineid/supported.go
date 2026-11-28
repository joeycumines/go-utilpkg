//go:build ((go1.26 || go1.27) && !go1.28 && amd64 && !js && !tinygo && gc) || ((go1.26 || go1.27) && !go1.28 && arm64 && !js && !tinygo && gc)

// NOTICE: This build constraint is logically "fast_amd64.s OR fast_arm64.s"
// and gates the Go-side declaration of the assembly fast path. getGoIDImpl
// below and the RequireFastPath constant are compiled only when it holds, so
// the constant cannot drift from the body-less declaration.
//
// The go-version and architecture clauses must move in lockstep with every
// file that repeats them or depends on them:
//   - fast_amd64.s and fast_arm64.s (assembly sources)
//   - unsupported.go (exact inverse of this constraint)
//   - require_fastpath_supported_test.go (same constraint)
//   - require_fastpath_test.go (fastPathToolchain, the fast helper, and the
//     expected-outcome matrix, including the go1.28 and tinygo cases)
//   - doc.go and README.md (usage text)

package goroutineid

// RequireFastPath is a compile-time check that the assembly fast path is
// compiled into this build. Reference it from the package main of a binary
// that must not fall back to [Slow]:
//
//	const _ = goroutineid.RequireFastPath
//
// The constant is declared only in this file. On every target where the fast
// path is not compiled in, this file is excluded and the identifier is
// undefined, so the build fails with "undefined: goroutineid.RequireFastPath".
// There is no false counterpart; the undefined identifier is the failure.
//
// The constant has no runtime effect and no init-time evaluation. See the
// package documentation for when requiring the fast path is appropriate.
const RequireFastPath = true

func getGoIDImpl() int64
