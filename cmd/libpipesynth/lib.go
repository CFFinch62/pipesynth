// Command libpipesynth is the C library; see pipesynth.h.
package main

/*
#include <stdlib.h>
#include "pipesynth.h"
*/
import "C"

import (
	"fmt"
	"unsafe"

	"pipesynth/internal/runner"
)

func main() {}

//export psGoRunFile
func psGoRunFile(pipeline, input, output *C.char, res *C.ps_result_t) {
	defer recovered(res)
	p, err := runner.Open(C.GoString(pipeline))
	if err != nil {
		report(res, runner.Result{ExitCode: runner.NotRun, Err: err})
		return
	}
	defer p.Close()
	report(res, p.Files(C.GoString(input), C.GoString(output))) // GoString(NULL) is ""
}

//export psGoRunBuffer
func psGoRunBuffer(pipeline *C.char, in *C.uint8_t, n C.size_t, out **C.uint8_t, res *C.ps_result_t) {
	defer recovered(res)
	p, err := runner.Open(C.GoString(pipeline))
	if err != nil {
		report(res, runner.Result{ExitCode: runner.NotRun, Err: err})
		return
	}
	defer p.Close()
	data, r := p.Buffer(unsafe.Slice((*byte)(in), int(n)))
	if r.Err == nil {
		buf := C.malloc(C.size_t(len(data) + 1)) // cgo aborts if memory runs out
		dst := unsafe.Slice((*byte)(buf), len(data)+1)
		copy(dst, data)
		dst[len(data)] = 0
		*out = (*C.uint8_t)(buf)
	}
	report(res, r)
}

func report(res *C.ps_result_t, r runner.Result) {
	res.exit_code = C.int(r.ExitCode)
	res.bytes_in = C.size_t(r.BytesIn)
	res.bytes_out = C.size_t(r.BytesOut)
	res.elapsed_ms = C.double(r.Elapsed.Seconds() * 1000)
	if r.Err != nil {
		res.error_msg = C.CString(r.Err.Error())
	}
}

// recovered keeps a bug here from taking down the host program.
func recovered(res *C.ps_result_t) {
	if e := recover(); e != nil {
		report(res, runner.Result{ExitCode: runner.NotRun, Err: fmt.Errorf("internal error: %v", e)})
	}
}
