package xapi

import (
	"bytes"
	"strconv"
	"testing"
)

func BenchmarkDecodeJSONFileList(b *testing.B) {
	for _, n := range []int{1, 1000} {
		data, err := Marshal(benchFileListValue(n), NexacroJSON10)
		if err != nil {
			b.Fatal(err)
		}
		for _, source := range []string{"slice", "reader"} {
			b.Run(strconv.Itoa(n)+"/"+source, func(b *testing.B) {
				b.SetBytes(int64(len(data)))
				b.ReportAllocs()
				for b.Loop() {
					var dst benchFileList
					var err error
					if source == "slice" {
						err = Unmarshal(data, &dst, NexacroJSON10)
					} else {
						err = Decode(bytes.NewReader(data), &dst, NexacroJSON10)
					}
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
