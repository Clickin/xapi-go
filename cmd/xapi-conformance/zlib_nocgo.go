//go:build !cgo

package main

import (
	"bytes"
	"compress/zlib"

	conformancecodec "github.com/Clickin/xapi-go/internal/conformance/codec"
)

// deflateZlib without cgo uses compress/zlib: the FF AD signature followed by
// a zlib stream at the default level. The stream decodes the same, but its
// bytes can differ from the system zlib's, so wire-exact zlib vectors need
// the cgo build.
func deflateZlib(b []byte) ([]byte, error) {
	var out bytes.Buffer
	out.WriteString(conformancecodec.ZlibSignature)
	writer := zlib.NewWriter(&out)
	if _, err := writer.Write(b); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
