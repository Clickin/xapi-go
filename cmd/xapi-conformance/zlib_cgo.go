//go:build cgo

package main

/*
#cgo LDFLAGS: -lz
#include <stdlib.h>
#include <zlib.h>
*/
import "C"

import (
	"fmt"

	conformancecodec "github.com/Clickin/xapi-go/internal/conformance/codec"
)

// deflateZlib compresses with the system zlib, as the Java drivers do through
// java.util.zip, so zlib vectors can be compared byte for byte. Only this
// adapter links zlib: the library itself is pure Go.
func deflateZlib(b []byte) ([]byte, error) {
	input := C.CBytes(b)
	defer C.free(input)

	bound := C.compressBound(C.uLong(len(b)))
	output := C.malloc(C.size_t(bound))
	if output == nil {
		return nil, fmt.Errorf("zlib output allocation failed")
	}
	defer C.free(output)

	outputLen := bound
	result := C.compress2(
		(*C.Bytef)(output),
		&outputLen,
		(*C.Bytef)(input),
		C.uLong(len(b)),
		C.Z_DEFAULT_COMPRESSION,
	)
	if result != C.Z_OK {
		return nil, fmt.Errorf("zlib compression failed: %d", int(result))
	}

	compressed := C.GoBytes(output, C.int(outputLen))
	return append([]byte(conformancecodec.ZlibSignature), compressed...), nil
}
