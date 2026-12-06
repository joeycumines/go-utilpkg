//go:build unix

package termtest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/joeycumines/go-prompt"
	istrings "github.com/joeycumines/go-prompt/strings"
)

// newTestCompleter returns a completer that suggests the given words matching the typed prefix.
func newTestCompleter(suggestions ...string) prompt.Completer {
	return func(d prompt.Document) ([]prompt.Suggest, istrings.RuneNumber, istrings.RuneNumber) {
		var sug []prompt.Suggest
		text := d.Text
		for _, s := range suggestions {
			// Only include suggestions that match the current input
			if strings.HasPrefix(s, text) || text == "" {
				sug = append(sug, prompt.Suggest{Text: s, Description: "Test suggestion"})
			}
		}
		return sug, 0, istrings.RuneNumber(len(d.Text))
	}
}

func TestHarness_LineWrapRendering(t *testing.T) {
	// Regression test: verify that typed text which exactly fills or wraps
	// the terminal width does not produce spurious blank lines when the
	// prompt re-renders (e.g. after triggering completions).
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	const cols = 30 // narrow terminal
	h, err := NewHarness(ctx,
		WithSize(24, cols),
		WithPromptOptions(prompt.WithPrefix("> ")),
	)
	if err != nil {
		t.Fatalf("NewHarness: %v", err)
	}
	defer func() { _ = h.Close() }()

	// Completer that always returns suggestions (regardless of input).
	completer := func(d prompt.Document) ([]prompt.Suggest, istrings.RuneNumber, istrings.RuneNumber) {
		return []prompt.Suggest{
			{Text: "done", Description: "finish"},
		}, 0, istrings.RuneNumber(len(d.Text))
	}
	snap := h.Console().Snapshot()
	h.RunPrompt(nil, prompt.WithCompleter(completer))
	if err := h.Console().Await(ctx, snap, Contains("> ")); err != nil {
		t.Fatalf("Await prompt: %v", err)
	}

	// Type text that fills the available width exactly.
	// Prefix "> " = 2 chars, so available = 28 chars.
	text := strings.Repeat("x", 28) // exactly fills the line
	before := h.Console().Snapshot()
	if _, err := h.Console().WriteString(text); err != nil {
		t.Fatalf("WriteString: %v", err)
	}
	if err := h.Console().Await(ctx, before, Contains(text)); err != nil {
		t.Fatalf("Await text: %v", err)
	}

	// Trigger completions with Tab
	beforeTab := h.Console().Snapshot()
	if err := h.Console().Send("tab"); err != nil {
		t.Fatalf("Send tab: %v", err)
	}
	if err := h.Console().Await(ctx, beforeTab, Contains("done")); err != nil {
		t.Fatalf("Await completion: %v", err)
	}

	// Verify the output is clean: the typed text should still be present
	// and there should be no excessive blank lines (the original bug
	// manifested as many newlines pushed above the prompt).
	full := h.Console().String()
	norm := normalizeTTYOutput(full)
	if !strings.Contains(norm, text) {
		t.Errorf("normalized output missing typed text %q", text)
	}
	// Four consecutive newlines would indicate rendering corruption.
	if strings.Contains(norm, "\n\n\n\n") {
		t.Errorf("output contains excessive blank lines indicating rendering corruption:\n%s", norm)
	}
}

func TestHarness_LineWrapOverflow(t *testing.T) {
	// Test rendering when text overflows past the terminal width (wraps).
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	const cols = 25
	h, err := NewHarness(ctx,
		WithSize(24, cols),
		WithPromptOptions(prompt.WithPrefix("$ ")),
	)
	if err != nil {
		t.Fatalf("NewHarness: %v", err)
	}
	defer func() { _ = h.Close() }()

	completer := func(d prompt.Document) ([]prompt.Suggest, istrings.RuneNumber, istrings.RuneNumber) {
		return []prompt.Suggest{
			{Text: "result", Description: "test"},
		}, 0, istrings.RuneNumber(len(d.Text))
	}
	snap := h.Console().Snapshot()
	h.RunPrompt(nil, prompt.WithCompleter(completer))
	if err := h.Console().Await(ctx, snap, Contains("$ ")); err != nil {
		t.Fatalf("Await prompt: %v", err)
	}

	// Prefix "$ " = 2 chars, available = 23. Type 30 chars to force a wrap.
	text := strings.Repeat("y", 30)
	before := h.Console().Snapshot()
	if _, err := h.Console().WriteString(text); err != nil {
		t.Fatalf("WriteString: %v", err)
	}
	if err := h.Console().Await(ctx, before, Contains(text)); err != nil {
		t.Fatalf("Await text: %v", err)
	}

	// Trigger completion with Tab
	beforeTab := h.Console().Snapshot()
	if err := h.Console().Send("tab"); err != nil {
		t.Fatalf("Send tab: %v", err)
	}
	if err := h.Console().Await(ctx, beforeTab, Contains("result")); err != nil {
		t.Fatalf("Await completion: %v", err)
	}

	full := h.Console().String()
	norm := normalizeTTYOutput(full)
	if !strings.Contains(norm, text) {
		t.Errorf("normalized output missing typed text %q", text)
	}
	if strings.Contains(norm, "\n\n\n\n") {
		t.Errorf("output contains excessive blank lines indicating rendering corruption:\n%s", norm)
	}
}

func TestHarness_EnterVsCtrlJ(t *testing.T) {
	// Verify that ExecuteOnEnterCallback can distinguish Enter from Ctrl+J
	// via Prompt.EnterKeyPressed(). Enter sends \r which is preserved as
	// ControlM; Ctrl+J sends \n which maps to Enter.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	h, err := NewHarness(ctx)
	if err != nil {
		t.Fatalf("NewHarness: %v", err)
	}
	defer func() { _ = h.Close() }()

	type callbackResult struct {
		enterKey bool
		text     string
	}
	resultCh := make(chan callbackResult, 10)

	// Callback that records whether EnterKeyPressed() returns true,
	// then always executes (submits).
	enterCallback := func(p *prompt.Prompt, indentSize int) (int, bool) {
		resultCh <- callbackResult{
			enterKey: p.EnterKeyPressed(),
			text:     p.Buffer().Text(),
		}
		return 0, true
	}

	snap := h.Console().Snapshot()
	h.RunPrompt(func(s string) {},
		prompt.WithPrefix("$ "),
		prompt.WithExecuteOnEnterCallback(enterCallback),
	)
	if err := h.Console().Await(ctx, snap, Contains("$ ")); err != nil {
		t.Fatalf("Await prompt: %v", err)
	}

	// Test 1: type "hello" then press Enter (\r) → EnterKeyPressed
	if err := h.Console().WriteSync(ctx, "hello"); err != nil {
		t.Fatalf("WriteSync: %v", err)
	}
	// Snapshot before SendSync: the prompt may re-render (outputting "$ ")
	// before SendSync returns, so the snapshot must precede the Enter key.
	snap = h.Console().Snapshot()
	if err := h.Console().SendSync(ctx, "enter"); err != nil {
		t.Fatalf("SendSync enter: %v", err)
	}

	select {
	case r := <-resultCh:
		if !r.enterKey {
			t.Errorf("Enter key: EnterKeyPressed() = false, want true")
		}
		if r.text != "hello" {
			t.Errorf("Enter key: text = %q, want %q", r.text, "hello")
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for Enter callback")
	}

	// Wait for next prompt — snapshot was taken before SendSync, so the
	// re-rendered "$ " is captured in the output since the snapshot.
	if err := h.Console().Await(ctx, snap, Contains("$ ")); err != nil {
		t.Fatalf("Await second prompt: %v", err)
	}

	// Test 2: type "world" then press Ctrl+J (\n) → NOT EnterKeyPressed
	if err := h.Console().WriteSync(ctx, "world"); err != nil {
		t.Fatalf("WriteSync: %v", err)
	}
	if err := h.Console().SendSync(ctx, "ctrl+j"); err != nil {
		t.Fatalf("SendSync ctrl+j: %v", err)
	}

	select {
	case r := <-resultCh:
		if r.enterKey {
			t.Errorf("Ctrl+J: EnterKeyPressed() = true, want false")
		}
		if r.text != "world" {
			t.Errorf("Ctrl+J: text = %q, want %q", r.text, "world")
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for Ctrl+J callback")
	}
}

func TestHarness_FreeformMultiline(t *testing.T) {
	// Exercises freeform text input: Ctrl+J inserts a newline (execute=false),
	// Enter submits the full multiline buffer (execute=true).
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	h, err := NewHarness(ctx)
	if err != nil {
		t.Fatalf("NewHarness: %v", err)
	}
	defer func() { _ = h.Close() }()

	type callbackResult struct {
		text string
	}
	resultCh := make(chan callbackResult, 10)

	// Freeform mode callback: Ctrl+J inserts newline, Enter submits.
	freeformCallback := func(p *prompt.Prompt, indentSize int) (int, bool) {
		if p.EnterKeyPressed() {
			resultCh <- callbackResult{text: p.Buffer().Text()}
			return 0, true
		}
		// Ctrl+J: insert newline, no indent
		return 0, false
	}

	snap := h.Console().Snapshot()
	h.RunPrompt(func(s string) {},
		prompt.WithPrefix("$ "),
		prompt.WithExecuteOnEnterCallback(freeformCallback),
	)
	if err := h.Console().Await(ctx, snap, Contains("$ ")); err != nil {
		t.Fatalf("Await prompt: %v", err)
	}

	// Type first line
	if err := h.Console().WriteSync(ctx, "line one"); err != nil {
		t.Fatalf("WriteSync line one: %v", err)
	}

	// Ctrl+J to insert newline (should NOT submit)
	if err := h.Console().SendSync(ctx, "ctrl+j"); err != nil {
		t.Fatalf("SendSync ctrl+j: %v", err)
	}

	// Verify no submission yet
	select {
	case r := <-resultCh:
		t.Fatalf("unexpected submission after Ctrl+J: %q", r.text)
	default:
	}

	// Type second line
	if err := h.Console().WriteSync(ctx, "line two"); err != nil {
		t.Fatalf("WriteSync line two: %v", err)
	}

	// Another Ctrl+J for a third line
	if err := h.Console().SendSync(ctx, "ctrl+j"); err != nil {
		t.Fatalf("SendSync ctrl+j 2: %v", err)
	}

	if err := h.Console().WriteSync(ctx, "line three"); err != nil {
		t.Fatalf("WriteSync line three: %v", err)
	}

	// Enter to submit the full multiline input
	if err := h.Console().SendSync(ctx, "enter"); err != nil {
		t.Fatalf("SendSync enter: %v", err)
	}

	select {
	case r := <-resultCh:
		want := "line one\nline two\nline three"
		if r.text != want {
			t.Errorf("submitted text = %q, want %q", r.text, want)
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for submission")
	}
}

func TestHarness_ModeSwitching(t *testing.T) {
	// Demonstrates dynamic mode switching based on input prefix.
	// Default mode: freeform (Ctrl+J inserts newline, Enter submits).
	// Bang mode ("!" prefix): Enter submits immediately (no freeform).
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	h, err := NewHarness(ctx)
	if err != nil {
		t.Fatalf("NewHarness: %v", err)
	}
	defer func() { _ = h.Close() }()

	type callbackResult struct {
		text string
	}
	resultCh := make(chan callbackResult, 10)

	modeCallback := func(p *prompt.Prompt, indentSize int) (int, bool) {
		text := p.Buffer().Text()
		if strings.HasPrefix(text, "!") {
			// Bang mode: always execute on any Enter/Ctrl+J
			resultCh <- callbackResult{text: text}
			return 0, true
		}
		// Freeform mode: Enter submits, Ctrl+J inserts newline
		if p.EnterKeyPressed() {
			resultCh <- callbackResult{text: text}
			return 0, true
		}
		return 0, false
	}

	snap := h.Console().Snapshot()
	h.RunPrompt(func(s string) {},
		prompt.WithPrefix("$ "),
		prompt.WithExecuteOnEnterCallback(modeCallback),
	)
	if err := h.Console().Await(ctx, snap, Contains("$ ")); err != nil {
		t.Fatalf("Await prompt: %v", err)
	}

	// Test 1: Freeform mode — multiline input with Ctrl+J
	if err := h.Console().WriteSync(ctx, "hello"); err != nil {
		t.Fatalf("WriteSync: %v", err)
	}
	if err := h.Console().SendSync(ctx, "ctrl+j"); err != nil {
		t.Fatalf("SendSync ctrl+j: %v", err)
	}

	// No submission yet
	select {
	case r := <-resultCh:
		t.Fatalf("unexpected submission in freeform mode: %q", r.text)
	default:
	}

	if err := h.Console().WriteSync(ctx, "world"); err != nil {
		t.Fatalf("WriteSync: %v", err)
	}
	// Snapshot before SendSync: the prompt may re-render before SendSync returns.
	snap = h.Console().Snapshot()
	if err := h.Console().SendSync(ctx, "enter"); err != nil {
		t.Fatalf("SendSync enter: %v", err)
	}

	select {
	case r := <-resultCh:
		want := "hello\nworld"
		if r.text != want {
			t.Errorf("freeform text = %q, want %q", r.text, want)
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for freeform submission")
	}

	// Wait for next prompt
	if err := h.Console().Await(ctx, snap, Contains("$ ")); err != nil {
		t.Fatalf("Await second prompt: %v", err)
	}

	// Test 2: Bang mode — "!" prefix causes immediate submit on Enter
	if err := h.Console().WriteSync(ctx, "!ls -la"); err != nil {
		t.Fatalf("WriteSync bang: %v", err)
	}
	// Snapshot before SendSync: the prompt may re-render before SendSync returns.
	snap = h.Console().Snapshot()
	if err := h.Console().SendSync(ctx, "enter"); err != nil {
		t.Fatalf("SendSync enter: %v", err)
	}

	select {
	case r := <-resultCh:
		want := "!ls -la"
		if r.text != want {
			t.Errorf("bang text = %q, want %q", r.text, want)
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for bang submission")
	}

	// Wait for next prompt
	if err := h.Console().Await(ctx, snap, Contains("$ ")); err != nil {
		t.Fatalf("Await third prompt: %v", err)
	}

	// Test 3: Bang mode with Ctrl+J — also submits immediately
	if err := h.Console().WriteSync(ctx, "!echo hi"); err != nil {
		t.Fatalf("WriteSync bang 2: %v", err)
	}
	if err := h.Console().SendSync(ctx, "ctrl+j"); err != nil {
		t.Fatalf("SendSync ctrl+j: %v", err)
	}

	select {
	case r := <-resultCh:
		want := "!echo hi"
		if r.text != want {
			t.Errorf("bang ctrl+j text = %q, want %q", r.text, want)
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for bang ctrl+j submission")
	}
}

func TestHarness_MultilineCursorNavigation(t *testing.T) {
	// Verifies that Up/Down arrow keys navigate between lines in a
	// multiline buffer, and that edits apply to the correct line.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	h, err := NewHarness(ctx)
	if err != nil {
		t.Fatalf("NewHarness: %v", err)
	}
	defer func() { _ = h.Close() }()

	type callbackResult struct {
		text string
	}
	resultCh := make(chan callbackResult, 10)

	freeformCallback := func(p *prompt.Prompt, indentSize int) (int, bool) {
		if p.EnterKeyPressed() {
			resultCh <- callbackResult{text: p.Buffer().Text()}
			return 0, true
		}
		return 0, false
	}

	snap := h.Console().Snapshot()
	h.RunPrompt(func(s string) {},
		prompt.WithPrefix("$ "),
		prompt.WithExecuteOnEnterCallback(freeformCallback),
	)
	if err := h.Console().Await(ctx, snap, Contains("$ ")); err != nil {
		t.Fatalf("Await prompt: %v", err)
	}

	// Build a 3-line buffer: "aaa" / "bbb" / "ccc"
	if err := h.Console().WriteSync(ctx, "aaa"); err != nil {
		t.Fatalf("WriteSync: %v", err)
	}
	if err := h.Console().SendSync(ctx, "ctrl+j"); err != nil {
		t.Fatalf("SendSync: %v", err)
	}
	if err := h.Console().WriteSync(ctx, "bbb"); err != nil {
		t.Fatalf("WriteSync: %v", err)
	}
	if err := h.Console().SendSync(ctx, "ctrl+j"); err != nil {
		t.Fatalf("SendSync: %v", err)
	}
	if err := h.Console().WriteSync(ctx, "ccc"); err != nil {
		t.Fatalf("WriteSync: %v", err)
	}

	// Navigate up to "bbb" and type "X"
	if err := h.Console().SendSync(ctx, "up"); err != nil {
		t.Fatalf("SendSync up: %v", err)
	}
	if err := h.Console().WriteSync(ctx, "X"); err != nil {
		t.Fatalf("WriteSync X: %v", err)
	}

	// Navigate up to "aaa" and type "Y"
	if err := h.Console().SendSync(ctx, "up"); err != nil {
		t.Fatalf("SendSync up: %v", err)
	}
	if err := h.Console().WriteSync(ctx, "Y"); err != nil {
		t.Fatalf("WriteSync Y: %v", err)
	}

	// Submit with Enter
	if err := h.Console().SendSync(ctx, "enter"); err != nil {
		t.Fatalf("SendSync enter: %v", err)
	}

	select {
	case r := <-resultCh:
		want := "aaaY\nbbbX\nccc"
		if r.text != want {
			t.Errorf("submitted text = %q, want %q", r.text, want)
		}
	case <-ctx.Done():
		t.Fatalf("timeout waiting for submission")
	}
}
