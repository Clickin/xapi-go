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

func BenchmarkUnmarshalXMLBytes(b *testing.B) {
	for _, tc := range []struct {
		name string
		n    int
		p    Profile
	}{
		{"small", 1, XPlatformXML4000}, {"escaped", 1000, XPlatformXML4000}, {"normal", 1000, NexacroXML4000},
	} {
		b.Run(tc.name, func(b *testing.B) {
			data, err := Marshal(benchFileListValue(tc.n), tc.p)
			if err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				var out benchFileList
				if err := Unmarshal(data, &out, tc.p); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

type customXMLNumber int

func (v *customXMLNumber) UnmarshalText(b []byte) error { *v = customXMLNumber(len(b)); return nil }

func TestXMLBindingAcrossChunks(t *testing.T) {
	type row struct {
		ID     int8            `xapi:"col=id,type=INT"`
		Custom customXMLNumber `xapi:"col=custom,type=INT"`
		Label  string          `xapi:"col=label,type=STRING"`
	}
	type message struct {
		Rows []row `xapi:"dataset=rows"`
	}
	const doc = `<Root><Dataset id="rows"><ColumnInfo><Column id="label"/><Column id="id"/><Column id="custom"/></ColumnInfo><Rows><Row><Col id="id">-1<![CDATA[2]]>8</Col><Col id="custom">123</Col><Col extra="" id="label">A&#32;B&amp;C</Col></Row><Row><Col id="id">000000000000000000001</Col></Row></Rows></Dataset></Root>`
	for _, size := range []int{0, 1, 7, 32, 128} {
		var out message
		var err error
		if size == 0 {
			input := []byte(doc)
			err = Unmarshal(input, &out, NexacroXML4000)
			if string(input) != doc {
				t.Fatal("modified caller input")
			}
			clear(input)
		} else {
			err = Decode(chunkReader{strings.NewReader(doc), size}, &out, NexacroXML4000)
		}
		if err != nil || len(out.Rows) != 2 || out.Rows[0] != (row{-128, 3, "A B&C"}) || out.Rows[1] != (row{ID: 1}) {
			t.Fatalf("chunk %d: %+v, %v", size, out, err)
		}
	}
	for _, bad := range []string{"-129", "128", "1&#31;2", "abc", ""} {
		var out message
		if err := Unmarshal([]byte(strings.Replace(doc, "-1<![CDATA[2]]>8", bad, 1)), &out, NexacroXML4000); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, limits := range []Limits{{MaxScalarBytes: 3}, {MaxDocumentBytes: int64(len(doc) - 1)}} {
		var out message
		if err := Unmarshal([]byte(doc), &out, NexacroXML4000, WithLimits(limits)); err == nil {
			t.Errorf("ignored limits %+v", limits)
		}
	}
}

func TestControlReaderReusesCallerBuffer(t *testing.T) {
	input := strings.Repeat(`a&#31;<![CDATA[&#31;]]>&#x1F;z`, 8)
	want := strings.Repeat("a"+controlMarker(31)+"<![CDATA[&#31;]]>"+controlMarker(31)+"z", 8)
	for size := 1; size <= 64; size++ {
		r := controlEntityReader{r: chunkReader{strings.NewReader(input), size}}
		var out bytes.Buffer
		for {
			buf := make([]byte, size)
			n, err := r.Read(buf)
			out.Write(buf[:n])
			clear(buf)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if out.String() != want {
			t.Fatalf("size %d: %q", size, out.String())
		}
	}
}

func TestXMLDecoderResetAndLimits(t *testing.T) {
	// Alternate reader and bytes input, permissive and strict settings.
	data, err := Marshal(benchmarkRows(4), XPlatformXML5000)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		var out benchmarkResponse
		if err := Unmarshal(data, &out, XPlatformXML5000, WithCompatibility()); err != nil || len(out.Rows) != 4 {
			t.Fatalf("compatibility: %v", err)
		}
		var limited benchmarkResponse
		codec, err := NewCodec(XPlatformXML5000, WithStrictMode(), WithLimits(Limits{MaxRows: 2}))
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		err = codec.ReadXMLRows(bytes.NewReader(data), &limited, func(_ string, row any) error {
			if row.(*benchmarkRow).ID != calls {
				t.Fatal("wrong row order")
			}
			calls++
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "row limit") || calls != 2 || limited.Rows != nil {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	}
}
