package goroutineid

import (
	"fmt"
	"go/build"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// undefinedRequireFastPath is the diagnostic the gc compiler reports when the
// RequireFastPath constant is absent. The file/position prefix is ignored.
const undefinedRequireFastPath = "undefined: goroutineid.RequireFastPath"

// compileCase describes one cross-compilation probe of the RequireFastPath
// check.
type compileCase struct {
	name    string
	goos    string
	goarch  string
	tags    []string
	control bool // true: consumer uses no marker and must build everywhere
	// wantOK is the expected outcome on a fast-path toolchain (go1.26 or
	// go1.27). On other toolchains, marker cases are expected to fail.
	wantOK bool
}

// requireProbeModule is a minimal consumer module that references
// RequireFastPath, i.e. it opts in to requiring the fast path. The go
// directive and replace target are filled in at test time.
const requireProbeModule = `module example.com/requireprobe

go %s

require github.com/joeycumines/goroutineid v0.0.0

replace github.com/joeycumines/goroutineid => %s
`

// requireProbeMain opts in to requiring the fast path. It references the
// marker constant and links Fast, so the positive build exercises the
// assembly symbol rather than only the constant.
const requireProbeMain = `package main

import "github.com/joeycumines/goroutineid"

// Opt in to requiring the fast path: if the marker is absent this file
// fails to compile with "undefined: goroutineid.RequireFastPath".
const _ = goroutineid.RequireFastPath

func main() { _ = goroutineid.Fast() }
`

// controlProbeMain uses only the fallback API and no marker. It must build on
// every target, which shows that the failures above come from the marker
// alone.
const controlProbeMain = `package main

import "github.com/joeycumines/goroutineid"

func main() { _ = goroutineid.Get() }
`

// fastPathToolchain reports whether the toolchain running this test is one the
// fast-path constraint admits: go1.26 or go1.27 release tags, and no go1.28.
// The child go command runs the same toolchain (see GOTOOLCHAIN=local below).
func fastPathToolchain() bool {
	var in26, in27, in28 bool
	for _, tag := range build.Default.ReleaseTags {
		switch tag {
		case "go1.26":
			in26 = true
		case "go1.27":
			in27 = true
		case "go1.28":
			in28 = true
		}
	}
	return (in26 || in27) && !in28
}

// moduleGoDirective returns the version named by the go directive of the
// goroutineid module, so the probe module cannot drift from it.
func moduleGoDirective(t *testing.T, moduleDir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(moduleDir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "go "); ok {
			return strings.TrimSpace(v)
		}
	}
	t.Fatal("goroutineid go.mod has no go directive")
	return ""
}

// TestRequireFastPathCompileTime drives a matrix of GOOS/GOARCH/build-tag
// combinations through `go build` of a synthetic consumer module and asserts
// the RequireFastPath check behaves as the platform support contract dictates:
// builds pass exactly where the assembly fast path is compiled in, and fail
// with the undefined-symbol error everywhere else. Control consumers that use
// no marker must build on every target.
func TestRequireFastPathCompileTime(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping cross-compile matrix in short mode")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}

	// go test runs the test binary in the package source directory, including
	// under -trimpath, where runtime.Caller reports module paths instead.
	moduleDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	goMod := fmt.Sprintf(requireProbeModule,
		moduleGoDirective(t, moduleDir),
		strconv.Quote(filepath.ToSlash(moduleDir)),
	)
	toolchainFast := fastPathToolchain()

	fast := func(goos, goarch string) bool {
		return (goarch == "amd64" || goarch == "arm64") && goos != "js" && goos != "wasip1"
	}

	cases := []compileCase{
		{name: "linux/amd64", goos: "linux", goarch: "amd64", wantOK: true},
		{name: "linux/arm64", goos: "linux", goarch: "arm64", wantOK: true},
		{name: "darwin/amd64", goos: "darwin", goarch: "amd64", wantOK: true},
		{name: "darwin/arm64", goos: "darwin", goarch: "arm64", wantOK: true},
		{name: "windows/amd64", goos: "windows", goarch: "amd64", wantOK: true},
		{name: "windows/arm64", goos: "windows", goarch: "arm64", wantOK: true},
		{name: "js/wasm", goos: "js", goarch: "wasm", wantOK: false},
		{name: "wasip1/wasm", goos: "wasip1", goarch: "wasm", wantOK: false},
		{name: "linux/386", goos: "linux", goarch: "386", wantOK: false},
		{name: "linux/riscv64", goos: "linux", goarch: "riscv64", wantOK: false},
		// Simulated future toolchain: go1.28 disables the pinned fast path.
		{name: "linux/amd64+go1.28", goos: "linux", goarch: "amd64", tags: []string{"go1.28"}, wantOK: false},
		{name: "linux/arm64+go1.28", goos: "linux", goarch: "arm64", tags: []string{"go1.28"}, wantOK: false},
		// Simulated alternative compiler: tinygo disables the fast path.
		{name: "linux/amd64+tinygo", goos: "linux", goarch: "amd64", tags: []string{"tinygo"}, wantOK: false},
		{name: "linux/arm64+tinygo", goos: "linux", goarch: "arm64", tags: []string{"tinygo"}, wantOK: false},
		// Controls: no marker, must build on every target.
		{name: "js/wasm+control", goos: "js", goarch: "wasm", control: true, wantOK: true},
		{name: "linux/386+control", goos: "linux", goarch: "386", control: true, wantOK: true},
		{name: "linux/amd64+go1.28+control", goos: "linux", goarch: "amd64", tags: []string{"go1.28"}, control: true, wantOK: true},
		{name: "linux/arm64+go1.28+control", goos: "linux", goarch: "arm64", tags: []string{"go1.28"}, control: true, wantOK: true},
		{name: "linux/amd64+tinygo+control", goos: "linux", goarch: "amd64", tags: []string{"tinygo"}, control: true, wantOK: true},
		{name: "linux/arm64+tinygo+control", goos: "linux", goarch: "arm64", tags: []string{"tinygo"}, control: true, wantOK: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mainSrc := requireProbeMain
			if tc.control {
				mainSrc = controlProbeMain
			} else if want := fast(tc.goos, tc.goarch) && len(tc.tags) == 0; want != tc.wantOK {
				t.Fatalf("internal: fast(%s/%s)=%v but wantOK=%v", tc.goos, tc.goarch, want, tc.wantOK)
			}

			// Marker cases expect success only where the toolchain admits the
			// fast path. Controls always succeed.
			wantOK := tc.wantOK && (tc.control || toolchainFast)

			// Each subtest gets its own module and output, so subtests never
			// share mutable state and nothing leaks into the source tree.
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(mainSrc), 0o644); err != nil {
				t.Fatal(err)
			}

			args := []string{"build", "-o", filepath.Join(dir, "probe.bin")}
			if len(tc.tags) > 0 {
				args = append(args, "-tags", strings.Join(tc.tags, ","))
			}
			args = append(args, ".")
			cmd := exec.Command("go", args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(),
				"GOWORK=off",
				"GO111MODULE=on",
				"CGO_ENABLED=0",
				"GOFLAGS=-mod=mod",
				"GOTOOLCHAIN=local",
				"GOOS="+tc.goos,
				"GOARCH="+tc.goarch,
			)
			out, err := cmd.CombinedOutput()
			if wantOK {
				if err != nil {
					t.Fatalf("expected build to succeed on %s but it failed:\n%s", tc.name, out)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected build to FAIL on %s (fast path unavailable) but it succeeded", tc.name)
			}
			if !strings.Contains(string(out), undefinedRequireFastPath) {
				t.Fatalf("expected build error to contain %q on %s, got:\n%s", undefinedRequireFastPath, tc.name, out)
			}
		})
	}
}
