package xapi

import "testing"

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
