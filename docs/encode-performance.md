# Go 인코더 추가 측정

Apple M4, darwin/arm64, Go 1.27.5, `GOMAXPROCS=1`. 기준 `89b6822`와 변경본을 번갈아 7번 실행해 중앙값을 비교했다. XML은 앞서 측정한 정수 출력 개선에 행 상태 중복 조회 제거까지 포함한다. 시간 차이가 작은 항목은 다른 작업의 영향을 받을 수 있다.

| 벤치마크 | ns/op 전 → 후 | B/op 전 → 후 | allocs/op 전 → 후 |
| --- | ---: | ---: | ---: |
| EncodeXPlatformFileList1000 | 284,383 → 257,934 | 8,897 → 4,819 | 1,006 → 6 |
| EncodeJSONMixed100 | 69,801 → 45,495 | 16,009 → 4,289 | 711 → 11 |
| JSONEncode100kRows | 17,918,910 → 10,303,496 | 523,393 → 4,536 | 99,908 → 8 |
| Wire10k/nexacro-ssv/encode | 1,364,338 → 1,034,388 | 1,949,142 → 1,606,816 | 135 → 39 |
| Wire10k/nexacro-binary-5000/encode | 1,693,850 → 1,572,155 | 2,040,646 → 1,983,506 | 126 → 47 |

- JSON 인코더는 행과 원본 행에서 같은 컬럼 목록을 사용한다. 정수와 유한 실수는 writer의 작은 버퍼에 포맷하고 문자열은 이스케이프가 필요한 위치에서만 나눠 쓴다. 비정상 UTF-8과 Unicode 줄 구분자는 `json.Marshal`이 처리한다. DECIMAL과 BIGDECIMAL의 따옴표는 유지한다.
- XML과 JSON은 계속 버퍼링된 writer로 출력한다. JSON 10만 행은 `io.Discard`에 기록하며, XML과 JSON 혼합형 벤치마크는 `bytes.Buffer`를 재사용한다.
- SSV와 PlatformBinary는 열 수에 맞춰 최대 16,384셀 단위로 현재 행 저장 공간을 예약한다. 더 넓은 스키마는 한 행씩 처리한다. SSV는 첫 행 길이로 출력 버퍼의 증가량도 제한적으로 예약한다. 두 형식은 인코딩 오류 시 호출자에게 일부 문서를 쓰지 않도록 중간 문서와 최종 버퍼를 유지한다. 벤치마크는 `Marshal`이 반환하는 바이트까지 포함한다.

## 재현

```sh
set -e
tmp=$(mktemp -d)
git archive 89b6822 | tar -x -C "$tmp"
(cd "$tmp" && go test -c -o "$tmp/before.test")
go test -c -o "$tmp/after.test"
for i in 1 2 3 4 5 6 7; do
 for v in before after; do
   GOMAXPROCS=1 "$tmp/$v.test" -test.run '^$' -test.bench 'JSONEncode100kRows|EncodeJSONMixed|Wire10k/.*/encode|EncodeXPlatformFileList1000' -test.benchmem -test.benchtime=180ms >>"$tmp/$v.log"
 done
done
cat "$tmp/before.log" "$tmp/after.log"
```
