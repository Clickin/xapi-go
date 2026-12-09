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
