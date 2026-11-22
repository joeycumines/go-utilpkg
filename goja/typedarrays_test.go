package goja

import (
	"bytes"
	stdhex "encoding/hex"
	"testing"
)

func TestUint16ArrayObject(t *testing.T) {
	vm := New()
	buf := vm._newArrayBuffer(vm.global.ArrayBufferPrototype, nil)
	buf.data = make([]byte, 16)
	if nativeEndian == littleEndian {
		buf.data[2] = 0xFE
		buf.data[3] = 0xCA
	} else {
		buf.data[2] = 0xCA
		buf.data[3] = 0xFE
	}
	a := vm.newUint16ArrayObject(buf, 1, 1, nil)
	v := a.getIdx(valueInt(0), nil)
	if v != valueInt(0xCAFE) {
		t.Fatalf("v: %v", v)
	}
}

func TestArrayBufferGoWrapper(t *testing.T) {
	vm := New()
	data := []byte{0xAA, 0xBB}
	buf := vm.NewArrayBuffer(data)
	vm.Set("buf", buf)
	_, err := vm.RunString(`
	var a = new Uint8Array(buf);
	if (a.length !== 2 || a[0] !== 0xAA || a[1] !== 0xBB) {
		throw new Error(a);
	}
	`)
	if err != nil {
		t.Fatal(err)
	}
	ret, err := vm.RunString(`
	var b = Uint8Array.of(0xCC, 0xDD);
	b.buffer;
	`)
	if err != nil {
		t.Fatal(err)
	}
	buf1 := ret.Export().(ArrayBuffer)
	data1 := buf1.Bytes()
	if len(data1) != 2 || data1[0] != 0xCC || data1[1] != 0xDD {
		t.Fatal(data1)
	}
	if buf1.Detached() {
		t.Fatal("buf1.Detached() returned true")
	}
	if !buf1.Detach() {
		t.Fatal("buf1.Detach() returned false")
	}
	if !buf1.Detached() {
		t.Fatal("buf1.Detached() returned false")
	}
	_, err = vm.RunString(`
	if (b[0] !== undefined) {
		throw new Error("b[0] !== undefined");
	}
	`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestTypedArrayIdx(t *testing.T) {
	const SCRIPT = `
	var a = new Uint8Array(1);

	// 32-bit integer overflow, should not panic on 32-bit architectures
	if (a[4294967297] !== undefined) {
		throw new Error("4294967297");
	}

	// Canonical non-integer
	a["Infinity"] = 8;
	if (a["Infinity"] !== undefined) {
		throw new Error("Infinity");
	}
	a["NaN"] = 1;
	if (a["NaN"] !== undefined) {
		throw new Error("NaN");
	}

	// Non-canonical integer
	a["00"] = "00";
	if (a["00"] !== "00") {
		throw new Error("00");
	}

	// Non-canonical non-integer
	a["1e-3"] = "1e-3";
	if (a["1e-3"] !== "1e-3") {
		throw new Error("1e-3");
	}
	if (a["0.001"] !== undefined) {
		throw new Error("0.001");
	}

	// Negative zero
	a["-0"] = 88;
	if (a["-0"] !== undefined) {
		throw new Error("-0");
	}

	if (a[0] !== 0) {
		throw new Error("0");
	}

	a["9007199254740992"] = 1;
	if (a["9007199254740992"] !== undefined) {
		throw new Error("9007199254740992");
	}
	a["-9007199254740992"] = 1;
	if (a["-9007199254740992"] !== undefined) {
		throw new Error("-9007199254740992");
	}

	// Safe integer overflow, not canonical (Number("9007199254740993") === 9007199254740992)
	a["9007199254740993"] = 1;
	if (a["9007199254740993"] !== 1) {
		throw new Error("9007199254740993");
	}
	a["-9007199254740993"] = 1;
	if (a["-9007199254740993"] !== 1) {
		throw new Error("-9007199254740993");
	}

	// Safe integer overflow, canonical Number("9007199254740994") == 9007199254740994
	a["9007199254740994"] = 1;
	if (a["9007199254740994"] !== undefined) {
		throw new Error("9007199254740994");
	}
	a["-9007199254740994"] = 1;
	if (a["-9007199254740994"] !== undefined) {
		throw new Error("-9007199254740994");
	}
	`

	testScript(SCRIPT, _undefined, t)
}

func TestTypedArraySetDetachedBuffer(t *testing.T) {
	const SCRIPT = `
	let sample = new Uint8Array([42]);
	$DETACHBUFFER(sample.buffer);
	sample[0] = 1;

	assert.sameValue(sample[0], undefined, 'sample[0] = 1 is undefined');
	sample['1.1'] = 1;
	assert.sameValue(sample['1.1'], undefined, 'sample[\'1.1\'] = 1 is undefined');
	sample['-0'] = 1;
	assert.sameValue(sample['-0'], undefined, 'sample[\'-0\'] = 1 is undefined');
	sample['-1'] = 1;
	assert.sameValue(sample['-1'], undefined, 'sample[\'-1\'] = 1 is undefined');
	sample['1'] = 1;
	assert.sameValue(sample['1'], undefined, 'sample[\'1\'] = 1 is undefined');
	sample['2'] = 1;
	assert.sameValue(sample['2'], undefined, 'sample[\'2\'] = 1 is undefined');	
	`
	vm := New()
	vm.Set("$DETACHBUFFER", func(buf *ArrayBuffer) {
		buf.Detach()
	})
	vm.testScriptWithTestLib(SCRIPT, _undefined, t)
}

func TestTypedArrayDefinePropDetachedBuffer(t *testing.T) {
	const SCRIPT = `
	var desc = {
	  value: 0,
	  configurable: false,
	  enumerable: true,
	  writable: true
	};
	
	var obj = {
	  valueOf: function() {
		throw new Error("valueOf() was called");
	  }
	};
	let sample = new Uint8Array(42);
	$DETACHBUFFER(sample.buffer);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "0", desc),
	false,
	'Reflect.defineProperty(sample, "0", {value: 0, configurable: false, enumerable: true, writable: true} ) must return false'
	);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "-1", desc),
	false,
	'Reflect.defineProperty(sample, "-1", {value: 0, configurable: false, enumerable: true, writable: true} ) must return false'
	);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "1.1", desc),
	false,
	'Reflect.defineProperty(sample, "1.1", {value: 0, configurable: false, enumerable: true, writable: true} ) must return false'
	);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "-0", desc),
	false,
	'Reflect.defineProperty(sample, "-0", {value: 0, configurable: false, enumerable: true, writable: true} ) must return false'
	);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "2", {
	  configurable: true,
	  enumerable: true,
	  writable: true,
	  value: obj
	}),
	false,
	'Reflect.defineProperty(sample, "2", {configurable: true, enumerable: true, writable: true, value: obj}) must return false'
	);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "3", {
	  configurable: false,
	  enumerable: false,
	  writable: true,
	  value: obj
	}),
	false,
	'Reflect.defineProperty(sample, "3", {configurable: false, enumerable: false, writable: true, value: obj}) must return false'
	);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "4", {
	  writable: false,
	  configurable: false,
	  enumerable: true,
	  value: obj
	}),
	false,
	'Reflect.defineProperty("new TA(42)", "4", {writable: false, configurable: false, enumerable: true, value: obj}) must return false'
	);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "42", desc),
	false,
	'Reflect.defineProperty(sample, "42", {value: 0, configurable: false, enumerable: true, writable: true} ) must return false'
	);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "43", desc),
	false,
	'Reflect.defineProperty(sample, "43", {value: 0, configurable: false, enumerable: true, writable: true} ) must return false'
	);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "5", {
	  get: function() {}
	}),
	false,
	'Reflect.defineProperty(sample, "5", {get: function() {}}) must return false'
	);
	
	assert.sameValue(
	Reflect.defineProperty(sample, "6", {
	  configurable: false,
	  enumerable: true,
	  writable: true
	}),
	false,
	'Reflect.defineProperty(sample, "6", {configurable: false, enumerable: true, writable: true}) must return false'
	);
	`
	vm := New()
	vm.Set("$DETACHBUFFER", func(buf *ArrayBuffer) {
		buf.Detach()
	})
	vm.testScriptWithTestLib(SCRIPT, _undefined, t)
}

func TestArrayBufferSliceDetachedZeroLen(t *testing.T) {
	const SCRIPT = `
	var b = new ArrayBuffer(8);
	$DETACHBUFFER(b);
	assert.throws(TypeError, function() {
		b.slice(0, 0);
	}, "slice(0,0) on a detached buffer must throw");
	`
	vm := New()
	vm.Set("$DETACHBUFFER", func(buf *ArrayBuffer) {
		buf.Detach()
	})
	vm.testScriptWithTestLib(SCRIPT, _undefined, t)
}

func TestArrayBufferSliceSameBufferSpeciesZeroLen(t *testing.T) {
	const SCRIPT = `
	var b = new ArrayBuffer(8);
	var species = function() { return b; };
	var ctor = function() {};
	ctor[Symbol.species] = species;
	Object.defineProperty(b, "constructor", {value: ctor});
	assert.throws(TypeError, function() {
		b.slice(0, 0);
	}, "slice(0,0) with a species returning the source buffer must throw");
	`
	testScriptWithTestLib(SCRIPT, _undefined, t)
}

func TestTypedArrayDefineProperty(t *testing.T) {
	const SCRIPT = `
	var a = new Uint8Array(1);

	assert.throws(TypeError, function() {
		Object.defineProperty(a, "1", {value: 1});
	});
	assert.sameValue(Reflect.defineProperty(a, "1", {value: 1}), false, "1");

	assert.throws(TypeError, function() {
		Object.defineProperty(a, "Infinity", {value: 8});
	});
	assert.sameValue(Reflect.defineProperty(a, "Infinity", {value: 8}), false, "Infinity");

	Object.defineProperty(a, "test", {value: "passed"});
	assert.sameValue(a.test, "passed", "string property");

	assert.throws(TypeError, function() {
		Object.defineProperty(a, "0", {value: 1, writable: false});
	}, "define non-writable");

	assert.throws(TypeError, function() {
		Object.defineProperty(a, "0", {get() { return 1; }});
	}, "define accessor");

	var sample = new Uint8Array([42, 42]);

	assert.sameValue(
	Reflect.defineProperty(sample, "0", {
	  value: 8,
	  configurable: true,
	  enumerable: true,
	  writable: true
	}),
	true
	);

	assert.sameValue(sample[0], 8, "property value was set");
	let descriptor0 = Object.getOwnPropertyDescriptor(sample, "0");
	assert.sameValue(descriptor0.value, 8);
	assert.sameValue(descriptor0.configurable, true, "configurable");
	assert.sameValue(descriptor0.enumerable, true);
	assert.sameValue(descriptor0.writable, true);
	`
	testScriptWithTestLib(SCRIPT, _undefined, t)
}

func TestTypedArrayGetInvalidIndex(t *testing.T) {
	const SCRIPT = `
	var TypedArray = Object.getPrototypeOf(Int8Array);
	var proto = TypedArray.prototype;
	Object.defineProperty(proto, "1", {
		get: function() {
			throw new Error("OrdinaryGet was called!");
		}
	});
	var a = new Uint8Array(1);
	assert.sameValue(a[1], undefined);
	assert.sameValue(a["1"], undefined);
	`
	testScriptWithTestLib(SCRIPT, _undefined, t)
}

func TestExportArrayBufferToBytes(t *testing.T) {
	vm := New()
	bb := []byte("test")
	ab := vm.NewArrayBuffer(bb)
	var b []byte
	err := vm.ExportTo(vm.ToValue(ab), &b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, bb) {
		t.Fatal("Not equal")
	}

	err = vm.ExportTo(vm.ToValue(123), &b)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestTypedArrayExport(t *testing.T) {
	vm := New()

	t.Run("uint8", func(t *testing.T) {
		v, err := vm.RunString("new Uint8Array([1, 2])")
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]uint8); ok {
			if len(a) != 2 || a[0] != 1 || a[1] != 2 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
		_, err = vm.RunString(`{
		let a = new Uint8Array([1, 2]);
		if (a[0] !== 1 || a[1] !== 2) {
			throw new Error(a);
		}
		}`)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("uint8-slice", func(t *testing.T) {
		v, err := vm.RunString(`{
			const buf = new Uint8Array([1, 2]).buffer;
			new Uint8Array(buf, 1, 1);
		}`)
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]uint8); ok {
			if len(a) != 1 || a[0] != 2 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
		_, err = vm.RunString(`{
		let a = new Uint8Array([1, 2]);
		if (a[0] !== 1 || a[1] !== 2) {
			throw new Error(a);
		}
		}`)
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("int8", func(t *testing.T) {
		v, err := vm.RunString("new Int8Array([1, -2])")
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]int8); ok {
			if len(a) != 2 || a[0] != 1 || a[1] != -2 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
	})

	t.Run("uint16", func(t *testing.T) {
		v, err := vm.RunString("new Uint16Array([1, 63000])")
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]uint16); ok {
			if len(a) != 2 || a[0] != 1 || a[1] != 63000 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
	})

	t.Run("int16", func(t *testing.T) {
		v, err := vm.RunString("new Int16Array([1, -31000])")
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]int16); ok {
			if len(a) != 2 || a[0] != 1 || a[1] != -31000 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
	})

	t.Run("uint32", func(t *testing.T) {
		v, err := vm.RunString("new Uint32Array([1, 123456])")
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]uint32); ok {
			if len(a) != 2 || a[0] != 1 || a[1] != 123456 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
	})

	t.Run("int32", func(t *testing.T) {
		v, err := vm.RunString("new Int32Array([1, -123456])")
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]int32); ok {
			if len(a) != 2 || a[0] != 1 || a[1] != -123456 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
	})

	t.Run("float32", func(t *testing.T) {
		v, err := vm.RunString("new Float32Array([1, -1.23456])")
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]float32); ok {
			if len(a) != 2 || a[0] != 1 || a[1] != -1.23456 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
	})

	t.Run("float64", func(t *testing.T) {
		v, err := vm.RunString("new Float64Array([1, -1.23456789])")
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]float64); ok {
			if len(a) != 2 || a[0] != 1 || a[1] != -1.23456789 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
	})

	t.Run("bigint64", func(t *testing.T) {
		v, err := vm.RunString("new BigInt64Array([18446744073709551617n, 2n])")
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]int64); ok {
			if len(a) != 2 || a[0] != 1 || a[1] != 2 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
	})

	t.Run("biguint64", func(t *testing.T) {
		v, err := vm.RunString("new BigUint64Array([18446744073709551617n, 2n])")
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := v.Export().([]uint64); ok {
			if len(a) != 2 || a[0] != 1 || a[1] != 2 {
				t.Fatal(a)
			}
		} else {
			t.Fatal("Wrong export type")
		}
	})

}

func TestUint8ArrayFromHex(t *testing.T) {
	vm := New()

	// valid-hex string
	retH, err := vm.RunString(`
	Uint8Array.fromHex("0123456789ABcdEf");
	`)
	if err != nil {
		t.Fatal(err)
	}
	bufStr := stdhex.EncodeToString(retH.Export().([]byte)) // means Uint8Array
	if bufStr != "0123456789abcdef" {
		t.Fatal(bufStr)
	}

	data := []byte{0xAA, 0xBB}
	buf := vm.NewArrayBuffer(data)
	vm.Set("buf", buf)
	_, err = vm.RunString(`
	var a = new Uint8Array(buf);
	var b = Uint8Array.fromHex("AaBb");

	if (a.length !== 2 || b.length !== 2) {
		throw new Error(b);
	}
	for (let i = 0; i < a.length; i++) {
		if (a[i] !== b[i]) {
		throw new Error(b);
		}
	}
	`)
	if err != nil {
		t.Fatal(err)
	}

	ret, err := vm.RunString(`
	var b = Uint8Array.fromHex("ccDD");
	b.buffer;
	`)
	if err != nil {
		t.Fatal(err)
	}
	buf1 := ret.Export().(ArrayBuffer)
	data1 := buf1.Bytes()
	if len(data1) != 2 || data1[0] != 0xCC || data1[1] != 0xDD {
		t.Fatal(data1)
	}
	if buf1.Detached() {
		t.Fatal("buf1.Detached() returned true")
	}
	if !buf1.Detach() {
		t.Fatal("buf1.Detach() returned false")
	}
	if !buf1.Detached() {
		t.Fatal("buf1.Detached() returned false")
	}
	_, err = vm.RunString(`
	if (b[0] !== undefined) {
		throw new Error("b[0] !== undefined");
	}
	`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestUint8ArrayToHex(t *testing.T) {
	vm := New()

	// valid-hex string
	retH, err := vm.RunString(`
	var arr = Uint8Array.fromHex("0123456789ABcdEf");
	arr.toHex();
	`)
	if err != nil {
		t.Fatal(err)
	}
	bufStr := retH.Export().(string) // means Hex string
	if bufStr != "0123456789abcdef" {
		t.Fatal(bufStr)
	}
}

func TestUint8ArraySetFromHex(t *testing.T) {
	vm := New()

	// valid-hex string
	retH, err := vm.RunString(`
	var arr = Uint8Array.fromHex("0123456789ABcdEf");
	arr.setFromHex("0123456789ABcdEf");
	arr.toHex();
	`)
	if err != nil {
		t.Fatal(err)
	}
	bufStr := retH.Export().(string) // means Hex string
	if bufStr != "0123456789abcdef" {
		t.Fatal(bufStr)
	}

	// length[Uint8Array] < length(setFromHex)
	retH, err = vm.RunString(`
	var arr = Uint8Array.fromHex("01234567");
	arr.setFromHex("0123456789ABcdEf");
	arr.toHex();
	`)
	if err != nil {
		t.Fatal(err)
	}
	bufStr2 := retH.Export().(string) // means Hex string
	if bufStr2 != "01234567" {
		t.Fatal(bufStr2)
	}

	// length[Uint8Array] > length(setFromHex)
	retH, err = vm.RunString(`
	var arr = Uint8Array.fromHex("0123456789ABcdEf");
	arr.setFromHex("AABBCCDD");
	arr.toHex();
	`)
	if err != nil {
		t.Fatal(err)
	}
	bufStr3 := retH.Export().(string) // means Hex string
	if bufStr3 != "aabbccdd89abcdef" {
		t.Fatal(bufStr3)
	}

	// length[Uint8Array] > length(setFromHex)
	retH, err = vm.RunString(`
	var arr = new Uint8Array(5);
	arr.setFromHex("AABBCCDD");
	arr.toHex();
	`)
	if err != nil {
		t.Fatal(err)
	}
	bufStr4 := retH.Export().(string) // means Hex string
	if bufStr4 != "aabbccdd00" {
		t.Fatal(bufStr4)
	}

	// offset length[Uint8Array] > length(setFromHex)
	retH, err = vm.RunString(`
	var arr = new Uint8Array(8);
	arr.subarray(3).setFromHex("cafed00d");
	arr.toHex();
	`)
	if err != nil {
		t.Fatal(err)
	}
	bufStr5 := retH.Export().(string) // means Hex string
	if bufStr5 != "000000cafed00d00" {
		t.Fatal(bufStr5)
	}

	// offset + length[Uint8Array] < length(setFromHex)
	retH, err = vm.RunString(`
	var arr = new Uint8Array(5);
	arr.subarray(3).setFromHex("cafed00d");
	arr.toHex();
	`)
	if err != nil {
		t.Fatal(err)
	}
	bufStr6 := retH.Export().(string) // means Hex string
	if bufStr6 != "000000cafe" {
		t.Fatal(bufStr6)
	}

	t.Run("read", func(t *testing.T) {
		ret, err := vm.RunString(`
		var arr = new Uint8Array(8);
		arr.setFromHex("cafed00d").read;
		`)
		if err != nil {
			t.Fatal(err)
		}
		read := ret.Export().(int64)
		if read != 8 {
			t.Fatal(read)
		}
	})
	t.Run("written", func(t *testing.T) {
		ret, err := vm.RunString(`
		var arr = new Uint8Array(8);
		arr.setFromHex("cafed00d").written;
		`)
		if err != nil {
			t.Fatal(err)
		}
		written := ret.Export().(int64)
		if written != 4 {
			t.Fatal(written)
		}
	})
}

func TestInvalidUint8ArrayFromHex(t *testing.T) {
	vm := New()

	t.Run("non-hex-character", func(t *testing.T) {
		_, err := vm.RunString(`
		var arr = Uint8Array.fromHex("01234567");
		arr.setFromHex("aabZ"); // Invalid hex character
		`)
		if err == nil {
			t.Fatal("Expected error but got none")
		}
	})

	t.Run("odd-length", func(t *testing.T) {
		_, err := vm.RunString(`
		var arr = Uint8Array.fromHex("01234567");
		arr.setFromHex("aab"); // Odd length hex character
		`)
		if err == nil {
			t.Fatal("Expected error but got none")
		}
	})

	t.Run("contain-whitespace", func(t *testing.T) {
		_, err := vm.RunString(`
		var arr = Uint8Array.fromHex("01234567");
		arr.setFromHex("aa  bb"); // Not contain whitespace
		`)
		if err == nil {
			t.Fatal("Expected error but got none")
		}
	})
}

func TestInvalidUint8ArraySetFromHex(t *testing.T) {
	vm := New()

	t.Run("non-hex-character", func(t *testing.T) {
		_, err := vm.RunString(`
		var b = Uint8Array.fromHex("aabZ"); // Invalid hex character
		`)
		if err == nil {
			t.Fatal("Expected error but got none")
		}
	})

	t.Run("odd-length", func(t *testing.T) {
		_, err := vm.RunString(`
		var b = Uint8Array.fromHex("aab"); // Odd length hex character
		`)
		if err == nil {
			t.Fatal("Expected error but got none")
		}
	})

	t.Run("contain-whitespace", func(t *testing.T) {
		_, err := vm.RunString(`
		var b = Uint8Array.fromHex("aa  bb"); // Not contain whitespace
		`)
		if err == nil {
			t.Fatal("Expected error but got none")
		}
	})
}

func TestFromHexWithoutUint8Array(t *testing.T) {
	vm := New()
	t.Run("int8", func(t *testing.T) {
		_, err := vm.RunString(`Int8Array.fromHex("aabb");`)
		if err == nil {
			t.Fatal("Int8Array must not have fromHex method")
		}
	})
	t.Run("uint16", func(t *testing.T) {
		_, err := vm.RunString(`Uint16Array.fromHex("aabb");`)
		if err == nil {
			t.Fatal("Uint16Array must not have fromHex method")
		}
	})
}

func TestSetFromHexWithoutUint8Array(t *testing.T) {
	vm := New()
	t.Run("int8", func(t *testing.T) {
		_, err := vm.RunString(`
		var int8Array = new Int8Array(8);;
		int8Array.setFromHex("cafed00d");
		`)
		if err == nil {
			t.Fatal("Int8Array must not have setFromHex method")
		}
	})
	t.Run("uint16", func(t *testing.T) {
		_, err := vm.RunString(`
		var uint16Array = new Uint16Array(16);;
		uint16Array.setFromHex("cafed00dcafed00d");
		`)
		if err == nil {
			t.Fatal("Uint16Array must not have setFromHex method")
		}
	})
}

func TestToFromHexWithoutUint8Array(t *testing.T) {
	vm := New()
	t.Run("int8", func(t *testing.T) {
		_, err := vm.RunString(`
		var int8Array = new Int8Array(8);;
		int8Array.toHex();
		`)
		if err == nil {
			t.Fatal("Int8Array must not have toHex method")
		}
	})
	t.Run("uint16", func(t *testing.T) {
		_, err := vm.RunString(`
		var uint16Array = new Uint16Array(16);;
		uint16Array.toHex();
		`)
		if err == nil {
			t.Fatal("Uint16Array must not have toHex method")
		}
	})
}

func TestTypedArraySetOffsetBeforeSourceCoercion(t *testing.T) {
	for _, source := range []string{"null", "undefined"} {
		for _, result := range []string{"0", "-1", "throw", "primitive"} {
			t.Run(source+"/"+result, func(t *testing.T) {
				body := "return " + result + ";"
				want := "TypeError"
				switch result {
				case "-1":
					want = "RangeError"
				case "throw":
					body = "throw marker;"
					want = "marker"
				case "primitive":
					body = "return {};"
				}
				script := `
				let calls = 0;
				const marker = new Error("offset");
				const target = new Uint8Array([7, 8]);
				const offset = {valueOf() { calls++; ` + body + ` }};
				let caught;
				try { target.set(` + source + `, offset); } catch (e) { caught = e; }
				assert.sameValue(calls, 1, "coerce offset exactly once before rejecting source");
				` + func() string {
					if want == "marker" {
						return `assert.sameValue(caught, marker, "preserve thrown offset value");`
					}
					return `assert.sameValue(caught.constructor, ` + want + `);`
				}() + `
				assert.sameValue(target.join(","), "7,8", "do not change target on failure");
				`
				testScriptWithTestLib(script, _undefined, t)
			})
		}
	}
}

func TestTypedArraySetOffsetOrderControls(t *testing.T) {
	const SCRIPT = `
	const target = new Uint8Array([7, 8, 9]);
	let log = [];
	const source = {
		get length() { log.push("length"); return 1; },
		get 0() { log.push("element"); return 42; }
	};
	assert.sameValue(target.set(source, {valueOf() { log.push("offset"); return 1; }}), undefined);
	assert.sameValue(log.join(","), "offset,length,element");
	assert.sameValue(target.join(","), "7,42,9");
	log = [];
	assert.throws(RangeError, () => target.set(source, {valueOf() { log.push("offset"); return -1; }}));
	assert.sameValue(log.join(","), "offset", "negative offset must not read source");
	log = [];
	assert.throws(TypeError, () => Uint8Array.prototype.set.call({}, source, {valueOf() { log.push("offset"); return 0; }}));
	assert.sameValue(log.length, 0, "reject incompatible receiver before offset");
	assert.sameValue(target.set("12", 0), undefined);
	assert.sameValue(target.join(","), "1,2,9", "primitive string source still works");
	assert.sameValue(target.set(3, 0), undefined);
	assert.sameValue(target.join(","), "1,2,9", "primitive number is an empty source");
	assert.throws(TypeError, () => target.set(null));
	assert.throws(TypeError, () => target.set(undefined));
	`
	testScriptWithTestLib(SCRIPT, _undefined, t)
}

func TestTypedArraySetOffsetDetachmentOrder(t *testing.T) {
	const SCRIPT = `
	for (const source of [null, undefined, {}]) {
		const target = new Uint8Array([7]);
		let calls = 0;
		assert.throws(TypeError, () => target.set(source, {valueOf() {
			calls++;
			$DETACHBUFFER(target.buffer);
			return 0;
		}}));
		assert.sameValue(calls, 1, "offset runs before source rejection and target revalidation");
		assert.sameValue(target.buffer.byteLength, 0, "offset side effect occurred");
	}
	const detached = new Uint8Array(1);
	$DETACHBUFFER(detached.buffer);
	let calls = 0;
	assert.throws(RangeError, () => detached.set(null, {valueOf() { calls++; return -1; }}));
	assert.sameValue(calls, 1, "negative offset precedes detached target and null source");
	let log = [];
	assert.throws(TypeError, () => detached.set({get length() { log.push("length"); return 0; }}, 0));
	assert.sameValue(log.length, 0, "detached target must not read source length");
	`
	vm := New()
	if err := vm.Set("$DETACHBUFFER", func(buf *ArrayBuffer) { buf.Detach() }); err != nil {
		t.Fatal(err)
	}
	vm.testScriptWithTestLib(SCRIPT, _undefined, t)
}

func TestTypedArraySetConvertsAfterGetterDetaches(t *testing.T) {
	for _, ctor := range []string{"Int8Array", "Uint8Array", "Uint8ClampedArray", "Int16Array", "Uint16Array", "Int32Array", "Uint32Array", "Float32Array", "Float64Array", "BigInt64Array", "BigUint64Array"} {
		t.Run(ctor, func(t *testing.T) {
			script := `
			const C = ` + ctor + `;
			const target = new C(1);
			const marker = new Error("element conversion");
			let log = [];
			const source = {length: 1, get 0() {
				log.push("get");
				$DETACHBUFFER(target.buffer);
				return {valueOf() { log.push("convert"); throw marker; }};
			}};
			let caught;
			try { target.set(source); } catch(e) { caught = e; }
			assert.sameValue(caught, marker, "propagate element conversion even after detachment");
			assert.sameValue(log.join(","), "get,convert");
			assert.sameValue(target.buffer.byteLength, 0);
			`
			vm := New()
			vm.Set("$DETACHBUFFER", func(buf *ArrayBuffer) { buf.Detach() })
			vm.testScriptWithTestLib(script, _undefined, t)
		})
	}
}

func TestTypedArraySetContinuesConversionsAfterDetachment(t *testing.T) {
	for _, ctor := range []string{"Uint8Array", "Float64Array", "BigInt64Array", "BigUint64Array"} {
		t.Run(ctor, func(t *testing.T) {
			script := `
			const C = ` + ctor + `;
			const big = C === BigInt64Array || C === BigUint64Array;
			const target = new C(2);
			let log = [];
			const source = {length: 2,
				get 0() { log.push("get0"); return {valueOf() {
					log.push("convert0"); $DETACHBUFFER(target.buffer); return big ? 1n : 1;
				}}; },
				get 1() { log.push("get1"); return {valueOf() {
					log.push("convert1"); return big ? 2n : 2;
				}}; }
			};
			assert.sameValue(target.set(source), undefined);
			assert.sameValue(log.join(","), "get0,convert0,get1,convert1");
			assert.sameValue(target.buffer.byteLength, 0);
			`
			vm := New()
			vm.Set("$DETACHBUFFER", func(buf *ArrayBuffer) { buf.Detach() })
			vm.testScriptWithTestLib(script, _undefined, t)
		})
	}
}

func TestTypedArraySetDetachedPrimitiveConversion(t *testing.T) {
	for _, ctor := range []string{"Uint8Array", "Float64Array", "BigInt64Array", "BigUint64Array"} {
		t.Run(ctor, func(t *testing.T) {
			script := `
			const C = ` + ctor + `;
			const big = C === BigInt64Array || C === BigUint64Array;
			for (const value of [Symbol("not numeric"), big ? undefined : 1n]) {
				const target = new C(1);
				let calls = 0;
				const source = {length: 1, get 0() {
					calls++; $DETACHBUFFER(target.buffer); return value;
				}};
				assert.throws(TypeError, () => target.set(source));
				assert.sameValue(calls, 1);
			}
			// A convertible scalar must remain a successful no-op after detachment.
			const target = new C(1);
			assert.sameValue(target.set({length:1, get 0() {
				$DETACHBUFFER(target.buffer); return big ? 1n : 1;
			}}), undefined);
			assert.sameValue(target.length, 0);
			`
			vm := New()
			vm.Set("$DETACHBUFFER", func(buf *ArrayBuffer) { buf.Detach() })
			vm.testScriptWithTestLib(script, _undefined, t)
		})
	}
}

func TestTypedArraySetDoesNotWriteTransferredBuffer(t *testing.T) {
	const SCRIPT = `
	for (const C of [Uint8Array, Float64Array, BigInt64Array, BigUint64Array]) {
		const big = C === BigInt64Array || C === BigUint64Array;
		const initial = big ? [7n, 8n, 9n, 10n] : [7, 8, 9, 10];
		const original = new C(initial);
		const target = original.subarray(1, 3);
		let moved, calls = 0;
		const value = {valueOf() {
			calls++;
			moved = target.buffer.transfer();
			return big ? 42n : 42;
		}};
		assert.sameValue(target.set([value]), undefined);
		assert.sameValue(calls, 1);
		assert.sameValue(target.length, 0);
		assert.sameValue(new C(moved).join(","), initial.join(","),
			"must not write to transferred bytes after element conversion detaches the target");
	}
	`
	testScriptWithTestLib(SCRIPT, _undefined, t)
}
