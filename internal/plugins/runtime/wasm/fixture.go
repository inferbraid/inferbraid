//nolint:gosec // Fixture WASM encoder uses bounded i32 offsets.
package wasmcarrier

import "encoding/binary"

// FixtureModule returns a hand-assembled inferbraid.wasm.v1 module used by
// tests and examples when TinyGo is unavailable. Behavior:
//
//	alloc(n) -> bump pointer
//	free(ptr,n) -> nop
//	describe/init/invoke -> write a fixed OK payload via out ptr/len slots
func FixtureModule() []byte {
	return fixtureModuleWASM()
}

func fixtureModuleWASM() []byte {
	describeMsg := []byte(`{"abi":"inferbraid.wasm.v1","name":"fixture","version":"v1","stages":["Score"]}`)
	initMsg := []byte(`{"ok":true}`)
	invokeBody := []byte(`{"scores":[]}`)
	invokeMsg := make([]byte, 8+len(invokeBody))
	copy(invokeMsg[0:4], "IBPB")
	binary.LittleEndian.PutUint32(invokeMsg[4:8], uint32(len(invokeBody))) //nolint:gosec // fixture payload is tiny
	copy(invokeMsg[8:], invokeBody)
	return mustBuildFixtureWASM(describeMsg, initMsg, invokeMsg)
}

func mustBuildFixtureWASM(describeMsg, initMsg, invokeMsg []byte) []byte {
	return buildFixtureWASM(describeMsg, initMsg, invokeMsg)
}

func buildFixtureWASM(describeMsg, initMsg, invokeMsg []byte) []byte {
	const dataBase = 64
	descOff := dataBase
	initOff := descOff + len(describeMsg)
	invOff := initOff + len(initMsg)

	w := &wasmWriter{}
	w.raw([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00})
	{
		payload := &wasmWriter{}
		payload.u32(5)
		payload.raw([]byte{0x60, 0x01, 0x7f, 0x01, 0x7f})
		payload.raw([]byte{0x60, 0x02, 0x7f, 0x7f, 0x00})
		payload.raw([]byte{0x60, 0x02, 0x7f, 0x7f, 0x01, 0x7f})
		payload.raw([]byte{0x60, 0x04, 0x7f, 0x7f, 0x7f, 0x7f, 0x01, 0x7f})
		payload.raw([]byte{0x60, 0x05, 0x7f, 0x7f, 0x7f, 0x7f, 0x7f, 0x01, 0x7f})
		w.section(1, payload.bytes())
	}
	{
		payload := &wasmWriter{}
		payload.u32(5)
		for i := range 5 {
			payload.u32(uint32(i)) //nolint:gosec // tiny constant range
		}
		w.section(3, payload.bytes())
	}
	{
		payload := &wasmWriter{}
		payload.u32(1)
		payload.byte(0x00)
		payload.u32(2)
		w.section(5, payload.bytes())
	}
	{
		payload := &wasmWriter{}
		payload.u32(1)
		payload.byte(0x7f)
		payload.byte(0x01)
		payload.byte(0x41)
		payload.i32(int32(invOff + len(invokeMsg) + 64)) //nolint:gosec // fixture offsets fit i32
		payload.byte(0x0b)
		w.section(6, payload.bytes())
	}
	{
		payload := &wasmWriter{}
		payload.u32(6)
		writeExport(payload, "memory", 0x02, 0)
		writeExport(payload, "alloc", 0x00, 0)
		writeExport(payload, "free", 0x00, 1)
		writeExport(payload, "describe", 0x00, 2)
		writeExport(payload, "init", 0x00, 3)
		writeExport(payload, "invoke", 0x00, 4)
		w.section(7, payload.bytes())
	}
	{
		payload := &wasmWriter{}
		payload.u32(5)
		payload.raw(encodeAlloc())
		payload.raw(encodeFree())
		payload.raw(encodeCopyOut(uint32(descOff), uint32(len(describeMsg))))
		payload.raw(encodeCopyOutIgnoreIn(uint32(initOff), uint32(len(initMsg))))
		payload.raw(encodeCopyOutIgnoreIn5(uint32(invOff), uint32(len(invokeMsg))))
		w.section(10, payload.bytes())
	}
	{
		payload := &wasmWriter{}
		payload.u32(1)
		payload.u32(0)
		payload.byte(0x41)
		payload.i32(dataBase)
		payload.byte(0x0b)
		data := append(append(append([]byte{}, describeMsg...), initMsg...), invokeMsg...)
		payload.u32(uint32(len(data)))
		payload.raw(data)
		w.section(11, payload.bytes())
	}
	return w.bytes()
}

func writeExport(w *wasmWriter, name string, kind byte, idx uint32) {
	w.u32(uint32(len(name)))
	w.raw([]byte(name))
	w.byte(kind)
	w.u32(idx)
}

func encodeAlloc() []byte {
	code := []byte{
		0x01, 0x01, 0x7f, // 1 local i32
		0x23, 0x00, // global.get 0
		0x21, 0x01, // local.set 1
		0x23, 0x00, // global.get 0
		0x20, 0x00, // local.get 0
		0x6a,       // i32.add
		0x24, 0x00, // global.set 0
		0x20, 0x01, // local.get 1
		0x0b,
	}
	out := &wasmWriter{}
	out.u32(uint32(len(code)))
	out.raw(code)
	return out.bytes()
}

func encodeFree() []byte {
	code := []byte{0x00, 0x0b}
	out := &wasmWriter{}
	out.u32(uint32(len(code)))
	out.raw(code)
	return out.bytes()
}

func encodeCopyOut(src, length uint32) []byte {
	body := &wasmWriter{}
	body.u32(0)
	body.byte(0x20)
	body.u32(0)
	body.byte(0x41)
	body.i32(int32(src))
	body.byte(0x36)
	body.byte(0x02)
	body.byte(0x00)
	body.byte(0x20)
	body.u32(1)
	body.byte(0x41)
	body.i32(int32(length))
	body.byte(0x36)
	body.byte(0x02)
	body.byte(0x00)
	body.byte(0x41)
	body.i32(0)
	body.byte(0x0b)
	raw := body.bytes()
	out := &wasmWriter{}
	out.u32(uint32(len(raw)))
	out.raw(raw)
	return out.bytes()
}

func encodeCopyOutIgnoreIn(src, length uint32) []byte {
	body := &wasmWriter{}
	body.u32(0)
	body.byte(0x20)
	body.u32(2)
	body.byte(0x41)
	body.i32(int32(src))
	body.byte(0x36)
	body.byte(0x02)
	body.byte(0x00)
	body.byte(0x20)
	body.u32(3)
	body.byte(0x41)
	body.i32(int32(length))
	body.byte(0x36)
	body.byte(0x02)
	body.byte(0x00)
	body.byte(0x41)
	body.i32(0)
	body.byte(0x0b)
	raw := body.bytes()
	out := &wasmWriter{}
	out.u32(uint32(len(raw)))
	out.raw(raw)
	return out.bytes()
}

func encodeCopyOutIgnoreIn5(src, length uint32) []byte {
	body := &wasmWriter{}
	body.u32(0)
	body.byte(0x20)
	body.u32(3)
	body.byte(0x41)
	body.i32(int32(src))
	body.byte(0x36)
	body.byte(0x02)
	body.byte(0x00)
	body.byte(0x20)
	body.u32(4)
	body.byte(0x41)
	body.i32(int32(length))
	body.byte(0x36)
	body.byte(0x02)
	body.byte(0x00)
	body.byte(0x41)
	body.i32(0)
	body.byte(0x0b)
	raw := body.bytes()
	out := &wasmWriter{}
	out.u32(uint32(len(raw)))
	out.raw(raw)
	return out.bytes()
}

type wasmWriter struct{ buf []byte }

func (w *wasmWriter) bytes() []byte { return append([]byte(nil), w.buf...) }
func (w *wasmWriter) byte(b byte)   { w.buf = append(w.buf, b) }
func (w *wasmWriter) raw(b []byte)  { w.buf = append(w.buf, b...) }
func (w *wasmWriter) u32(v uint32) {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		w.buf = append(w.buf, b)
		if v == 0 {
			break
		}
	}
}
func (w *wasmWriter) i32(v int32) {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		more := (v != 0 && v != -1) || ((v == 0) && (b&0x40) != 0) || ((v == -1) && (b&0x40) == 0)
		if more {
			b |= 0x80
			w.buf = append(w.buf, b)
			continue
		}
		w.buf = append(w.buf, b)
		break
	}
}
func (w *wasmWriter) section(id byte, payload []byte) {
	w.byte(id)
	w.u32(uint32(len(payload)))
	w.raw(payload)
}
