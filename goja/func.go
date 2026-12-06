package goja

import (
	"reflect"

	"github.com/joeycumines/goja/unistring"
)

type resultType uint8

const (
	resultNormal resultType = iota
	resultYield
	resultYieldRes      // a yield that expects a value in return
	resultYieldDelegate // yield*
	resultYieldDelegateRes
	resultAwait
)

// used both as an instruction and as a Value
type yieldMarker struct {
	valueNull
	resultType resultType
}

var (
	await = &yieldMarker{resultType: resultAwait}

	yield            = &yieldMarker{resultType: resultYield}
	yieldRes         = &yieldMarker{resultType: resultYieldRes}
	yieldDelegate    = &yieldMarker{resultType: resultYieldDelegate}
	yieldDelegateRes = &yieldMarker{resultType: resultYieldDelegateRes}
	yieldEmpty       = &yieldMarker{resultType: resultYield}
)

// AsyncContextTracker is a handler that allows to track an async execution context to ensure it remains
// consistent across all callback invocations.
// Whenever a Promise reaction job is scheduled the Grab method is called. It is supposed to return the
// current context. The same context will be supplied to the Resumed method before the reaction handler
// is invoked. The Exited method is called after the reaction handler returns or throws, but before the
// derived promise's capability is resolved or rejected, so the tracker does not span downstream resolution
// (thenable assimilation, reaction triggering).
// This means that for each invocation of the Grab method there will be exactly one subsequent invocation
// of Resumed and then Exited methods (assuming the Promise is fulfilled or rejected). Also, the Resumed/Exited
// calls cannot be nested, so Exited can simply clear the current context instead of popping from a stack.
//
// The tracker is captured at reaction scheduling time. If the tracker is replaced or cleared after a
// reaction is scheduled but before it runs, the pending reaction still uses the tracker that was active
// when it was scheduled.
//
// Resumed and Exited are called for all reaction types, including nil-handler propagation reactions
// (e.g. Promise.resolve(1).then()).
//
// Note, this works for both async functions and regular Promise.then()/Promise.catch() callbacks.
// See TestAsyncContextTracker for more insight.
//
// To register it call Runtime.SetAsyncContextTracker().
type AsyncContextTracker interface {
	Grab() (trackingObject interface{})
	Resumed(trackingObject interface{})
	Exited()
}

type funcObjectImpl interface {
	source() String
}

type baseFuncObject struct {
	baseObject

	lenProp valueProperty
}

type baseJsFuncObject struct {
	baseFuncObject

	stash   *stash
	privEnv *privateEnv

	prg    *Program
	src    string
	strict bool
}

type funcObject struct {
	baseJsFuncObject
}

type generatorFuncObject struct {
	baseJsFuncObject
}

type asyncFuncObject struct {
	baseJsFuncObject
}

type classFuncObject struct {
	baseJsFuncObject
	initFields   *Program
	computedKeys []Value

	privateEnvType *privateEnvType
	privateMethods []Value

	derived bool
}

type methodFuncObject struct {
	baseJsFuncObject
	homeObject *Object
}

type generatorMethodFuncObject struct {
	methodFuncObject
}

type asyncMethodFuncObject struct {
	methodFuncObject
}

type arrowFuncObject struct {
	baseJsFuncObject
	funcObj   *Object
	newTarget Value
}

type asyncArrowFuncObject struct {
	arrowFuncObject
}

type nativeFuncObject struct {
	baseFuncObject

	f           func(FunctionCall) Value
	construct   func(args []Value, newTarget *Object) *Object
	initialName unistring.String
}

// iteratorNextFunction contains a special shortcut which can be used to get the next iterator result without
// creating an IteratorResult object. This saves memory for for-of loops.
type iteratorNextFunction struct {
	nativeFuncObject
	getNextResult func(this *Object) func(Value) (Value, bool)
	// A bound Go next method retains its resource owner even when borrowed
	// by a different iterator object.
	nativeStop func()
}

type wrappedFuncObject struct {
	nativeFuncObject
	wrapped reflect.Value
}

type boundFuncObject struct {
	nativeFuncObject
	wrapped *Object
}

type generatorState uint8

const (
	genStateUndefined generatorState = iota
	genStateSuspendedStart
	genStateExecuting
	genStateSuspendedYield
	genStateSuspendedYieldRes
	genStateCompleted
)

type generatorObject struct {
	baseObject
	gen              generator
	delegated        *iteratorRecord
	state            generatorState
	hasYieldDelegate bool
}

func (f *nativeFuncObject) source() String {
	return nativeFunctionSource(stringValueFromRaw(f.initialName))
}

func nativeFunctionSource(name String) String {
	return asciiString("function ").Concat(name).Concat(asciiString("() { [native code] }"))
}

func (f *boundFuncObject) source() String {
	return nativeFunctionSource(stringEmpty)
}

func (f *nativeFuncObject) export(*objectExportCtx) interface{} {
	return f.f
}

func (f *wrappedFuncObject) exportType() reflect.Type {
	return f.wrapped.Type()
}

func (f *wrappedFuncObject) export(*objectExportCtx) interface{} {
	return f.wrapped.Interface()
}

func (f *funcObject) _addProto(n unistring.String) Value {
	if n == "prototype" {
		if _, exists := f.values[n]; !exists {
			return f.addPrototype()
		}
	}
	return nil
}

func (f *funcObject) hasAndGetStr(name unistring.String, receiver Value) (Value, bool) {
	return f.hasAndGetOwnStr(name, f.getOwnPropStr(name), receiver)
}

func (f *funcObject) getStr(p unistring.String, receiver Value) Value {
	return f.getStrWithOwnProp(f.getOwnPropStr(p), p, receiver)
}

func (f *funcObject) getOwnPropStr(name unistring.String) Value {
	if v := f._addProto(name); v != nil {
		return v
	}

	return f.baseObject.getOwnPropStr(name)
}

func (f *funcObject) setOwnStr(name unistring.String, val Value, throw bool) bool {
	f._addProto(name)
	return f.baseObject.setOwnStr(name, val, throw)
}

func (f *funcObject) setForeignStr(name unistring.String, val, receiver Value, throw bool) (bool, bool) {
	return f._setForeignStr(name, f.getOwnPropStr(name), val, receiver, throw)
}

func (f *funcObject) defineOwnPropertyStr(name unistring.String, descr PropertyDescriptor, throw bool) bool {
	f._addProto(name)
	return f.baseObject.defineOwnPropertyStr(name, descr, throw)
}

func (f *funcObject) deleteStr(name unistring.String, throw bool) bool {
	f._addProto(name)
	return f.baseObject.deleteStr(name, throw)
}

func (f *funcObject) addPrototype() Value {
	proto := f.val.runtime.NewObject()
	proto.self._putProp("constructor", f.val, true, false, true)
	return f._putProp("prototype", proto, true, false, false)
}

func (f *funcObject) hasOwnPropertyStr(name unistring.String) bool {
	if f.baseObject.hasOwnPropertyStr(name) {
		return true
	}

	if name == "prototype" {
		return true
	}
	return false
}

func (f *funcObject) stringKeys(all bool, accum []Value) []Value {
	if all {
		if _, exists := f.values["prototype"]; !exists {
			accum = append(accum, asciiString("prototype"))
		}
	}
	return f.baseFuncObject.stringKeys(all, accum)
}

func (f *funcObject) iterateStringKeys() iterNextFunc {
	if _, exists := f.values["prototype"]; !exists {
		f.addPrototype()
	}
	return f.baseFuncObject.iterateStringKeys()
}

func (f *baseFuncObject) createInstance(newTarget *Object) *Object {
	r := f.val.runtime
	if newTarget == nil {
		newTarget = f.val
	}
	proto := r.getPrototypeFromCtor(newTarget, nil, r.global.ObjectPrototype)

	return f.val.runtime.newBaseObject(proto, classObject).val
}

func (f *baseJsFuncObject) source() String {
	return newStringValue(f.src)
}

func (f *baseJsFuncObject) construct(args []Value, newTarget *Object) *Object {
	if newTarget == nil {
		newTarget = f.val
	}
	r := f.val.runtime
	proto := r.getPrototypeFromCtor(newTarget, nil, r.global.ObjectPrototype)

	obj := r.newBaseObject(proto, classObject).val
	ret := f.call(FunctionCall{
		This:      obj,
		Arguments: args,
	}, newTarget)

	if ret, ok := ret.(*Object); ok {
		return ret
	}
	return obj
}

func (f *classFuncObject) Call(FunctionCall) Value {
	panic(f.val.runtime.NewTypeError("Class constructor cannot be invoked without 'new'"))
}

func (f *classFuncObject) assertCallable() (func(FunctionCall) Value, bool) {
	return f.Call, true
}

func (f *classFuncObject) vmCall(vm *vm, n int) {
	f.Call(FunctionCall{This: _undefined})
}

func (f *classFuncObject) exportType() reflect.Type {
	return reflectTypeCtor
}

func (f *classFuncObject) Construct(ccall ConstructorCall) *Object {
	return f.construct(ccall.Arguments, ccall.NewTarget)
}

func (f *classFuncObject) export(*objectExportCtx) interface{} {
	return f.Construct
}

func (f *classFuncObject) createInstance(args []Value, newTarget *Object) (instance *Object) {
	if f.derived {
		if ctor := f.prototype.self.assertConstructor(); ctor != nil {
			instance = ctor(args, newTarget)
		} else {
			panic(f.val.runtime.NewTypeError("Super constructor is not a constructor"))
		}
	} else {
		instance = f.baseFuncObject.createInstance(newTarget)
	}
	return
}

func (f *classFuncObject) _initFields(instance *Object) {
	if f.privateEnvType != nil {
		if len(f.privateMethods) > 0 && !instance.self.isExtensible() {
			panic(f.val.runtime.NewTypeError("Cannot add private methods to non-extensible object"))
		}
		penv := instance.self.getPrivateEnv(f.privateEnvType, true)
		penv.methods = f.privateMethods
	}
	if f.initFields != nil {
		vm := f.val.runtime.vm
		sp := vm.sp
		vm.pushCtx()
		defer func() {
			vm.popCtx()
			vm.sp = sp
		}()
		vm.prg = f.initFields
		vm.stash = f.stash
		vm.privEnv = f.privEnv
		vm.newTarget = nil
		// enterFunc derives the stack base from vm.args, which otherwise still
		// holds the argument count of whichever function is executing 'new'.
		vm.args = 0

		// so that 'super' base could be correctly resolved (including from direct eval())
		vm.push(f.val)

		vm.sb = vm.sp
		vm.push(instance)
		vm.pc = 0
		ex := vm.runTry()
		if ex != nil {
			panic(ex)
		}
	}
}

func (f *classFuncObject) construct(args []Value, newTarget *Object) *Object {
	if newTarget == nil {
		newTarget = f.val
	}
	if f.prg == nil {
		instance := f.createInstance(args, newTarget)
		f._initFields(instance)
		return instance
	} else {
		var instance *Object
		var thisVal Value
		if !f.derived {
			instance = f.createInstance(args, newTarget)
			f._initFields(instance)
			thisVal = instance
		}
		ret := f._call(args, newTarget, thisVal)

		if ret, ok := ret.(*Object); ok {
			return ret
		}
		if f.derived {
			r := f.val.runtime
			if ret != _undefined {
				panic(r.NewTypeError("Derived constructors may only return object or undefined"))
			}
			if v := r.vm.stack[r.vm.sp+1]; v != nil { // using residual 'this' value (a bit hacky)
				instance = r.toObject(v)
			} else {
				panic(r.newError(r.getReferenceError(), "Must call super constructor in derived class before returning from derived constructor"))
			}
		}
		return instance
	}
}

func (f *classFuncObject) assertConstructor() func(args []Value, newTarget *Object) *Object {
	return f.construct
}

func (f *baseJsFuncObject) Call(call FunctionCall) Value {
	return f.call(call, nil)
}

func (f *arrowFuncObject) Call(call FunctionCall) Value {
	return f._call(call.Arguments, f.newTarget, nil)
}

func (f *baseJsFuncObject) __call(args []Value, newTarget, this Value) (Value, *Exception) {
	vm := f.val.runtime.vm

	vm.pushTryFrame(tryPanicMarker, -1)
	defer vm.popTryFrame()

	var needPop bool
	if vm.prg != nil {
		vm.pushCtx()
		vm.callStack = append(vm.callStack, context{pc: -2}) // extra frame so that run() halts after ret
		needPop = true
	} else {
		vm.pushCtx()
		vm.callStack[len(vm.callStack)-1].pc = -2
	}

	vm.stack.expand(vm.sp + len(args) + 1)
	vm.stack[vm.sp] = f.val
	vm.sp++
	vm.stack[vm.sp] = this
	vm.sp++
	for _, arg := range args {
		if arg != nil {
			vm.stack[vm.sp] = arg
		} else {
			vm.stack[vm.sp] = _undefined
		}
		vm.sp++
	}

	vm.args = len(args)
	vm.prg = f.prg
	vm.stash = f.stash
	vm.privEnv = f.privEnv
	vm.newTarget = newTarget
	vm.pc = 0
	for {
		ex := vm.runTryInner()
		if ex != nil {
			return nil, ex
		}
		if vm.halted() {
			break
		}
	}
	if needPop {
		vm.popCtx()
	}

	return vm.pop(), nil
}

func (f *baseJsFuncObject) _call(args []Value, newTarget, this Value) Value {
	res, ex := f.__call(args, newTarget, this)
	if ex != nil {
		panic(ex)
	}
	return res
}

func (f *baseJsFuncObject) call(call FunctionCall, newTarget Value) Value {
	return f._call(call.Arguments, newTarget, nilSafe(call.This))
}

func (f *baseJsFuncObject) export(*objectExportCtx) interface{} {
	return f.Call
}

func (f *baseFuncObject) exportType() reflect.Type {
	return reflectTypeFunc
}

func (f *baseFuncObject) typeOf() String {
	return stringFunction
}

func (f *baseJsFuncObject) assertCallable() (func(FunctionCall) Value, bool) {
	return f.Call, true
}

func (f *funcObject) assertConstructor() func(args []Value, newTarget *Object) *Object {
	return f.construct
}

func (f *baseJsFuncObject) vmCall(vm *vm, n int) {
	vm.pushCtx()
	vm.args = n
	vm.prg = f.prg
	vm.stash = f.stash
	vm.privEnv = f.privEnv
	vm.pc = 0
	vm.stack[vm.sp-n-1], vm.stack[vm.sp-n-2] = vm.stack[vm.sp-n-2], vm.stack[vm.sp-n-1]
}

func (f *arrowFuncObject) assertCallable() (func(FunctionCall) Value, bool) {
	return f.Call, true
}

func (f *arrowFuncObject) vmCall(vm *vm, n int) {
	vm.pushCtx()
	vm.args = n
	vm.prg = f.prg
	vm.stash = f.stash
	vm.privEnv = f.privEnv
	vm.pc = 0
	vm.stack[vm.sp-n-1], vm.stack[vm.sp-n-2] = nil, vm.stack[vm.sp-n-1]
	vm.newTarget = f.newTarget
}

func (f *arrowFuncObject) export(*objectExportCtx) interface{} {
	return f.Call
}

func (f *baseFuncObject) init(name unistring.String, length Value) {
	f.baseObject.init()

	f.lenProp.configurable = true
	f.lenProp.value = length
	f._put("length", &f.lenProp)

	f._putProp("name", stringValueFromRaw(name), false, false, true)
}

func (f *nativeFuncObject) init(name unistring.String, length Value) {
	// [[InitialName]] is immutable metadata. Function.prototype.toString must
	// not read or coerce the configurable JavaScript name property.
	f.initialName = name
	f.baseFuncObject.init(name, length)
}

func hasInstance(val *Object, v Value) bool {
	if v, ok := v.(*Object); ok {
		o := val.self.getStr("prototype", nil)
		if o1, ok := o.(*Object); ok {
			for {
				v = v.self.proto()
				if v == nil {
					return false
				}
				if o1 == v {
					return true
				}
			}
		} else {
			panic(val.runtime.NewTypeError("prototype is not an object"))
		}
	}

	return false
}

func (f *baseFuncObject) hasInstance(v Value) bool {
	return hasInstance(f.val, v)
}

func (f *nativeFuncObject) defaultConstruct(ccall func(ConstructorCall) *Object, args []Value, newTarget *Object) *Object {
	obj := f.createInstance(newTarget)
	ret := ccall(ConstructorCall{
		This:      obj,
		Arguments: args,
		NewTarget: newTarget,
	})

	if ret != nil {
		return ret
	}
	return obj
}

func (f *nativeFuncObject) assertCallable() (func(FunctionCall) Value, bool) {
	if f.f != nil {
		return f.f, true
	}
	return nil, false
}

func (f *nativeFuncObject) vmCall(vm *vm, n int) {
	if f.f != nil {
		vm.pushCtx()
		vm.prg = nil
		vm.sb = vm.sp - n // so that [sb-1] points to the callee
		ret := f.f(FunctionCall{
			Arguments: vm.stack[vm.sp-n : vm.sp],
			This:      vm.stack[vm.sp-n-2],
		})
		if ret == nil {
			ret = _undefined
		}
		vm.stack[vm.sp-n-2] = ret
		vm.popCtx()
	} else {
		vm.stack[vm.sp-n-2] = _undefined
	}
	vm.sp -= n + 1
	vm.pc++
}

func (f *nativeFuncObject) assertConstructor() func(args []Value, newTarget *Object) *Object {
	return f.construct
}

func (f *boundFuncObject) hasInstance(v Value) bool {
	return instanceOfOperator(v, f.wrapped)
}

func (f *baseJsFuncObject) prepareForVmCall(call FunctionCall) {
	vm := f.val.runtime.vm
	args := call.Arguments
	vm.stack.expand(vm.sp + len(args) + 1)
	vm.stack[vm.sp] = call.This
	vm.sp++
	vm.stack[vm.sp] = f.val
	vm.sp++
	for _, arg := range args {
		if arg != nil {
			vm.stack[vm.sp] = arg
		} else {
			vm.stack[vm.sp] = _undefined
		}
		vm.sp++
	}
}

func (f *baseJsFuncObject) asyncCall(call FunctionCall, vmCall func(*vm, int)) Value {
	f.prepareForVmCall(call)
	ar := &asyncRunner{
		f:      f.val,
		vmCall: vmCall,
	}
	ar.start(len(call.Arguments))
	return ar.promiseCap.promise
}

func (f *asyncFuncObject) Call(call FunctionCall) Value {
	return f.asyncCall(call, f.baseJsFuncObject.vmCall)
}

func (f *asyncFuncObject) assertCallable() (func(FunctionCall) Value, bool) {
	return f.Call, true
}

func (f *asyncFuncObject) export(*objectExportCtx) interface{} {
	return f.Call
}

func (f *asyncArrowFuncObject) Call(call FunctionCall) Value {
	return f.asyncCall(call, f.arrowFuncObject.vmCall)
}

func (f *asyncArrowFuncObject) assertCallable() (func(FunctionCall) Value, bool) {
	return f.Call, true
}

func (f *asyncArrowFuncObject) export(*objectExportCtx) interface{} {
	return f.Call
}

func (f *asyncArrowFuncObject) vmCall(vm *vm, n int) {
	f.asyncVmCall(vm, n, f.arrowFuncObject.vmCall)
}

func (f *asyncMethodFuncObject) Call(call FunctionCall) Value {
	return f.asyncCall(call, f.methodFuncObject.vmCall)
}

func (f *asyncMethodFuncObject) assertCallable() (func(FunctionCall) Value, bool) {
	return f.Call, true
}

func (f *asyncMethodFuncObject) export(ctx *objectExportCtx) interface{} {
	return f.Call
}

func (f *asyncMethodFuncObject) vmCall(vm *vm, n int) {
	f.asyncVmCall(vm, n, f.methodFuncObject.vmCall)
}

func (f *baseJsFuncObject) asyncVmCall(vm *vm, n int, vmCall func(*vm, int)) {
	ar := &asyncRunner{
		f:      f.val,
		vmCall: vmCall,
	}
	ar.start(n)
	vm.push(ar.promiseCap.promise)
	vm.pc++
}

func (f *asyncFuncObject) vmCall(vm *vm, n int) {
	f.asyncVmCall(vm, n, f.baseJsFuncObject.vmCall)
}

type asyncRunner struct {
	gen        generator
	promiseCap *promiseCapability
	f          *Object
	vmCall     func(*vm, int)
}

func (ar *asyncRunner) finishStepOnAbrupt(recovered any, completed bool) {
	if recovered == nil && completed {
		return
	}
	suspended := ar.gen.ctx.iterStack
	ar.gen.ctx = execCtx{}
	ar.gen.returning = nil
	if recovered != nil {
		panicAfterNativeCleanup(recovered, func() { closeNativeIteratorStack(suspended) })
	}
	closeNativeIteratorStack(suspended)
}

func (ar *asyncRunner) onFulfilled(call FunctionCall) Value {
	completed := false
	// Registered before curAsyncRunner restoration so LIFO restores
	// curAsyncRunner before any suspended native iterator stop can reenter.
	defer func() { ar.finishStepOnAbrupt(recover(), completed) }()
	previousRunner := ar.gen.vm.curAsyncRunner
	ar.gen.vm.curAsyncRunner = ar
	defer func() {
		ar.gen.vm.curAsyncRunner = previousRunner
	}()
	arg := call.Argument(0)
	res, resType, ex := ar.gen.next(arg)
	_ = ar.step(res, resType == resultNormal, ex)
	completed = true
	return _undefined
}

func (ar *asyncRunner) onRejected(call FunctionCall) Value {
	completed := false
	defer func() { ar.finishStepOnAbrupt(recover(), completed) }()
	previousRunner := ar.gen.vm.curAsyncRunner
	ar.gen.vm.curAsyncRunner = ar
	defer func() {
		ar.gen.vm.curAsyncRunner = previousRunner
	}()
	reason := call.Argument(0)
	res, resType, ex := ar.gen.nextThrow(reason)
	_ = ar.step(res, resType == resultNormal, ex)
	completed = true
	return _undefined
}

func (ar *asyncRunner) step(res Value, done bool, ex *Exception) *Exception {
	r := ar.f.runtime
	for {
		if done || ex != nil {
			if ex == nil {
				ar.promiseCap.resolve(res)
			} else {
				ar.promiseCap.reject(ex.val)
			}
			return ex
		}

		// await
		var promise *Object
		ex = r.vm.try(func() {
			promise = r.promiseResolve(r.getPromise(), res)
		})
		if ex != nil {
			// Await() propagates an abrupt completion from PromiseResolve() as a throw at the
			// await expression, so resume the generator with the exception. It may be caught
			// (or run finally blocks) inside the async function.
			var resType resultType
			res, resType, ex = ar.gen.nextThrow(ex.val)
			done = resType == resultNormal
			continue
		}
		promise.self.(*Promise).addReactions(&promiseReaction{
			typ:         promiseReactionFulfill,
			handler:     &jobCallback{callback: ar.onFulfilled},
			asyncRunner: ar,
		}, &promiseReaction{
			typ:         promiseReactionReject,
			handler:     &jobCallback{callback: ar.onRejected},
			asyncRunner: ar,
		})
		return nil
	}
}

func (ar *asyncRunner) start(nArgs int) {
	r := ar.f.runtime
	ar.gen.vm = r.vm
	frame := r.vm.saveExecutionFrame()
	frame.sp -= nArgs + 2 // the call owns its callee, this, and arguments
	completed := false
	defer func() { ar.gen.restoreOnAbrupt(frame, recover(), completed) }()
	ar.promiseCap = r.newPromiseCapability(r.getPromise())
	sp := r.vm.sp
	ctx := ar.gen.enter()
	// Deferred so that the frames are also popped if step() is aborted by an uncatchable panic (e.g. an
	// Interrupt). Otherwise the call stack never becomes empty again and the job queue is never drained.
	defer ar.gen.leaveNext(ctx)
	ar.vmCall(r.vm, nArgs)
	res, resType, ex := ar.gen.step()
	ex = ar.step(res, resType == resultNormal, ex)
	if ex != nil {
		r.vm.sp = sp - nArgs - 2
	}
	completed = true
}

type generator struct {
	ctx       execCtx
	vm        *vm
	returning Value

	tryStackLen, iterStackLen, refStackLen uint32
}

// A Go execution boundary may own VM frames that have not been removed when a
// nested call panics. Retain the caller's context and stack depths so its state
// can be restored without running JavaScript cleanup or removing caller frames.
type vmExecutionFrame struct {
	context
	sp                                                   int
	callStackLen, tryStackLen, iterStackLen, refStackLen int
}

func (vm *vm) saveExecutionFrame() (frame vmExecutionFrame) {
	vm.saveCtx(&frame.context)
	frame.sp = vm.sp
	frame.callStackLen, frame.tryStackLen = len(vm.callStack), len(vm.tryStack)
	frame.iterStackLen, frame.refStackLen = len(vm.iterStack), len(vm.refStack)
	return
}

func (vm *vm) restoreExecutionFrame(frame vmExecutionFrame) {
	clear(vm.tryStack[frame.tryStackLen:])
	vm.tryStack = vm.tryStack[:frame.tryStackLen]
	clear(vm.callStack[frame.callStackLen:])
	vm.callStack = vm.callStack[:frame.callStackLen]
	vm.restoreCtx(&frame.context)
	vm.sp = frame.sp
	vm.clearStack()
	// Native iterator stops can reenter or call runtime.Goexit. Restore all
	// caller registers before releasing resources from the abandoned frame.
	vm.discardStacks(uint32(frame.iterStackLen), uint32(frame.refStackLen))
}

// restoreOnAbrupt restores the caller's execution frame when a generator or
// async body exits abruptly. Any suspended iterator stack is detached before
// clearing g.ctx so post-suspension exits (such as asyncRunner.start failing in
// ar.step after await) cannot strand iterators that vm.suspend already moved
// out of vm.iterStack. A normal completion (recovered == nil && completed)
// restores nothing.
func (g *generator) restoreOnAbrupt(frame vmExecutionFrame, recovered any, completed bool) {
	if recovered == nil && completed {
		return
	}
	// The VM's throw handler stops at the generator's own panic marker.
	// Remove that marker and restore the caller before releasing resources.
	suspended := g.ctx.iterStack
	g.ctx = execCtx{}
	g.returning = nil
	cleanup := func() {
		// Restore caller registers before any iterator stop can reenter;
		// defer closing suspended records so they still drain if discardStacks
		// inside restoreExecutionFrame calls runtime.Goexit.
		defer closeNativeIteratorStack(suspended)
		g.vm.restoreExecutionFrame(frame)
	}
	if recovered != nil {
		panicAfterNativeCleanup(recovered, cleanup)
	}
	cleanup()
}

func (g *generator) storeLengths() {
	g.tryStackLen, g.iterStackLen, g.refStackLen = uint32(len(g.vm.tryStack)), uint32(len(g.vm.iterStack)), uint32(len(g.vm.refStack))
}

func (g *generator) enter() (ctx genEnterNextCtx) {
	g.vm.pushCtx()
	ctx.callStackLen, ctx.tryStackLen = len(g.vm.callStack), len(g.vm.tryStack)
	g.vm.pushTryFrame(tryPanicMarker, -1)
	g.vm.prg, g.vm.sb, g.vm.pc = nil, -1, -2 // so that vm.run() halts after ret
	g.storeLengths()
	return
}

func (g *generator) enterNextFinallyFrame() (canContinue bool) {
	vm := g.vm
	callStackLen := len(vm.callStack)

	for len(vm.tryStack) > 0 {
		frameIdx := len(vm.tryStack) - 1
		tf := &vm.tryStack[frameIdx]
		if int(tf.callStackLen) != callStackLen { // have we breached the function boundary?
			break
		}
		ex := vm.restoreStacks(tf.iterLen, tf.refLen)
		if ex != nil {
			vm.throw(ex)
			return true
		}
		// IteratorClose may run nested code and grow the try stack.
		tf = &vm.tryStack[frameIdx]
		if tf.finallyPos >= 0 {
			vm.sp = int(tf.sp)
			vm.stash = tf.stash
			vm.privEnv = tf.privEnv
			vm.pc = int(tf.finallyPos)
			// Use -1 rather than tryPanicMarker so that handleThrow() treats this as a regular
			// frame with no handler: it will pop the frame and continue unwinding through any
			// enclosing finally blocks. If this state ever needs to be distinguished from an
			// ordinary no-handler frame, this should become a dedicated marker instead.
			tf.catchPos = -1
			tf.finallyPos = -1
			tf.finallyRet = -2 // -1 would cause it to continue after leaveFinally
			return true
		}
		vm.popTryFrame()
	}
	return
}

func (g *generator) step() (res Value, resultType resultType, ex *Exception) {
	vm := g.vm
	if g.returning == nil {
		for {
			ex = vm.runTryInner()
			if ex != nil {
				return
			}
			if vm.halted() {
				break
			}
		}
		res = vm.pop()
	} else {
		for {
			ex = vm.runTryInner()
			if ex != nil {
				if vm.prg != nil || vm.pc != -2 {
					// The exception was thrown in the outermost finally block, it never got to leaveFinally
					// which does popTryFrame()
					vm.popTryFrame()
				}
				return
			}

			if !vm.halted() {
				// An exception thrown by a nested call (e.g. a constructor) was caught by
				// handleThrow(), which set pc to a catch/finally handler. runTryInner() returned
				// without executing it, so continue running.
				continue
			}

			if vm.prg != nil && vm.pc == -2 { // normal exit from finally
				if g.enterNextFinallyFrame() {
					continue
				}

				// All finally blocks have exited without result
				res, g.returning = g.returning, nil
				ex = vm.restoreStacks(g.iterStackLen, g.refStackLen)
				if ex != nil {
					return
				}
				vm.sp = vm.sb - 1
				vm.callStack = vm.callStack[:len(vm.callStack)-1]

				return
			}
			res = vm.pop()
			if vm.prg == nil { // It was a return, not a yield
				return
			}
			break
		}
	}

	if ym, ok := res.(*yieldMarker); ok {
		resultType = ym.resultType
		g.ctx = execCtx{}
		vm.pc = -vm.pc + 1
		if res != yieldEmpty {
			res = vm.pop()
		} else {
			res = nil
		}
		vm.suspend(&g.ctx, g.tryStackLen, g.iterStackLen, g.refStackLen)
		vm.sp = vm.sb - 1
		vm.callStack = vm.callStack[:len(vm.callStack)-1] // remove the frame with pc == -2, as ret would do
	}
	return
}

type genEnterNextCtx struct {
	callStackLen, tryStackLen int
}

func (g *generator) enterNext() (ctx genEnterNextCtx) {
	g.vm.pushCtx()
	ctx.callStackLen, ctx.tryStackLen = len(g.vm.callStack), len(g.vm.tryStack)
	g.vm.pushTryFrame(tryPanicMarker, -1)
	g.vm.callStack = append(g.vm.callStack, context{pc: -2}) // extra frame so that vm.run() halts after ret
	g.storeLengths()
	g.vm.resume(&g.ctx)
	return
}

func (g *generator) leaveNext(ctx genEnterNextCtx) {
	g.vm.callStack = g.vm.callStack[:ctx.callStackLen]
	g.vm.tryStack = g.vm.tryStack[:ctx.tryStackLen]
	g.vm.popCtx()
}

func (g *generator) next(v Value) (Value, resultType, *Exception) {
	frame := g.vm.saveExecutionFrame()
	completed := false
	defer func() { g.restoreOnAbrupt(frame, recover(), completed) }()
	ctx := g.enterNext()
	defer g.leaveNext(ctx)

	if v != nil {
		g.vm.push(v)
	}
	res, done, ex := g.step()
	completed = true
	return res, done, ex
}

func (g *generator) nextThrow(v interface{}) (Value, resultType, *Exception) {
	frame := g.vm.saveExecutionFrame()
	completed := false
	defer func() { g.restoreOnAbrupt(frame, recover(), completed) }()
	ctx := g.enterNext()
	defer g.leaveNext(ctx)

	ex := g.vm.handleThrow(v)
	if ex != nil {
		completed = true
		return nil, resultNormal, ex
	}

	res, resType, ex := g.step()
	completed = true
	return res, resType, ex
}

func (g *generator) nextReturn(v Value) (Value, resultType, *Exception) {
	g.returning = v
	frame := g.vm.saveExecutionFrame()
	completed := false
	defer func() { g.restoreOnAbrupt(frame, recover(), completed) }()
	ctx := g.enterNext()
	// Deferred before enterNextFinallyFrame() and restoreStacks(): both may close iterators, i.e. run JS that can
	// be interrupted.
	defer g.leaveNext(ctx)
	if !g.enterNextFinallyFrame() {
		vm := g.vm
		g.returning = nil
		ex := vm.restoreStacks(g.iterStackLen, g.refStackLen)
		if ex != nil {
			completed = true
			return nil, resultNormal, ex
		}
		vm.sp = vm.sb - 1
		completed = true
		return v, resultNormal, nil
	}
	res, resType, ex := g.step()
	completed = true
	return res, resType, ex
}

func (g *generatorObject) init(vmCall func(*vm, int), nArgs int) {
	g.baseObject.init()
	vm := g.val.runtime.vm
	g.gen.vm = vm
	frame := vm.saveExecutionFrame()
	frame.sp -= nArgs + 2
	completed := false
	defer func() { g.gen.restoreOnAbrupt(frame, recover(), completed) }()

	ctx := g.gen.enter()
	defer g.gen.leaveNext(ctx) // see asyncRunner.start()
	vmCall(vm, nArgs)

	_, _, ex := g.gen.step()

	if ex != nil {
		panic(ex)
	}

	g.state = genStateSuspendedStart
	completed = true
}

func (g *generatorObject) validate() {
	if g.state == genStateExecuting {
		panic(g.val.runtime.NewTypeError("Illegal generator state"))
	}
}

// finishOnAbrupt completes the generator when its body exits abruptly. A
// JavaScript exception follows the normal completion path; any other recovered
// value, or a direct runtime.Goexit, releases native resources via
// finishNativeCleanup so a stop's Goexit can neither replace the primary
// failure nor strand the generator.
func (g *generatorObject) finishOnAbrupt(recovered any, completed bool) {
	if recovered != nil && isJsException(recovered) {
		g.state = genStateCompleted
		g.delegated = nil
		g.gen.ctx = execCtx{}
		g.gen.returning = nil
		panic(recovered)
	}
	finishNativeCleanup(recovered, completed, g.closeNative)
}

func (g *generatorObject) closeNative() {
	delegated, stack := g.delegated, g.gen.ctx.iterStack
	g.state = genStateCompleted
	g.delegated = nil
	g.gen.ctx = execCtx{}
	g.gen.returning = nil
	defer closeNativeIteratorStack(stack)
	if delegated != nil {
		delegated.closeNative()
	}
}

func closeNativeIteratorStack(stack []iterStackItem) {
	defer func() {
		if len(stack) != 0 {
			closeNativeIteratorStack(stack)
		}
	}()
	for len(stack) != 0 {
		i := len(stack) - 1
		item := stack[i]
		stack[i] = iterStackItem{}
		stack = stack[:i]
		if item.iter != nil {
			item.iter.closeNative()
		}
		if item.aiter != nil {
			item.aiter.closeNative()
		}
	}
}

func (g *generatorObject) step(res Value, resType resultType, ex *Exception) Value {
	if ex != nil {
		g.delegated = nil
		g.state = genStateCompleted
		panic(ex)
	}
	switch resType {
	case resultYield:
		g.state = genStateSuspendedYield
		return g.val.runtime.createIterResultObject(res, false)
	case resultYieldDelegate:
		g.state = genStateSuspendedYield
		return g.delegate(res)
	case resultYieldRes:
		g.state = genStateSuspendedYieldRes
		return g.val.runtime.createIterResultObject(res, false)
	case resultYieldDelegateRes:
		g.state = genStateSuspendedYieldRes
		return g.delegate(res)
	case resultNormal:
		g.state = genStateCompleted
		return g.val.runtime.createIterResultObject(res, true)
	default:
		panic(g.val.runtime.NewTypeError("Runtime bug: unexpected result type: %v", resType))
	}
}

func (g *generatorObject) stepResult(res Value, resType resultType, ex *Exception) (Value, bool) {
	if ex != nil {
		g.delegated = nil
		g.state = genStateCompleted
		panic(ex)
	}
	switch resType {
	case resultYield:
		g.state = genStateSuspendedYield
		return res, true
	case resultYieldDelegate:
		g.state = genStateSuspendedYield
		return g.delegateResult(res)
	case resultYieldRes:
		g.state = genStateSuspendedYieldRes
		return res, true
	case resultYieldDelegateRes:
		g.state = genStateSuspendedYieldRes
		return g.delegateResult(res)
	case resultNormal:
		g.state = genStateCompleted
		return res, false
	default:
		panic(g.val.runtime.NewTypeError("Runtime bug: unexpected result type: %v", resType))
	}
}

func (g *generatorObject) delegate(v Value) Value {
	ex := g.val.runtime.try(func() {
		g.delegated = g.val.runtime.getIterator(v, nil)
	})
	if ex != nil {
		g.delegated = nil
		g.state = genStateCompleted
		return g.step(g.gen.nextThrow(ex))
	}
	return g.next(_undefined)
}

func (g *generatorObject) delegateResult(v Value) (Value, bool) {
	ex := g.val.runtime.try(func() {
		g.delegated = g.val.runtime.getIterator(v, nil)
	})
	if ex != nil {
		g.delegated = nil
		g.state = genStateCompleted
		return g.stepResult(g.gen.nextThrow(ex))
	}
	return g.nextResult(_undefined)
}

func (g *generatorObject) tryCallDelegated(fn func() (Value, bool)) (ret Value, done bool) {
	ex := g.val.runtime.try(func() {
		ret, done = fn()
	})
	if ex != nil {
		g.delegated = nil
		g.state = genStateExecuting
		return g.step(g.gen.nextThrow(ex)), false
	}
	return
}

func (g *generatorObject) callDelegated(method func(FunctionCall) Value, v Value) (Value, bool) {
	// A delegated native generator method can recurse after the delegating
	// generator has suspended its interpreted frame. Keep a call frame here
	// so such yield* chains are covered by the runtime's stack-depth limit.
	vm := g.val.runtime.vm
	vm.pushCtx()
	defer vm.popCtx()
	res := g.val.runtime.toObject(method(FunctionCall{This: g.delegated.iterator, Arguments: []Value{v}}))
	if iteratorComplete(res) {
		g.delegated = nil
		return iteratorValue(res), true
	}
	return res, false
}

func (g *generatorObject) nextResult(v Value) (Value, bool) {
	g.validate()
	if g.state == genStateCompleted {
		return _undefined, false
	}
	completed := false
	defer func() { g.finishOnAbrupt(recover(), completed) }()
	if g.delegated != nil {
		var value Value
		var valid bool
		ex := g.val.runtime.try(func() {
			if g.delegated.nextRes != nil {
				value, valid = g.delegated.nextRes(v)
			} else {
				res := g.val.runtime.toObject(g.delegated.next(FunctionCall{This: g.delegated.iterator, Arguments: []Value{v}}))
				value = iteratorValue(res)
				valid = !iteratorComplete(res)
			}
		})
		if ex != nil {
			g.delegated = nil
			g.state = genStateExecuting
			ret, ok := g.stepResult(g.gen.nextThrow(ex))
			completed = true
			return ret, ok
		}

		if valid {
			completed = true
			return value, true
		} else {
			g.delegated = nil
			v = value
		}
	}
	if g.state != genStateSuspendedYieldRes {
		v = nil
	}
	g.state = genStateExecuting
	ret, ok := g.stepResult(g.gen.next(v))
	completed = true
	return ret, ok
}

func (g *generatorObject) next(v Value) Value {
	g.validate()
	if g.state == genStateCompleted {
		return g.val.runtime.createIterResultObject(_undefined, true)
	}
	completed := false
	defer func() { g.finishOnAbrupt(recover(), completed) }()
	if g.delegated != nil {
		res, done := g.tryCallDelegated(func() (Value, bool) {
			return g.callDelegated(g.delegated.next, v)
		})
		if !done {
			completed = true
			return res
		} else {
			v = res
		}
	}
	if g.state != genStateSuspendedYieldRes {
		v = nil
	}
	g.state = genStateExecuting
	ret := g.step(g.gen.next(v))
	completed = true
	return ret
}

func (g *generatorObject) clearSuspended() {
	g.delegated = nil
	g.gen.ctx = execCtx{}
	g.gen.returning = nil
}

func (g *generatorObject) throw(v Value) Value {
	g.validate()
	if g.state == genStateSuspendedStart {
		g.state = genStateCompleted
	}
	if g.state == genStateCompleted {
		g.clearSuspended()
		panic(v)
	}
	completed := false
	defer func() { g.finishOnAbrupt(recover(), completed) }()
	if d := g.delegated; d != nil {
		res, done := g.tryCallDelegated(func() (Value, bool) {
			method := toMethod(g.delegated.iterator.self.getStr("throw", nil))
			if method != nil {
				return g.callDelegated(method, v)
			}
			g.delegated = nil
			d.returnIter()
			panic(g.val.runtime.NewTypeError("The iterator does not provide a 'throw' method"))
		})
		if !done {
			completed = true
			return res
		}
		if g.state != genStateSuspendedYieldRes {
			res = nil
		}
		g.state = genStateExecuting
		ret := g.step(g.gen.next(res))
		completed = true
		return ret
	}
	g.state = genStateExecuting
	ret := g.step(g.gen.nextThrow(v))
	completed = true
	return ret
}

func (g *generatorObject) _return(v Value) Value {
	g.validate()
	if g.state == genStateSuspendedStart {
		g.state = genStateCompleted
	}

	if g.state == genStateCompleted {
		g.clearSuspended()
		return g.val.runtime.createIterResultObject(v, true)
	}

	completed := false
	defer func() { g.finishOnAbrupt(recover(), completed) }()

	if d := g.delegated; d != nil {
		res, done := g.tryCallDelegated(func() (Value, bool) {
			method := toMethod(g.delegated.iterator.self.getStr("return", nil))
			if method != nil {
				return g.callDelegated(method, v)
			}
			g.delegated = nil
			return v, true
		})
		if !done {
			completed = true
			return res
		} else {
			v = res
		}
	}

	g.state = genStateExecuting
	ret := g.step(g.gen.nextReturn(v))
	completed = true
	return ret
}

func (f *baseJsFuncObject) generatorCall(vmCall func(*vm, int), nArgs int) Value {
	o := &Object{runtime: f.val.runtime}

	genObj := &generatorObject{
		baseObject: baseObject{
			class:      classObject,
			val:        o,
			extensible: true,
		},
		hasYieldDelegate: f.prg.hasYieldDelegate,
	}
	o.self = genObj
	genObj.init(vmCall, nArgs)
	genObj.prototype = o.runtime.getPrototypeFromCtor(f.val, nil, o.runtime.getGeneratorPrototype())
	return o
}

func (f *baseJsFuncObject) generatorVmCall(vmCall func(*vm, int), nArgs int) {
	vm := f.val.runtime.vm
	vm.push(f.generatorCall(vmCall, nArgs))
	vm.pc++
}

func (f *generatorFuncObject) vmCall(_ *vm, nArgs int) {
	f.generatorVmCall(f.baseJsFuncObject.vmCall, nArgs)
}

func (f *generatorFuncObject) Call(call FunctionCall) Value {
	f.prepareForVmCall(call)
	return f.generatorCall(f.baseJsFuncObject.vmCall, len(call.Arguments))
}

func (f *generatorFuncObject) assertCallable() (func(FunctionCall) Value, bool) {
	return f.Call, true
}

func (f *generatorFuncObject) export(*objectExportCtx) interface{} {
	return f.Call
}

func (f *generatorFuncObject) assertConstructor() func(args []Value, newTarget *Object) *Object {
	return nil
}

func (f *generatorMethodFuncObject) vmCall(_ *vm, nArgs int) {
	f.generatorVmCall(f.methodFuncObject.vmCall, nArgs)
}

func (f *generatorMethodFuncObject) Call(call FunctionCall) Value {
	f.prepareForVmCall(call)
	return f.generatorCall(f.methodFuncObject.vmCall, len(call.Arguments))
}

func (f *generatorMethodFuncObject) assertCallable() (func(FunctionCall) Value, bool) {
	return f.Call, true
}

func (f *generatorMethodFuncObject) export(*objectExportCtx) interface{} {
	return f.Call
}
