//go:build ((go1.26 || go1.27) && !go1.28 && amd64 && !js && !tinygo && gc) || ((go1.26 || go1.27) && !go1.28 && arm64 && !js && !tinygo && gc)

package goroutineid

import "testing"

// The blank constant references RequireFastPath at compile time. It compiles
// only where the constant exists, i.e. where the fast path is compiled in.
const _ = RequireFastPath

// TestRequireFastPathPresentOnSupportedPlatform asserts that, where
// RequireFastPath exists, Fast returns a valid ID rather than -1. This file is
// guarded by the same build constraint as supported.go, so it only compiles
// where the marker exists. The converse (no marker where the fast path is
// absent) is covered by TestRequireFastPathCompileTime.
func TestRequireFastPathPresentOnSupportedPlatform(t *testing.T) {
	id := Fast()
	if id == -1 {
		t.Fatal("RequireFastPath compiled but Fast() returns -1: marker and runtime disagree")
	}
	if id < 1 {
		t.Fatalf("Fast() = %d, want >= 1", id)
	}
}
