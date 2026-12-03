package gojaeventloop

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/joeycumines/goja"
)

// Terminal control and diagnostic suppression are separate decisions. Each
// completion boundary must stop dispatch for an own process.exit while still
// reporting the entire native error tree when it contains another failure.
func TestProcessExitJoinedFailuresRemainObservable(t *testing.T) {
	foreignVM := goja.New()
	foreignVM.Interrupt(processExitSignal{adapter: new(Adapter), code: 5})
	_, foreignExit := foreignVM.RunString(`42`)
	if _, ok := processExitCode(foreignExit); !ok {
		t.Fatalf("foreign completion = %T, want process.exit", foreignExit)
	}
	for _, sink := range []string{"submit", "process_event", "promise_job_report"} {
		t.Run(sink, func(t *testing.T) {
			for _, shape := range []struct {
				name        string
				join        func(exit, failure error) error
				wantError   bool
				wantNative  bool
				wantForeign bool
			}{
				{name: "wrapped", join: func(exit, _ error) error { return exit }},
				{name: "joined", join: func(exit, _ error) error { return errors.Join(exit) }},
				{name: "failure_first", join: func(exit, failure error) error { return errors.Join(failure, exit) }, wantError: true, wantNative: true},
				{name: "failure_last", join: func(exit, failure error) error { return errors.Join(exit, failure) }, wantError: true, wantNative: true},
				{name: "foreign_first", join: func(exit, _ error) error { return errors.Join(foreignExit, exit) }, wantError: true, wantForeign: true},
			} {
				t.Run(shape.name, func(t *testing.T) {
					a, records := newFormattingHostBoundaryAdapter(t)
					failure := errors.New("native failure beside process.exit")
					var wrapperCalls, uncaughtCalls atomic.Int32
					var original error
					if err := a.Submit(func(vm *goja.Runtime) {
						if err := vm.Set("uncaught", func() { uncaughtCalls.Add(1) }); err != nil {
							t.Error(err)
							return
						}
						if _, err := vm.RunString(`process.on("uncaughtException", uncaught);`); err != nil {
							t.Error(err)
							return
						}
						completion := func() error {
							_, exit := vm.RunString(`process.exit(23)`)
							if !a.ownProcessExit(exit) {
								t.Errorf("exit completion = %T, want this adapter's process.exit", exit)
							}
							original = &lazyRuntimeTestError{cause: shape.join(exit, failure), calls: &wrapperCalls}
							return original
						}
						switch sink {
						case "submit":
							panic(completion())
						case "process_event":
							if err := a.processObj.Set("emit", func(call goja.FunctionCall) goja.Value {
								if call.Argument(0).String() == "custom" {
									panic(completion())
								}
								return vm.ToValue(false)
							}); err != nil {
								t.Error(err)
								return
							}
							outcome := a.emitProcessOutcome("custom")
							if !outcome.emitted || !outcome.terminal || outcome.exceptionHandled {
								t.Errorf("process outcome = %+v, want terminal emission", outcome)
							}
						case "promise_job_report":
							a.reportPromiseJobError(completion())
						}
					}); err != nil {
						t.Fatal(err)
					}
					awaitHostAbort(t, a.Done(), "process.exit completion")
					if code, set := a.ExitCode(); !set || code != 23 {
						t.Errorf("ExitCode = (%d, %t), want (23, true)", code, set)
					}
					if calls := wrapperCalls.Load(); calls != 0 {
						t.Errorf("diagnostics invoked the native wrapper's Error method %d times", calls)
					}
					if calls := uncaughtCalls.Load(); calls != 0 {
						t.Errorf("process.exit entered JavaScript diagnostics %d times", calls)
					}
					if shape.wantError {
						select {
						case record := <-records:
							if record.component != "goja-eventloop" || !errors.Is(record.err, original) {
								t.Errorf("diagnostic lost the native error tree: %q / %T", record.component, record.err)
							}
							if shape.wantNative && !errors.Is(record.err, failure) {
								t.Error("diagnostic lost the joined native failure")
							}
							if shape.wantForeign && !errors.Is(record.err, foreignExit) {
								t.Error("diagnostic lost the foreign process.exit")
							}
						default:
							t.Error("own process.exit suppressed a joined failure")
						}
					}
					select {
					case record := <-records:
						t.Errorf("unexpected diagnostic: %q / %q", record.component, record.message)
					default:
					}
				})
			}
		})
	}
}

func TestRuntimeControlDoesNotClassifyCompletionPayload(t *testing.T) {
	a := newBoundAdapterForNode26Test(t)
	exit := processExitSignal{adapter: a, code: 23}
	interruptedVM := goja.New()
	interruptedVM.Interrupt(exit)
	_, interrupted := interruptedVM.RunString(`42`)
	thrown := a.runtime.Try(func() { panic(a.runtime.NewGoError(interrupted)) })
	if terminal, _ := a.handleRuntimeControl(thrown); terminal {
		t.Fatal("catchable GoError payload became process.exit")
	}
	interruptedVM.ClearInterrupt()
	interruptedVM.Interrupt(errors.Join(exit))
	_, payload := interruptedVM.RunString(`42`)
	if terminal, _ := a.handleRuntimeControl(payload); terminal {
		t.Fatal("nested interruption payload became process.exit")
	}
	request := &adapterAbort{cause: errors.New("host cancellation")}
	a.hostAbort.Store(request)
	interruptedVM.ClearInterrupt()
	interruptedVM.Interrupt(request)
	_, aborted := interruptedVM.RunString(`42`)
	if terminal, report := a.handleRuntimeControl(errors.Join(interrupted, aborted)); !terminal || report {
		t.Error("mixed own exit and abort were not recognized as pure terminal control")
	}
	if terminal, report := a.handleRuntimeControl(errors.Join(aborted, thrown)); !terminal || !report {
		t.Error("host abort suppressed a catchable exception carrying a control payload")
	}
}
