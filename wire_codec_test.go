package xapi

import (
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"math"
	"strings"
	"testing"

	driver "github.com/Clickin/xapi-go/internal/conformance/codec"
)

var wireProfiles = []Profile{NexacroSSV, XPlatformSSV, NexacroBinary5000, XPlatformBinary5000}

// Captured with Nexacro 2.0.7 and XPLATFORM 1.0, UTF-8, saveType ALL.
func TestCommercialWire(t *testing.T) {
	type row struct {
		Market string        `xapi:"const=market,type=STRING,value=KSE"`
		V      string        `xapi:"col=v,type=STRING"`
		N      int           `xapi:"col=n,type=INT"`
		B      bool          `xapi:"col=b,type=BOOLEAN"`
		D      string        `xapi:"col=d,type=DATE"`
		M      Optional[int] `xapi:"col=m,type=INT"`
	}
	type msg struct {
		Date string         `xapi:"param=dt,type=DATE"`
		Flag bool           `xapi:"param=flag,type=BOOLEAN"`
		Rows []Tracked[row] `xapi:"dataset=d"`
	}
	in := msg{"20261231", true, []Tracked[row]{{Current: row{V: "abc", N: 1, B: true, D: "20260230"}}}}
	binary, err := hex.DecodeString("fe101388001c0002000264740029427a2c96578000000004666c6167000300000001fe0113880049000164fe1013880011000100066d61726b6574001500034b5345000500017600010020000100016e00020004000100016200020002000100016400050006000100016d0002000400010023000100050015000361626300030000000100030000000100294279cabd83800000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	const ssv = "SSV:UTF-8\x1edt:date=20261231\x1eflag:int=1\x1eDataset:d\x1e_Const_\x1fmarket:string(32)=KSE\x1e_RowType_\x1fv:string(32)\x1fn:int(4)\x1fb:int(2)\x1fd:date(6)\x1fm:int(4)\x1eN\x1fabc\x1f1\x1f1\x1f20260302\x1f"
	for _, p := range wireProfiles {
		want := binary
		switch p {
		case NexacroSSV:
			want = []byte(ssv + "\x03\x1e\x1e")
		case XPlatformSSV:
			want = []byte(ssv + "\x1e")
		}
		got, e := Marshal(in, p)
		if e != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s encoded %x, want %x, err %v", p, got, want, e)
		}
		var out msg
		if err := Unmarshal(want, &out, p, WithStrictMode()); err != nil {
			t.Fatal(p, err)
		}
		expected := row{Market: "KSE", V: "abc", N: 1, B: true, D: "20260302", M: Optional[int]{Present: true, Null: p != XPlatformSSV}}
		if out.Date != in.Date || !out.Flag || len(out.Rows) != 1 || out.Rows[0].Current != expected {
			t.Fatalf("%s: %+v", p, out)
		}
	}
}

type countedWireText struct {
	Calls int
	Text  string
}

func (v *countedWireText) UnmarshalText(data []byte) error {
	v.Calls++
	v.Text = string(data)
	return nil
}

func TestWireTrackedRows(t *testing.T) {
	type row struct {
		Market string `xapi:"const=market,type=STRING,value= KSE "`
		V      string `xapi:"col=v,type=STRING"`
	}
	type dstRow struct {
		Market string          `xapi:"const=market,type=STRING"`
		V      countedWireText `xapi:"col=v,type=STRING"`
	}
	in := struct {
		Rows []Tracked[row] `xapi:"dataset=d"`
	}{[]Tracked[row]{{Type: RowDelete, Current: row{V: "gone"}}, {Type: RowUpdate, Current: row{V: "now"}, Original: &row{V: "old"}}, {Current: row{V: "last"}}}}
	for _, p := range wireProfiles {
		b, err := Marshal(in, p)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Rows []Tracked[dstRow] `xapi:"dataset=d"`
		}
		if err = Unmarshal(b, &out, p, WithLimits(Limits{MaxRows: 3})); err != nil {
			t.Fatal(p, err)
		}
		r := out.Rows
		if len(r) != 3 || r[0].Type != RowUpdate || r[0].Original == nil || r[0].Original.Market != " KSE " || r[0].Original.V != (countedWireText{1, "old"}) || r[2].Type != RowDelete {
			t.Fatalf("%s: %+v", p, r)
		}
		for i, v := range []string{"now", "last", "gone"} {
			if r[i].Current.Market != " KSE " || r[i].Current.V != (countedWireText{1, v}) {
				t.Fatalf("%s: %+v", p, r[i])
			}
		}
	}
}

func TestSSVDriverRowRules(t *testing.T) {
	for _, p := range []Profile{NexacroSSV, XPlatformSSV} {
		data := strings.NewReplacer("|", "\x1f", "~", "\x1e").Replace("SSV:UTF-8~Dataset:d~_RowType_|name:STRING~X|ignored~N|first~O|orphan~U|new~O|old~O|final~U|last~~")
		var out struct {
			Rows []Tracked[formatRow] `xapi:"dataset=d"`
		}
		if err := Unmarshal([]byte(data), &out, p, WithStrictMode()); err != nil {
			t.Fatal(err)
		}
		r := out.Rows
		if len(r) != 3 || r[0].Original != nil || r[1].Original == nil || r[1].Original.Name != "final" || r[2].Original != nil {
			t.Fatalf("%s: %+v", p, r)
		}
	}
}

func TestWireLimits(t *testing.T) {
	in := formatDocument{[]formatRow{{1, "long"}}}
	for _, p := range wireProfiles {
		b, err := Marshal(in, p)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range []Limits{
			{MaxDocumentBytes: 0, MaxColumns: 2, MaxRows: 1, MaxDatasets: 1, MaxScalarBytes: 4},
			{MaxDocumentBytes: 1000, MaxColumns: 2, MaxRows: 0, MaxDatasets: 1, MaxScalarBytes: 4},
			{MaxDocumentBytes: 1000, MaxColumns: 2, MaxRows: 1, MaxDatasets: 1, MaxScalarBytes: 3},
		} {
			if err := Unmarshal(b, &formatDocument{}, p, WithExactLimits(l)); err == nil {
				t.Fatalf("%s ignored %+v", p, l)
			}
			if _, err := Marshal(in, p, WithExactLimits(l)); err == nil {
				t.Fatalf("%s encoded over %+v", p, l)
			}
		}
		empty, err := Marshal(struct {
			V string `xapi:"param=v,type=STRING"`
		}{"x"}, p)
		if err != nil {
			t.Fatal(err)
		}
		if err = Unmarshal(empty, &formatDocument{}, p, WithMissingDatasetPolicy(ErrorMissingDatasets)); err == nil {
			t.Fatal("missing dataset accepted", p)
		}
		var compressed bytes.Buffer
		compressed.WriteString(driver.ZlibSignature)
		zw := zlib.NewWriter(&compressed)
		if _, err = zw.Write(b); err != nil {
			t.Fatal(err)
		}
		if err = zw.Close(); err != nil {
			t.Fatal(err)
		}
		var out formatDocument
		if err = Unmarshal(compressed.Bytes(), &out, p); err != nil || len(out.Rows) != 1 || out.Rows[0] != in.Rows[0] {
			t.Fatal(p, out, err)
		}
	}
}

func TestCommercialBlobSource(t *testing.T) {
	in := struct {
		V testBlobSource `xapi:"param=v,type=BLOB"`
	}{testBlobSource("abc")}
	for _, p := range wireProfiles {
		data, err := Marshal(in, p)
		if err != nil {
			t.Fatal(p, err)
		}
		var out struct {
			V []byte `xapi:"param=v,type=BLOB"`
		}
		if err = Unmarshal(data, &out, p); err != nil {
			t.Fatal(p, err)
		}
		want := "abc"
		if p.ssv() {
			want = "YWJj"
		} // Variable.set(String) retains the encoded text.
		if string(out.V) != want {
			t.Fatalf("%s got %q", p, out.V)
		}
		if err = Unmarshal(data, &out, p, WithLimits(Limits{MaxBlobBytes: 2})); err == nil {
			t.Fatal("BLOB limit ignored", p)
		}
	}
}

func TestSSVShortRowOptional(t *testing.T) {
	type row struct {
		Name  Optional[string] `xapi:"col=name,type=STRING"`
		Other Optional[string] `xapi:"col=other,type=STRING"`
	}
	for _, p := range []Profile{NexacroSSV, XPlatformSSV} {
		var out struct {
			Rows []row `xapi:"dataset=d"`
		}
		data := []byte("SSV:UTF-8\x1eDataset:d\x1e_RowType_\x1fname:STRING\x1eN\x1eN\x1f\x1e\x1e")
		if err := Unmarshal(data, &out, p, WithLimits(Limits{MaxDocumentBytes: math.MaxInt64})); err != nil {
			t.Fatal(err)
		}
		if len(out.Rows) != 2 || out.Rows[0].Name != (Optional[string]{Present: true, Null: true}) || out.Rows[0].Other.Present || out.Rows[1].Name != (Optional[string]{Present: true}) {
			t.Fatalf("%s: %+v", p, out)
		}
	}
}

func TestBinaryUnknownRowCode(t *testing.T) {
	b, err := hex.DecodeString("fe011388001f000164fe10138800020000000200017600010020000100016e0002000400010011ff0100020015000361626300030000000100000000")
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		V string `xapi:"col=v,type=STRING"`
		N int    `xapi:"col=n,type=INT"`
	}
	for _, p := range []Profile{NexacroBinary5000, XPlatformBinary5000} {
		var out struct {
			Rows []Tracked[row] `xapi:"dataset=d"`
		}
		if err := Unmarshal(b, &out, p, WithStrictMode()); err != nil || len(out.Rows) != 1 || out.Rows[0].Type != RowNormal || out.Rows[0].Current != (row{"abc", 1}) {
			t.Fatalf("%s: %+v %v", p, out, err)
		}
	}
}

func BenchmarkWire10k(b *testing.B) {
	in := formatDocument{Rows: make([]formatRow, 10000)}
	for i := range in.Rows {
		in.Rows[i] = formatRow{i, "user"}
	}
	for _, p := range []Profile{NexacroSSV, NexacroBinary5000} {
		data, err := Marshal(in, p)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(p.String()+"/decode", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var out formatDocument
				if err := Unmarshal(data, &out, p); err != nil || len(out.Rows) != len(in.Rows) {
					b.Fatalf("rows=%d err=%v", len(out.Rows), err)
				}
			}
		})
		b.Run(p.String()+"/encode", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Marshal(in, p); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func FuzzWireDecode(f *testing.F) {
	for _, p := range wireProfiles {
		data, err := Marshal(formatDocument{[]formatRow{{7, "테스트"}}}, p)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, p := range wireProfiles {
			var dst formatDocument
			_ = Unmarshal(data, &dst, p, WithLimits(Limits{MaxRows: 512, MaxColumns: 64, MaxDocumentBytes: 65536}))
		}
	})
}

func TestWireCellsCrossBlockBoundary(t *testing.T) {
	in := formatDocument{Rows: make([]formatRow, 8200)}
	for i := range in.Rows {
		in.Rows[i] = formatRow{i + 1, "x"}
	}
	for _, p := range []Profile{NexacroSSV, NexacroBinary5000} {
		data, err := Marshal(in, p)
		if err != nil {
			t.Fatal(err)
		}
		var out formatDocument
		if err := Unmarshal(data, &out, p); err != nil {
			t.Fatal(err)
		}
		if len(out.Rows) != len(in.Rows) {
			t.Fatalf("%v row count %d", p, len(out.Rows))
		}
		for i, row := range out.Rows {
			if row != in.Rows[i] {
				t.Fatalf("%v row %d: got %#v", p, i, row)
			}
		}
	}
}
