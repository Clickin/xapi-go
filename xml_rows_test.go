package xapi

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestReadXMLRows(t *testing.T) {
	const doc = `<Root><Parameters><Parameter id="ErrorCode">7</Parameter></Parameters>
 <Dataset id="rows"><ColumnInfo><Column id="id" type="INT"/><Column id="name" type="STRING"/></ColumnInfo>
 <Rows><Row><Col id="id">1</Col><Col id="name">a&#31;<![CDATA[&#1;]]>b</Col></Row>
 <Row><Col id="id">2</Col></Row></Rows></Dataset></Root>`
	var out struct {
		Code int            `xapi:"param=ErrorCode,type=INT"`
		Rows []benchmarkRow `xapi:"dataset=rows"`
	}
	codec, err := NewCodec(XPlatformXML5000)
	if err != nil {
		t.Fatal(err)
	}
	for size := 1; size <= len(doc); size++ {
		var got []benchmarkRow
		err = codec.ReadXMLRows(chunkReader{strings.NewReader(doc), size}, &out, func(name string, row any) error {
			if name != "rows" || out.Code != 7 {
				t.Fatalf("dataset %q, code %d", name, out.Code)
			}
			got = append(got, *row.(*benchmarkRow))
			return nil
		})
		if err != nil || out.Rows != nil || len(got) != 2 || got[0] != (benchmarkRow{1, "a\x1f&#1;b"}) || got[1] != (benchmarkRow{ID: 2}) {
			t.Fatalf("chunk %d: rows=%+v, dst=%+v, err=%v", size, got, out, err)
		}
	}
	calls := 0
	err = codec.ReadXMLRows(strings.NewReader(doc), &out, func(string, any) error { calls++; return io.ErrClosedPipe })
	if err != io.ErrClosedPipe || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestXMLRowStorage(t *testing.T) {
	type response struct {
		Rows []Tracked[benchmarkRow] `xapi:"dataset=rows"`
	}
	in := response{Rows: []Tracked[benchmarkRow]{
		{Type: RowUpdate, Current: benchmarkRow{1, "first"}, Original: &benchmarkRow{1, "old"}},
		{Current: benchmarkRow{2, strings.Repeat("가", 5000)}},
		{Current: benchmarkRow{3, "last"}},
	}}
	data, err := Marshal(in, NexacroXML4000)
	if err != nil {
		t.Fatal(err)
	}
	var out response
	if err = Unmarshal(data, &out, NexacroXML4000); err != nil {
		t.Fatal(err)
	}
	if len(out.Rows) != 3 || out.Rows[0].Original == nil || *out.Rows[0].Original != *in.Rows[0].Original {
		t.Fatalf("original row lost: %+v", out)
	}
	for i, r := range out.Rows {
		if r.Current != in.Rows[i].Current || r.Type != in.Rows[i].Type || (i > 0 && r.Original != nil) {
			t.Fatalf("row %d changed", i)
		}
	}
}

func BenchmarkReadXMLRows100k(b *testing.B) {
	data, err := Marshal(benchmarkRows(100_000), NexacroXML4000)
	if err != nil {
		b.Fatal(err)
	}
	codec, err := NewCodec(NexacroXML4000)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		var out benchmarkResponse
		count := 0
		err := codec.ReadXMLRows(bytes.NewReader(data), &out, func(_ string, row any) error {
			if row.(*benchmarkRow).ID != count {
				b.Fatal("unexpected row")
			}
			count++
			return nil
		})
		if err != nil || count != 100_000 {
			b.Fatalf("rows=%d err=%v", count, err)
		}
	}
}

func TestDecodeZeroRowLimit(t *testing.T) {
	limits := defaultLimits
	limits.MaxRows = 0
	for _, p := range []Profile{NexacroXML4000, NexacroJSON10} {
		data, err := Marshal(benchmarkRows(1), p)
		if err != nil {
			t.Fatal(err)
		}
		var out benchmarkResponse
		if err := Unmarshal(data, &out, p, WithExactLimits(limits)); err == nil || len(out.Rows) != 0 {
			t.Errorf("%v accepted a row", p)
		}
	}
}

func TestReadXMLRowsParameterLimit(t *testing.T) {
	codec, err := NewCodec(XPlatformXML5000, WithLimits(Limits{MaxScalarBytes: 2}))
	if err != nil {
		t.Fatal(err)
	}
	var out testResponse
	err = codec.ReadXMLRows(strings.NewReader(`<Root><Parameters><Parameter id="ErrorCode" value="123"/></Parameters></Root>`), &out, func(string, any) error { return nil })
	if err == nil || out.Code != 0 {
		t.Fatal("accepted oversized value attribute")
	}
}
