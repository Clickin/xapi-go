package xapi

import (
	"bytes"
	"strconv"
	"testing"
)

type benchFileRow struct {
	FileName string `xapi:"col=FILE_NAME,type=STRING,size=255"`
	AtchID   int64  `xapi:"col=ATCH_ID,type=BIGDECIMAL,size=255"`
	Chk      string `xapi:"col=CHK,type=STRING,size=255"`
}

type benchFileList struct {
	ErrorCode string         `xapi:"param=ErrorCode,type=STRING"`
	ErrorMsg  string         `xapi:"param=ErrorMsg,type=STRING"`
	Files     []benchFileRow `xapi:"dataset=res"`
}

type benchMixedRow struct {
	ID      int32            `xapi:"col=id,type=INT"`
	Name    string           `xapi:"col=name,type=STRING"`
	Memo    Optional[string] `xapi:"col=memo,type=STRING"`
	Amount  Decimal          `xapi:"col=amount,type=BIGDECIMAL"`
	Rate    float64          `xapi:"col=rate,type=DOUBLE"`
	Enabled bool             `xapi:"col=enabled,type=BOOLEAN"`
	Updated DateTime         `xapi:"col=updated,type=DATETIME"`
}

type benchMixed struct {
	ErrorCode int32           `xapi:"param=ErrorCode,type=INT"`
	Rows      []benchMixedRow `xapi:"dataset=output"`
}

func benchFileListValue(n int) benchFileList {
	rows := make([]benchFileRow, n)
	for i := range rows {
		rows[i] = benchFileRow{FileName: "검사결과 2026년 12월 보고서 & 첨부.pdf", AtchID: int64(1000 + i), Chk: "0"}
	}
	return benchFileList{ErrorCode: "0", Files: rows}
}

func benchMixedValue(n int) benchMixed {
	rows := make([]benchMixedRow, n)
	for i := range rows {
		rows[i] = benchMixedRow{
			ID: int32(i), Name: "홍길동 <" + strconv.Itoa(i) + ">", Memo: Optional[string]{Present: true, Value: "tab\there"},
			Amount: "65.7700", Rate: 0.125, Enabled: i%2 == 0, Updated: "20261209112233000",
		}
	}
	return benchMixed{Rows: rows}
}

func benchEncode(b *testing.B, p Profile, v any) {
	c, err := NewCodec(p)
	if err != nil {
		b.Fatal(err)
	}
	var buf bytes.Buffer
	b.ReportAllocs()
	for b.Loop() {
		buf.Reset()
		if err := c.Encode(&buf, v); err != nil {
			b.Fatal(err)
		}
	}
	b.SetBytes(int64(buf.Len()))
}

func BenchmarkEncodeXPlatformFileList20(b *testing.B) {
	benchEncode(b, XPlatformXML4000, benchFileListValue(20))
}

func BenchmarkEncodeXPlatformFileList1000(b *testing.B) {
	benchEncode(b, XPlatformXML4000, benchFileListValue(1000))
}

func BenchmarkEncodeXPlatformMixed100(b *testing.B) {
	benchEncode(b, XPlatformXML4000, benchMixedValue(100))
}

func BenchmarkEncodeNexacroMixed100(b *testing.B) {
	benchEncode(b, NexacroXML4000, benchMixedValue(100))
}

func BenchmarkEncodeJSONMixed100(b *testing.B) {
	benchEncode(b, NexacroJSON10, benchMixedValue(100))
}

func BenchmarkDecodeXPlatformFileList(b *testing.B) {
	for _, n := range []int{1, 20, 1000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			c, err := NewCodec(XPlatformXML4000, WithStrictMode())
			if err != nil {
				b.Fatal(err)
			}
			data, err := Marshal(benchFileListValue(n), XPlatformXML4000)
			if err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				var dst benchFileList
				if err := c.Decode(bytes.NewReader(data), &dst); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
