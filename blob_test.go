package xapi

import (
	"testing"
)

func TestBlobWriteSplits(t *testing.T) {
	for _, tc := range []struct {
		input         string
		max           int64
		allow         bool
		want, problem string
	}{
		{"YWJjYWJjYWJjYQ==", 10, false, "abcabcabca", ""},
		{"YWJjYWJjYWJjYWI=", 10, true, "", "blob exceeds limit"},
		{"YWJj YWJj\tYWJjYQ=\r=\n", 10, true, "abcabcabca", ""},
		{"YWJjYWJjYWJjYQ==\n", 10, false, "", "base64 whitespace is not allowed"},
		{"YWJjYWJjYWJjYQ== A", 12, true, "", "base64 data after padding"},
		{"YWJjYWJjYWJjYWJjY", 13, false, "", "illegal base64 data at input byte 0"},
	} {
		for i := 0; i <= len(tc.input); i++ {
			b := blobAccumulator{max: tc.max, allowWhitespace: tc.allow}
			err := b.Write([]byte(tc.input[:i]))
			if err == nil {
				err = b.Write([]byte(tc.input[i:]))
			}
			var got []byte
			if err == nil {
				got, err = b.Close()
			}
			var problem string
			if err != nil {
				problem = err.Error()
			}
			if string(got) != tc.want || problem != tc.problem {
				t.Errorf("%q split at %d: got %q, %v", tc.input, i, got, err)
			}
		}
	}
	b := blobAccumulator{max: 16}
	if err := b.Write([]byte("YQ==")); err != nil {
		t.Fatal(err)
	}
	if err := b.Write([]byte("YWJjYWJjYWJjYWJj")); err == nil || err.Error() != "base64 data after padding" {
		t.Fatalf("bulk write after padding: %v", err)
	}
}

func TestBlobPaddingAndLimits(t *testing.T) {
	for s, want := range map[string]string{"YQ==": "a", "YWI=": "ab"} {
		got, err := decodeBlobString(s, int64(len(want)), false)
		if err != nil || string(got) != want {
			t.Errorf("exact limit %s: %x %v", s, got, err)
		}
		var b = blobAccumulator{max: 64, allowWhitespace: true}
		if err := b.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
		if err := b.Write([]byte("\nYQ==")); err == nil {
			t.Error("accepted data after padding across chunks")
		}
	}
	if _, err := decodeBlobString(" YQ=Ľ", 4, true); err == nil {
		t.Error("non-ASCII character converted to padding")
	}
}

func BenchmarkSmallBlobs(b *testing.B) {
	type row struct {
		Data []byte `xapi:"col=data,type=BLOB"`
	}
	type response struct {
		Rows []row `xapi:"dataset=rows"`
	}
	in := response{make([]row, 1000)}
	for i := range in.Rows {
		in.Rows[i].Data = []byte("abc")
	}
	for _, p := range []Profile{NexacroXML4000, NexacroJSON10} {
		b.Run(p.String(), func(b *testing.B) {
			data, err := Marshal(in, p)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				var out response
				if err := Unmarshal(data, &out, p); err != nil {
					b.Fatal(err)
				}
				if len(out.Rows) != 1000 || string(out.Rows[999].Data) != "abc" {
					b.Fatal("bad decode")
				}
			}
		})
	}
}
