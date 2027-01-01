package xapi

import (
	"bufio"
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestJSONUncheckedString(t *testing.T) {
	for _, input := range []string{
		"\"0123456789abcdefghi\\n\\u0041\\\"end\",",
		"\"abcd\x1f\"",
		"\"unterminated",
	} {
		for limit := 0; limit <= len(input); limit++ {
			read := func(buffered, validate bool) ([]string, int64, int, error) {
				s := jsonStream{data: []byte(input), max: int64(limit)}
				r := strings.NewReader(input)
				if buffered {
					s.data = nil
					s.r = bufio.NewReaderSize(r, 16)
				}
				var chunks []string
				err := s.readStringBytesMode(func(p []byte) error {
					chunks = append(chunks, string(p))
					return nil
				}, validate, 5)
				left := len(s.data)
				if buffered {
					left = r.Len() + s.r.Buffered()
				}
				return chunks, s.n, left, err
			}
			for _, buffered := range []bool{false, true} {
				got, n, left, err := read(buffered, false)
				want, count, rest, problem := read(buffered, true)
				if !reflect.DeepEqual(got, want) || n != count || left != rest || !reflect.DeepEqual(err, problem) {
					t.Fatalf("%q buffered=%v limit=%d: got %q %d %d %v, want %q %d %d %v", input, buffered, limit, got, n, left, err, want, count, rest, problem)
				}
			}
		}
	}
}

func TestJSONConsecutiveUpdates(t *testing.T) {
	type response struct {
		Rows  []Tracked[benchmarkRow] `xapi:"dataset=rows"`
		Other []benchmarkRow          `xapi:"dataset=other"`
	}
	const rows = `"Rows":[{"_RowType_":"U","id":1},{"_RowType_":"U","id":2},{"_RowType_":"O","id":3},{"name":"last"}]`
	const id = `"id":"rows"`
	for _, fields := range []string{id + "," + rows, rows + "," + id} {
		data := []byte(`{"Datasets":[{` + fields + `}]}`)
		var out response
		if err := Unmarshal(data, &out, NexacroJSON10); err != nil {
			t.Fatal(err)
		}
		r := out.Rows
		if len(r) != 3 || r[0].Current.ID != 1 || r[0].Original != nil || r[1].Current.ID != 2 || r[1].Original == nil || r[1].Original.ID != 3 || r[2].Current != (benchmarkRow{Name: "last"}) || r[2].Original != nil {
			t.Fatalf("lost or overwritten rows: %+v", r)
		}
	}
	var out response
	data := []byte(`{"Datasets":[{"id":"rows","ColumnInfo":{"Column":[]},` + rows + `}]}`)
	if err := Unmarshal(data, &out, NexacroJSON10, WithStrictMode()); err == nil || len(out.Rows) != 0 {
		t.Fatalf("expected failure before second update: %v %+v", err, out)
	}
}

func TestJSONSliceMatchesSplitInput(t *testing.T) {
	for _, fields := range []string{
		`"id":12,"name":"한글"`,
		`"id":-12,"n\u0061me":"\\\u0051"`,
		`"id":4,"\u0069d":9`,
		`"name":"` + strings.Repeat("가", 1500) + `"`,
		`"name":"` + "\xff" + `"`,
		`"name":"` + "\x01" + `"`,
	} {
		data := []byte(`{"version":"1.0","Datasets":[{"id":"rows","ColumnInfo":{"Column":[]},"Rows":[{` + fields + `}]}]}`)
		for _, max := range []int64{12, 1 << 16} {
			opts := []Option{WithStrictMode(), WithLimits(Limits{MaxScalarBytes: max, MaxDocumentBytes: int64(len(data))})}
			var split, direct, buffered benchmarkResponse
			first := Decode(chunkReader{bytes.NewReader(data), 1}, &split, NexacroJSON10, opts...)
			second := Unmarshal(data, &direct, NexacroJSON10, opts...)
			third := Decode(bytes.NewReader(data), &buffered, NexacroJSON10, opts...)
			if fmt.Sprint(first) != fmt.Sprint(second) || fmt.Sprint(first) != fmt.Sprint(third) || !reflect.DeepEqual(split, direct) || !reflect.DeepEqual(split, buffered) {
				t.Fatalf("limit %d: split %v, direct %v, buffered %v", max, first, second, third)
			}
		}
	}
}

func TestUnmarshalDoesNotBorrowInput(t *testing.T) {
	for _, p := range []Profile{NexacroJSON10, NexacroSSV, NexacroBinary5000} {
		want := benchmarkRows(3)
		data, err := Marshal(want, p)
		if err != nil {
			t.Fatal(err)
		}
		if err := Unmarshal(data, &benchmarkResponse{}, p, WithLimits(Limits{MaxDocumentBytes: int64(len(data) - 1)})); err == nil {
			t.Fatalf("%v accepted excess bytes", p)
		}
		var got benchmarkResponse
		if err := Unmarshal(data, &got, p, WithLimits(Limits{MaxDocumentBytes: int64(len(data))})); err != nil {
			t.Fatal(err)
		}
		clear(data)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("input reuse changed %v: %#v", p, got)
		}
	}
}
