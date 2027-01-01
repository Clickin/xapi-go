package xapi

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"math/bits"
	"strings"
)

// BlobSource lets callers encode a large BLOB without first copying it into a
// second byte slice. Open must return a fresh reader for each encode.
type BlobSource interface {
	Open() (io.ReadCloser, error)
	Size() int64
}

type blobAccumulator struct {
	pending         []byte
	data            []byte
	max             int64
	allowWhitespace bool
	padded          bool
}

func decodeBlobString(s string, max int64, allowWhitespace bool) ([]byte, error) {
	var err error
	s, err = normalizeBase64(s, allowWhitespace)
	if err != nil {
		return nil, err
	}
	// DecodedLen includes up to two bytes of padding.
	if int64(base64.StdEncoding.DecodedLen(len(s)))-2 > max {
		return nil, fmt.Errorf("blob exceeds limit")
	}
	b, e := base64.StdEncoding.DecodeString(s)
	if e != nil {
		return nil, e
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("blob exceeds limit")
	}
	return b, nil
}

func normalizeBase64(s string, allowWhitespace bool) (string, error) {
	for i := 0; i < len(s); i++ {
		if !isBase64Whitespace(s[i]) {
			continue
		}
		if !allowWhitespace {
			return "", fmt.Errorf("base64 whitespace is not allowed")
		}
		var b strings.Builder
		b.Grow(len(s))
		b.WriteString(s[:i])
		for ; i < len(s); i++ {
			if !isBase64Whitespace(s[i]) {
				b.WriteByte(s[i])
			}
		}
		return b.String(), nil
	}
	return s, nil
}

func isBase64Whitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func (b *blobAccumulator) Write(p []byte) error {
	// Avoid a separate whitespace scan for small writes.
	if len(p) >= 16 && !b.padded && !bytes.ContainsAny(p, " \t\r\n") {
		b.pending = append(b.pending, p...)
		p = nil
	}
	for _, c := range p {
		if isBase64Whitespace(c) {
			if !b.allowWhitespace {
				return fmt.Errorf("base64 whitespace is not allowed")
			}
			continue
		}
		if b.padded {
			return fmt.Errorf("base64 data after padding")
		}
		b.pending = append(b.pending, c)
	}
	n := len(b.pending) / 4 * 4
	if n == 0 {
		return nil
	}
	start := len(b.data)
	end := start + base64.RawStdEncoding.DecodedLen(len(bytes.TrimRight(b.pending[:n], "=")))
	if int64(end) > b.max {
		return fmt.Errorf("blob exceeds limit")
	}
	if end > cap(b.data) {
		// Round up so incremental reads still grow geometrically.
		size := min(uint64(1)<<bits.Len(uint(end-1)), uint64(b.max))
		next := make([]byte, start, size)
		copy(next, b.data)
		b.data = next
	}
	m, err := base64.StdEncoding.Decode(b.data[start:end], b.pending[:n])
	if err != nil {
		return err
	}
	if int64(start+m) > b.max {
		return fmt.Errorf("blob exceeds limit")
	}
	b.data = b.data[:start+m]
	b.padded = b.pending[n-1] == '='
	if b.padded && len(b.pending) > n {
		return fmt.Errorf("base64 data after padding")
	}
	copy(b.pending, b.pending[n:])
	b.pending = b.pending[:len(b.pending)-n]
	return nil
}

func (b *blobAccumulator) Close() ([]byte, error) {
	if len(b.pending) != 0 {
		return nil, base64.CorruptInputError(0)
	}
	return b.data, nil
}
