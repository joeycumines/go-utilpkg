# AGENTS.md

## Assembly & Build Constraints

- Never widen the Go release-tag window without verifying the `runtime.g.goid` struct offset used in `fast_*.s` against the newly admitted Go release on both `amd64` and `arm64`, and running preemption tests (`runtime.Gosched()`). Keep compiler/runtime exclusions (`!js && !tinygo && gc`) intact.
- Keep build constraints in exact lockstep whenever supported Go versions, architectures, or compiler guards change: `supported.go` must stay the exact disjunction of `fast_*.s`, `unsupported.go` its exact negation, and build-tagged tests, `fastPathToolchain()`/cross-compile test expectations, and documented version windows must update together.
- Keep `RequireFastPath` gated solely by `supported.go` with no `false` counterpart—an undefined symbol is the intended compile-time failure.

## Performance & Allocation Goals

- `Get()` aims to stay inlineable on the fast path and avoid unnecessary heap/boxing allocations on the slow path (currently achieved via a `//go:noinline` `getSlow()` helper and pooling `*[64]byte`). Don't treat these techniques as fixed if you have a strictly better approach, and don't casually refactor them away—verify inlining/escape behavior (`go build -gcflags=-m`) and benchmarks (`go test -bench=. -benchmem`) after changing `Get`, `Fast`, or `Slow`.

## Testing & Cross-Compilation

- Run tests not only with default flags, but also under `-race`, `-trimpath`, and simulated fallback builds (`-tags go1.28`, `-tags tinygo`).
- For subprocess `go build` tests:
  - Isolate the child environment with `GOWORK=off`, `GOFLAGS=-mod=mod`, `GOTOOLCHAIN=local`, `CGO_ENABLED=0`, and `GO111MODULE=on` so enclosing workspaces, caller flags (`-race`, `-tags`, `-mod=readonly`), or host `CGO_ENABLED=1` cannot contaminate cross-builds.
  - Resolve the module root via `os.Getwd()` (not `runtime.Caller`, which breaks under `-trimpath`), format `replace` targets with `strconv.Quote(filepath.ToSlash(dir))` for Windows, and write only inside `t.TempDir()` (the module directory may be read-only in `$GOMODCACHE`).
  - Keep non-marker (`control`) build cases for every simulated exclusion tag (`+go1.28`, `+tinygo`): failing marker cases abort during compilation before `cmd/link` and won't detect link-time duplicate `getGoIDImpl` symbols from tag drift between `unsupported.go` and `fast_*.s`.

## Documentation (`doc.go` & `README.md`)

- Go doc comments have only one `#` heading level; avoid `#` sub-headings in `doc.go` that render as orphaned or misleading top-level sections in `pkg.go.dev`.
- Keep `RequireFastPath` failure explanations and remediation in package-level docs (`doc.go`), because the symbol and its doc comment do not exist on failing targets. Preserve the guidance that consumer `//go:build` tags guarding `RequireFastPath` must omit toolchain clauses (`gc`, `!tinygo`, `!go1.XX`), which would silently defeat the check.
