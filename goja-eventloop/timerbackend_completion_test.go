package gojaeventloop

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	goeventloop "github.com/joeycumines/go-eventloop"
	"github.com/joeycumines/goja"
)

// Node's RunTimers converts an expiry to int64 after JavaScript timer
// selection. That conversion can create another carrier: zero only unrefs it,
// while a nonzero expiry replaces its deadline, even with a later one.
func TestTimerBackendExpiryConversionReentry(t *testing.T) {
	for _, test := range []struct {
		name      string
		expiry    string
		wantDelay time.Duration
		wantRefed bool
		wantRearm bool
	}{
		{name: "nan", expiry: "NaN", wantDelay: time.Hour},
		{name: "undefined", expiry: "undefined", wantDelay: time.Hour},
		{name: "null", expiry: "null", wantDelay: time.Hour},
		{name: "zero", expiry: "0", wantDelay: time.Hour},
		{name: "positive_fraction", expiry: "0.5", wantDelay: time.Hour},
		{name: "negative_fraction", expiry: "-0.5", wantDelay: time.Hour},
		{name: "earlier", expiry: "1.9", wantDelay: time.Millisecond, wantRefed: true, wantRearm: true},
		{name: "later", expiry: "1e12", wantDelay: 1e12 * time.Millisecond, wantRefed: true, wantRearm: true},
		{name: "later_unrefed", expiry: "-1e12", wantDelay: 1e12 * time.Millisecond, wantRearm: true},
		{name: "positive_infinity", expiry: "Infinity", wantDelay: math.MaxInt64, wantRefed: true, wantRearm: true},
		{name: "negative_infinity", expiry: "-Infinity", wantDelay: math.MaxInt64, wantRearm: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, loop, vm, adapter := newAutoExitAdapter(t)
			var scheduled []goeventloop.TimerID
			adapter.timerBackendHooks = &timerBackendTestHooks{
				performanceNow: func() float64 { return 0 },
				scheduleControlTimer: func(delay time.Duration, refed bool, fn func()) (goeventloop.TimerID, error) {
					var id goeventloop.TimerID
					var err error
					if refed {
						id, err = loop.ScheduleControlTimer(delay, fn)
					} else {
						id, err = loop.ScheduleControlTimerUnrefed(delay, fn)
					}
					scheduled = append(scheduled, id)
					return id, err
				},
			}
			if _, err := vm.RunString(`
				const timer = setTimeout(function() {}, 3600000);
				globalThis.expiryCoercions = 0;
				timer._idlePrev.expiry = {
					[Symbol.toPrimitive]() {
						if (++expiryCoercions !== 2) return 1e12;
						clearTimeout(timer);
						setTimeout(function() {}, 3600000);
						return ` + test.expiry + `;
					}
				};
			`); err != nil {
				t.Fatal(err)
			}
			// Drive one wake under exclusive ownership without waiting an hour.
			// A real wake has already left the native timer queue when it runs.
			original := adapter.timerBackendWake
			if err := loop.CancelTimer(original.id); err != nil {
				t.Fatal(err)
			}
			before := time.Now()
			adapter.runTimerBackendWake(original)
			after := time.Now()
			if got := vm.Get("expiryCoercions").ToInteger(); got != 3 {
				t.Fatalf("expiry conversions = %d, want selection, native conversion, and insertion", got)
			}
			current := adapter.timerBackendWake
			if current == nil {
				t.Fatal("native expiry conversion discarded the reentrant timer")
			}
			wantSchedules := 2
			if test.wantRearm {
				wantSchedules++
			}
			if len(scheduled) != wantSchedules || current.id != scheduled[len(scheduled)-1] {
				t.Fatalf("carrier schedules = %v, current = %d; want %d schedules with the last current", scheduled, current.id, wantSchedules)
			}
			if current.deadline.Before(before.Add(test.wantDelay)) || current.deadline.After(after.Add(test.wantDelay)) {
				t.Errorf("carrier deadline = %v, want between %v and %v", current.deadline, before.Add(test.wantDelay), after.Add(test.wantDelay))
			}
			if current.refed != test.wantRefed || adapter.timeoutBackendRefed != test.wantRefed || loop.Alive() != test.wantRefed {
				t.Errorf("carrier references = %t/%t/%t, want %t", current.refed, adapter.timeoutBackendRefed, loop.Alive(), test.wantRefed)
			}
			if test.wantRearm {
				if err := loop.CancelTimer(scheduled[1]); !errors.Is(err, goeventloop.ErrTimerNotFound) {
					t.Errorf("replaced carrier cancellation = %v, want ErrTimerNotFound", err)
				}
			}
			if err := loop.CancelTimer(current.id); err != nil {
				t.Errorf("current carrier is not scheduled: %v", err)
			}
		})
	}
}

// A refed TimersList can return its user-defined expiry object from the
// JavaScript timer processor. The comparison coerces it once in JavaScript;
// the native backend then coerces the returned object again to schedule a wake.
func installTimerExpiryConversion(t *testing.T, a *Adapter, configure func(*goja.Runtime) error, conversion string) {
	t.Helper()
	initialized := make(chan error, 1)
	if err := a.Submit(func(vm *goja.Runtime) {
		if configure != nil {
			if err := configure(vm); err != nil {
				initialized <- err
				return
			}
		}
		_, err := vm.RunString(`
			process.exitCode = 37;
			const timer = setTimeout(function() {}, 1);
			let coercions = 0;
			timer._idlePrev.expiry = {
				[Symbol.toPrimitive]() {
					if (++coercions === 1) return 1e12;
					` + conversion + `
				}
			};
		`)
		initialized <- err
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-initialized:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timer expiry fixture was not initialized")
	}
}

func TestTimerBackendExpiryAbort(t *testing.T) {
	a, records := newFormattingHostBoundaryAdapter(t)
	entered := make(chan struct{})
	installTimerExpiryConversion(t, a, func(vm *goja.Runtime) error {
		return vm.Set("entered", func() { close(entered) })
	}, `entered(); for (;;) {}`)
	awaitHostAbort(t, entered, "timer expiry conversion")
	cause := new(hostBoundaryAbortCause)
	if err := a.Abort(cause); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, a.Done(), "aborted timer expiry conversion")
	if calls := cause.calls.Load(); calls != 0 {
		t.Errorf("diagnostics called the abort cause's Error method %d times", calls)
	}
	if code, set := a.ExitCode(); !set || code != 37 {
		t.Errorf("host abort changed script exit status to (%d, %t)", code, set)
	}
	select {
	case record := <-records:
		t.Errorf("host abort emitted a diagnostic: %q / %q / %q", record.component, record.callback, record.message)
	default:
	}
}

func TestTimerBackendExpiryProcessExit(t *testing.T) {
	a, records := newFormattingHostBoundaryAdapter(t)
	installTimerExpiryConversion(t, a, nil, `process.exit(23);`)
	awaitHostAbort(t, a.Done(), "process.exit during timer expiry conversion")
	if code, set := a.ExitCode(); !set || code != 23 {
		t.Errorf("script exit status = (%d, %t), want (23, true)", code, set)
	}
	select {
	case record := <-records:
		t.Errorf("process.exit emitted a diagnostic: %q / %q / %q", record.component, record.callback, record.message)
	default:
	}
}

func TestTimerBackendExpiryNativeFailures(t *testing.T) {
	for _, javascript := range []bool{false, true} {
		name := "native_panic"
		if javascript {
			name = "javascript_exception"
		}
		t.Run(name, func(t *testing.T) {
			a, records := newFormattingHostBoundaryAdapter(t)
			failure := errors.New("timer expiry conversion failed")
			var thrown *goja.Object
			var uncaughtCalls atomic.Int32
			installTimerExpiryConversion(t, a, func(vm *goja.Runtime) error {
				if err := vm.Set("uncaught", func() { uncaughtCalls.Add(1) }); err != nil {
					return err
				}
				if _, err := vm.RunString(`process.on("uncaughtException", uncaught);`); err != nil {
					return err
				}
				thrown = vm.NewTypeError("timer expiry conversion failed")
				return vm.Set("failConversion", func() {
					if javascript {
						panic(thrown)
					}
					panic(failure)
				})
			}, `failConversion();`)
			var record hostBoundaryLogRecord
			select {
			case record = <-records:
			case <-time.After(5 * time.Second):
				t.Fatal("timer expiry conversion failure was not reported")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := a.loop.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			awaitHostAbort(t, a.Done(), "shutdown after timer expiry failure")
			if record.component != "eventloop" || record.message != "eventloop: task panicked" {
				t.Errorf("native panic contract changed: %q / %q", record.component, record.message)
			}
			if javascript {
				var exception *goja.Exception
				if !errors.As(record.err, &exception) || exception.Value() != thrown {
					t.Errorf("conversion exception lost its identity: %T", record.panicValue)
				}
			} else if record.panicValue != failure {
				t.Errorf("conversion panic lost its identity: %T", record.panicValue)
			}
			if calls := uncaughtCalls.Load(); calls != 0 {
				t.Errorf("native expiry conversion failure entered JavaScript diagnostics %d times", calls)
			}
			select {
			case extra := <-records:
				t.Errorf("duplicate conversion diagnostic: %q / %q", extra.component, extra.message)
			default:
			}
		})
	}
}

func TestTimerBackendExpiryForeignInterruption(t *testing.T) {
	foreign := goja.New()
	cause := new(hostBoundaryAbortCause)
	foreign.Interrupt(cause)
	_, interrupted := foreign.RunString(`42`)
	if _, ok := interrupted.(*goja.InterruptedError); !ok {
		t.Fatalf("foreign completion = %T, want *goja.InterruptedError", interrupted)
	}
	failure := errors.New("native failure beside foreign interruption")
	joined := errors.Join(interrupted, failure)
	a, records := newFormattingHostBoundaryAdapter(t)
	installTimerExpiryConversion(t, a, func(vm *goja.Runtime) error {
		return vm.Set("failConversion", func() { panic(joined) })
	}, `failConversion();`)
	awaitHostAbort(t, a.Done(), "foreign interruption during timer expiry conversion")
	if calls := cause.calls.Load(); calls != 0 {
		t.Errorf("diagnostics called the foreign interruption cause's Error method %d times", calls)
	}
	select {
	case record := <-records:
		if record.component != "goja-eventloop" || !errors.Is(record.err, joined) || !errors.Is(record.err, failure) || !errors.Is(record.err, interrupted) {
			t.Errorf("foreign interruption lost its completion or native sibling: %q / %q / %T", record.component, record.message, record.err)
		}
	default:
		t.Error("foreign interruption was suppressed")
	}
	select {
	case record := <-records:
		t.Errorf("duplicate foreign interruption diagnostic: %q / %q", record.component, record.message)
	default:
	}
}

// Expiry conversion failures that raise a JavaScript exception must be wrapped
// safely before entering eventloop panic diagnostics so logging never invokes
// user coercion hooks on the thrown object (synchronously or off-owner).
func TestTimerBackendExpiryExceptionDoesNotCoerceOnLog(t *testing.T) {
	a, records := newFormattingHostBoundaryAdapter(t)
	var thrown *goja.Object
	var coercions atomic.Int32
	installTimerExpiryConversion(t, a, func(vm *goja.Runtime) error {
		if err := vm.Set("coerced", func() { coercions.Add(1) }); err != nil {
			return err
		}
		val, err := vm.RunString(`({
			[Symbol.toPrimitive]() { coerced(); return "unsafe"; },
			toString() { coerced(); return "unsafe"; },
		})`)
		if err != nil {
			return err
		}
		thrown = val.ToObject(vm)
		return vm.Set("failConversion", func() { panic(thrown) })
	}, `failConversion();`)
	var record hostBoundaryLogRecord
	select {
	case record = <-records:
	case <-time.After(5 * time.Second):
		t.Fatal("timer expiry conversion failure was not reported")
	}
	// Format the reported error from a separate goroutine to exercise off-owner
	// diagnostic logging under -race.
	formatted := make(chan string, 1)
	go func() { formatted <- record.err.Error() }()
	if message := <-formatted; !strings.Contains(message, "convert timer expiry") || strings.Contains(message, "unsafe") {
		t.Errorf("unexpected expiry diagnostic message: %q", message)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.loop.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	awaitHostAbort(t, a.Done(), "shutdown after expiry exception")

	if n := coercions.Load(); n != 0 {
		t.Errorf("timer expiry diagnostic coerced thrown JS object %d times, want 0", n)
	}
	var exception *goja.Exception
	if !errors.As(record.err, &exception) || exception.Value() != thrown {
		t.Errorf("conversion exception lost its identity: %T (%v)", record.panicValue, record.err)
	}
}
