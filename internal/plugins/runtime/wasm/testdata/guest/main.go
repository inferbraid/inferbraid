//go:build tinygo

// TinyGo WASM guest implementing inferbraid.wasm.v1 for L2 Score fixtures.
package main

import (
	"encoding/binary"
	"encoding/json"
	"unsafe"
)

var heap = make([]byte, 1<<20)
var heapOff int

//export alloc
func alloc(size uint32) uint32 {
	if int(size) > len(heap)-heapOff {
		return 0
	}
	ptr := heapOff
	heapOff += int(size)
	return uint32(ptr)
}

//export free
func free(ptr, size uint32) {
	_ = ptr
	_ = size
}

//export describe
func describe(outPtrPtr, outLenPtr uint32) int32 {
	body := []byte(`{"abi":"inferbraid.wasm.v1","name":"fixture-score","version":"v1","stages":["Score"]}`)
	return writeOut(outPtrPtr, outLenPtr, body)
}

//export init
func initFn(cfgPtr, cfgLen, outPtrPtr, outLenPtr uint32) int32 {
	_ = cfgPtr
	_ = cfgLen
	return writeOut(outPtrPtr, outLenPtr, []byte(`{"ok":true}`))
}

//export invoke
func invoke(stageID, inPtr, inLen, outPtrPtr, outLenPtr uint32) int32 {
	if stageID != 5 { // StageIDScore
		return 1
	}
	in := read(inPtr, inLen)
	if len(in) < 8 || string(in[:4]) != "IBPB" {
		return 2
	}
	n := binary.LittleEndian.Uint32(in[4:8])
	payload := in[8 : 8+n]
	var req struct {
		Candidates []struct {
			ID string `json:"id"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return 1
	}
	type score struct {
		CandidateID string  `json:"candidateId"`
		Score       float64 `json:"score"`
	}
	scores := make([]score, 0, len(req.Candidates))
	for i, c := range req.Candidates {
		scores = append(scores, score{CandidateID: c.ID, Score: 1.0 / float64(i+1)})
	}
	body, _ := json.Marshal(map[string]any{"scores": scores})
	framed := make([]byte, 8+len(body))
	copy(framed[:4], []byte("IBPB"))
	binary.LittleEndian.PutUint32(framed[4:8], uint32(len(body)))
	copy(framed[8:], body)
	return writeOut(outPtrPtr, outLenPtr, framed)
}

func writeOut(outPtrPtr, outLenPtr uint32, body []byte) int32 {
	ptr := alloc(uint32(len(body)))
	if ptr == 0 && len(body) > 0 {
		return 2
	}
	dst := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), len(body))
	copy(dst, body)
	binary.LittleEndian.PutUint32(unsafe.Slice((*byte)(unsafe.Pointer(uintptr(outPtrPtr))), 4), ptr)
	binary.LittleEndian.PutUint32(unsafe.Slice((*byte)(unsafe.Pointer(uintptr(outLenPtr))), 4), uint32(len(body)))
	return 0
}

func read(ptr, length uint32) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), int(length))
}

func main() {}
