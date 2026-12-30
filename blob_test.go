package xapi

import (
	"testing"
)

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
