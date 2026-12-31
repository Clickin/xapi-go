# Performance

Codec의 decode 경로는 `io.Reader` 기반 XML 토큰 처리와 bounded JSON lexer를 사용하고 encode 경로는 `io.Writer`를 사용한다. `Marshal`/`Unmarshal`은 편의 API이며 호출자가 전체 결과를 요청한 경우에만 buffer를 만든다.

현재 수치는 고정 benchmark fixture의 smoke 결과다. peak RSS는 process-level 측정까지 기록했지만, throughput release gate로 사용하려면 실행 환경과 parser 후보 비교 harness를 동일하게 고정해야 한다.

현재 smoke baseline (`Apple M4`, Go 1.26, 1,000-row JSON decode, 1 iteration): `1,538,583 ns/op`, `1,445,056 B/op`, `13,050 allocs/op`. 이 값은 안정적인 release target이 아니며, benchmark fixture와 실행 환경을 고정한 뒤 비교해야 한다.

추가 smoke 측정 (`Apple M4`, Go 1.26, 1 iteration): 100k-row JSON decode `69,505,709 ns/op`, `55.95 MB/s`, `144,704,088 B/op`, `1,300,069 allocs/op`; XML 100k-row decode `128,998,334 ns/op`, `46.43 MB/s`, `117,096,664 B/op`, `3,301,040 allocs/op`; JSON 100k-row encode는 기존 fixture 기준 `57,302,153 ns/op`, `24,043,642 B/op`, `2,300,157 allocs/op`이었다. row benchmark의 heap 수치는 DTO와 reflection allocation을 포함한다. BLOB encode 자체는 base64 encoded string을 만들지 않고 `base64.NewEncoder`로 writer에 보낸다.

동일 100k fixture의 one-iteration baseline은 XML `encoding/xml.Unmarshal`이
`142,073,208 ns/op`, `123,392,328 B/op`, `3,900,163 allocs/op`, JSON
`encoding/json.Unmarshal` into `any`가 `33,962,375 ns/op`,
`49,645,800 B/op`, `1,000,061 allocs/op`이었다. 이 baseline은 protocol DTO
conformance가 아닌 표준 library materialization 비교이며, peak RSS 비교는 아직
별도 측정하지 않았다.

JSON 32MB BLOB decode smoke: `191,207,750 ns/op`, `175.49 MB/s`, `67,298,000 B/op`, `75 allocs/op`; XML 32MB BLOB encode smoke: `12,370,166 ns/op`, `2,712.53 MB/s`, `13,040 B/op`, `50 allocs/op`이었다. JSON은 모든 schema에서 자체 bounded lexer를 사용하며, base64 BLOB은 decoded destination accumulator에 직접 연결한다. 따라서 입력 document와 완성된 base64 string을 별도로 materialize하지 않는다. 단, `Rows`가 `id`보다 먼저 오거나 property order를 해석할 수 없는 비정상 순서에서는 generic row fallback이 map과 값을 materialize한다.

개별 benchmark 프로세스의 peak RSS도 `/usr/bin/time -l ... go test -run '^$' -bench '^Benchmark...$' -benchtime=1x`로 측정했다. Go test 프로세스 기동 비용을 포함한 값이며, `Apple M4`, Go 1.26 기준으로 JSON 100k decode `104,513,536 B`, XML 100k decode `101,990,400 B`, JSON 32MB BLOB decode `168,148,992 B`, XML 32MB BLOB encode `102,105,088 B`였다. 이는 allocator 내부와 test binary 비용을 포함하므로 DTO peak heap의 대체값이 아니며, parser 후보 간 비교에서는 동일한 process harness를 사용해야 한다.

## v0.4.1 encode 최적화

v0.4.1은 encode 경로의 할당과 반복 작업을 줄였다. 출력 byte는 v0.4.0과 같다:
xapi-conformance 1,465건 전부가 통과하고 건별 출력도 v0.4.0과 동일하다. 각 빠른
경로는 우회하는 기존 변환과 결과를 비교하는 differential test와 fuzz target을
갖는다.

- 스칼라: 메서드가 없는 string·bool·정수·float와 `Decimal`/`LexicalValue`를
  reflect에서 바로 문자열로 만든다(박싱과 `fmt` 없음). 이미 Java `toString`
  형태인 정수·소수·날짜 lexical은 정규식, `big.Int`, 달력 계산 없이 그대로 쓴다.
- 필드 plan: schema 컴파일 시 필드의 정적 타입으로 pointer/Optional 단계, 변환
  방식, 정규화 타입 이름, 미리 escape한 XML id와 JSON key를 정해 둔다.
- XML: escape 결과를 출력 buffer에 바로 쓴다. limit 검사는 오류일 때만 경로
  문자열을 만들고, 정수·float는 길이를 재려고 format하지 않는다.
- JSON: `bufio`로 쓰고(오류 시에도 flush해 부분 출력이 같다), `json.Marshal`이
  그대로 복사할 문자열은 직접 쓰며, 정규형 숫자는 `json.Valid`를 건너뛴다.

측정: Intel Xeon Silver 4215R, Go 1.26.12, `-count 6` benchstat 중앙값.

| benchmark | v0.4.0 | v0.4.1 | allocs/op |
| --- | --- | --- | --- |
| XPLATFORM XML 20 rows (STRING·BIGDECIMAL) | 153.7µs | 27.6µs | 949 → 26 |
| XPLATFORM XML 1,000 rows | 6.77ms | 0.65ms | 47,285 → 1,006 |
| XPLATFORM XML 100 mixed rows | 1.52ms | 0.20ms | 10,545 → 203 |
| Nexacro XML 100 mixed rows | 1.48ms | 0.19ms | 10,444 → 202 |
| Nexacro JSON 100 mixed rows | 1.12ms | 0.18ms | 9,920 → 511 |
| Nexacro JSON 100k rows | 306ms | 38ms | 3.5M → 100k |

decode 경로는 바뀌지 않았다.

## XML 정수 출력과 컬럼 검증

Apple M4, darwin/arm64, Go 1.27.5에서 `89b6822`와 변경본을 `GOMAXPROCS=1`로 번갈아 7회 실행하고 각 지표의 중앙값을 비교했다. 동시 빌드 부하로 변동이 큰 예비 측정 이후 재측정한 값이다. 작은 시간 차이는 참고용이다. FileList는 한글 파일명과 XML 이스케이프 문자, BIGDECIMAL로 선언한 int64 ID, 상태 문자열로 구성된다. 디코딩은 strict 모드이며 입력 생성은 측정에서 제외했다.

Java가 십진 표기를 바꾸지 않는 부호 있는 정수 필드는 스키마에서 판별해 XML 출력 버퍼에 직접 쓴다. 포인터, Optional, 사용자 정의 변환, 범위 초과가 가능한 매핑에는 기존 변환을 사용한다. 버퍼 경계에서는 임시 할당이 생길 수 있다. XML과 JSON은 컬럼 검증에 기존 스키마 인덱스와 타입 이름 치환기를 재사용한다. XML은 첫 속성을 별도로 비교해 속성이 하나인 Col에서 해시 연산을 줄였다.

| 벤치마크 | ns/op 전 → 후 | B/op 전 → 후 | allocs/op 전 → 후 |
| --- | ---: | ---: | ---: |
| EncodeXPlatformFileList20 | 7,228 → 6,994 | 4,267 → 4,184 | 26 → 6 |
| EncodeXPlatformFileList1000 | 306,936 → 270,349 | 9,069 → 4,944 | 1,006 → 6 |
| EncodeXPlatformMixed100 | 86,019 → 82,387 | 5,280 → 5,275 | 203 → 203 |
| EncodeNexacroMixed100 | 87,116 → 81,545 | 5,255 → 5,254 | 202 → 202 |
| DecodeXPlatformFileList/1 | 7,912 → 6,692 | 20,616 → 19,464 | 95 → 86 |
| DecodeXPlatformFileList/20 | 34,009 → 32,034 | 61,739 → 60,587 | 200 → 191 |
| DecodeXPlatformFileList/1000 | 1,183,453 → 1,105,387 | 203,284 → 202,132 | 224 → 215 |
| JSONDecodeRows | 498,041 → 498,879 | 87,008 → 86,240 | 42 → 36 |
| XMLDecode10kRows | 7,173,910 → 6,529,043 | 936,560 → 935,770 | 227 → 219 |

아래 명령은 저장소 루트에서 동일한 벤치마크 파일을 사용한다.

```sh
tmp=$(mktemp -d)
git archive 89b6822 | tar -x -C "$tmp"
cp bench_encode_test.go "$tmp/"
(cd "$tmp" && go test -c -o "$tmp/before.test")
go test -c -o "$tmp/after.test"
for i in 1 2 3 4 5 6 7; do
  for v in before after; do
    GOMAXPROCS=1 "$tmp/$v.test" -test.run '^$' \
      -test.bench 'DecodeXPlatform|EncodeXPlatform|XMLDecode10k|EncodeNexacroMixed100|JSONDecodeRows' \
      -test.benchmem -test.benchtime=150ms >>"$tmp/$v.log"
  done
done
```

`go test ./...`, `go test -race ./...`, `go vet ./...`가 통과했다. 공개 XML 인코더로 상용 드라이버 벡터 86건의 바이트를 비교했다. xapi-conformance `136b5c7`의 전체 1,465건이 전후 모두 통과했고 두 JSON 결과 파일이 바이트 단위로 일치했다.

## XML 디코딩과 HTTP 스트리밍 최종 측정

Apple M4, darwin/arm64, Go 1.27.5, `GOMAXPROCS=1`에서 원본 `89b6822`, 위 1차 개선본, 최종본을 교대로 실행했다. 아래는 각 지표의 중앙값이다. 시간은 ns/op, 할당은 B/op와 allocs/op 순이다. 10만 행 전체 디코딩과 토큰화는 5회, 나머지는 7회 측정했다. 추가 실측 결과는 [디코딩](decode-performance.md)과 [인코딩](encode-performance.md) 문서에 있다.

| 경로 | 원본 ns/op | 1차 ns/op | 최종 ns/op | B/op 원본 → 최종 | allocs/op 원본 → 최종 |
|---|---:|---:|---:|---:|---:|
| Decode FileList 1행 | 7,072 | 6,082 | 4,753 | 20,616 → 1,536 | 95 → 70 |
| Decode FileList 20행 | 31,515 | 29,255 | 24,483 | 61,739 → 7,276 | 200 → 44 |
| Decode FileList 1천 행 | 1,136,811 | 1,066,059 | 1,006,209 | 203,284 → 189,340 | 224 → 213 |
| Unmarshal XPLATFORM 1행 | 7,037 | 5,958 | 4,075 | 21,801 → 1,600 | 98 → 66 |
| Unmarshal XPLATFORM 1천 행 | 1,125,746 | 1,061,251 | 922,931 | 204,468 → 152,733 | 227 → 208 |
| Unmarshal Nexacro 1천 행 | 1,003,936 | 935,729 | 824,434 | 204,452 → 152,728 | 226 → 207 |
| Unmarshal 1만 행 | 6,588,150 | 6,148,611 | 5,659,086 | 936,553 → 848,390 | 227 → 204 |
| Unmarshal 10만 행 | 61,437,111 | 57,666,448 | 53,074,938 | 7,265,242 → 6,722,390 | 436 → 302 |
| ReadXMLRows 10만 행 | 59,654,792 | 55,990,854 | 53,919,021 | 969,878 → 464,078 | 408 → 278 |
| xmltext 토큰화 10만 행 | 15,378,792 | 15,424,012 | 14,704,485 | 1,765 → 1,760 | 14 → 14 |

FileList는 strict 모드의 Reader, Unmarshal은 기본 모드의 바이트 입력이다. 1만·10만 행은 Nexacro 정수 ID와 문자열 2열이다. 10만 행 스트리밍은 전체 적재보다 할당 바이트가 93.1% 적다. 콜백은 각 행의 ID만 확인한다. 호출자가 값을 저장하면 그만큼 메모리가 더 필요하다. 두 경로의 시간 차이는 작으며 네트워크 지연은 포함하지 않았다.

- `go-xml-experiment/xml`을 `5b6beaf`에서 `3b4dbb9`로 갱신했다. 토큰화만 분리한 결과는 위 표와 같다. 전체 개선율에는 XAPI 매핑과 버퍼 변경이 함께 반영된다.
- 바이트 입력은 크기 제한을 확인한 뒤 `ResetBytes`로 직접 읽는다. 공백 이외의 숫자 참조는 기존 제어문자 변환 경로로 보낸다. Reader는 디코더의 입력 버퍼에서 변환하고 경계를 넘는 참조와 CDATA 구분자만 보관한다. 두 경로 모두 `SplitText`를 유지한다.
- 성공한 32 KiB 이하 문서만 입력을 분리한 후 디코더를 재사용한다. `sync.Pool`이 비어 있는 최초 호출과 GC 직후에는 할당이 늘 수 있다. 표의 B/op는 반복 측정한 호출당 할당 바이트이며 최대 생존 메모리는 측정하지 않았다.
- ColumnInfo에 필드를 연결하고 짧은 부호 있는 정수는 고정 버퍼에서 변환한다. 커스텀 변환, 포인터, Optional, 날짜, 긴 숫자는 기존 경로를 유지한다. 문자열 저장소와 전체 적재 시 결과 슬라이스는 계속 할당된다.
- `xapihttp.Client.DoXMLRows`는 응답을 순서대로 읽고 콜백 오류 시 본문을 닫는다. 첫 행 방문 이후에도 문서 검증이 실패할 수 있다.

### 재현

1차는 중간 작업 상태다. 아래 명령으로 원본과 최종본에 같은 벤치마크를 적용할 수 있다.

```sh
set -e
tmp=$(mktemp -d)
git archive 89b6822 | tar -x -C "$tmp"
cp bench_encode_test.go xml_rows_test.go "$tmp/"
(cd "$tmp" && go test -c -o "$tmp/before.test")
go test -c -o "$tmp/after.test"
for i in 1 2 3 4 5 6 7; do
  for v in before after; do
    GOMAXPROCS=1 "$tmp/$v.test" -test.run '^$' -test.benchmem -test.benchtime=180ms \
      -test.bench 'ReadXMLRows100k|DecodeXPlatformFileList|UnmarshalXMLBytes|XMLDecode10k'
    if [ "$i" -le 5 ]; then
      GOMAXPROCS=1 "$tmp/$v.test" -test.run '^$' -test.benchmem -test.benchtime=180ms \
        -test.bench 'XMLDecode100kRows|XMLTokenize100kRows'
    fi
  done
done
```

전체 테스트, race, vet, 모듈 검증과 XML 디코더 퍼징이 통과했다. HTTP 테스트는 응답 종료 전에 첫 행을 받는지와 중단 시 본문이 닫히는지 확인한다. 최종본의 conformance 1,465건은 원본 및 1차의 결과 파일과 바이트 단위로 일치했다.
