# Go JSON, SSV, PlatformBinary 디코딩

Apple M4, darwin/arm64, Go 1.27.5, `GOMAXPROCS=1`. 기준 `89b6822`와 변경본을 번갈아 5회 실행한 중앙값이다. 공통 컬럼 검증 최적화도 포함한다. FileList는 한글 파일명과 이스케이프 문자, 정수 ID와 상태 문자열이 있는 응답이다. slice는 `Unmarshal`, reader는 `Decode`와 `bytes.NewReader`를 사용한다.

| 벤치마크 | ns/op 전 → 후 | B/op 전 → 후 | allocs/op 전 → 후 |
| --- | ---: | ---: | ---: |
| DecodeJSONFileList/1/slice | 5,883 → 3,418 | 9,296 → 3,904 | 28 → 16 |
| DecodeJSONFileList/1/reader | 5,848 → 3,786 | 9,296 → 8,144 | 28 → 19 |
| DecodeJSONFileList/1000/slice | 863,727 → 709,691 | 182,320 → 148,256 | 62 → 43 |
| DecodeJSONFileList/1000/reader | 900,159 → 643,358 | 182,320 → 152,496 | 62 → 46 |
| JSONDecodeRows | 531,198 → 262,529 | 87,008 → 56,144 | 42 → 25 |
| JSONDecode100kRows | 51,398,469 → 28,774,458 | 8,434,828 → 6,803,451 | 570 → 163 |
| Wire10k/nexacro-ssv/decode | 2,489,552 → 1,945,055 | 3,366,256 → 1,630,976 | 137 → 99 |
| Wire10k/nexacro-binary-5000/decode | 2,096,539 → 1,711,649 | 3,497,248 → 1,598,128 | 161 → 122 |

- JSON은 문서 크기 제한 안에 있는 슬라이스를 직접 읽는다. 스트리밍 입력도 현재 버퍼 안에 완전한 일반 문자열이 있으면 UTF-8을 검증하고 한 번에 처리한다. 분할된 값, 이스케이프, 오류와 제한 경계는 기존 청크 처리 경로를 유지한다. 행 키는 스키마의 이름을 재사용하고 DTO 값은 입력 버퍼와 분리한다.
- SSV와 PlatformBinary는 슬라이스 입력 시 `io.ReadAll` 복사를 생략한다. 압축 및 해제 크기 제한과 PlatformZlib 서명 처리는 스트리밍 입력과 공유한다. 첫 데이터셋은 최대 16,384행까지 용량을 미리 확보하며 실제 행마다 제한을 검사한다. 데이터 길이가 불규칙하면 예약량이 실제 사용량과 다를 수 있다.
- 두 형식 모두 정렬과 원본 행 처리에 중간 문서를 사용한다. JSON은 DTO 슬라이스 성장과 문자열 저장 비용이 남는다. 입력을 재사용할 때 DTO가 변경되지 않는지, 조각난 reader와 슬라이스가 같은 값 및 오류를 내는지 회귀 테스트로 확인한다.

## 재현

```sh
set -e
tmp=$(mktemp -d)
git archive 89b6822 | tar -x -C "$tmp"
cp bench_decode_test.go "$tmp/"
(cd "$tmp" && go test -c -o "$tmp/before.test")
go test -c -o "$tmp/after.test"
for i in 1 2 3 4 5; do
 for v in before after; do
   GOMAXPROCS=1 "$tmp/$v.test" -test.run '^$' -test.bench 'JSONDecodeRows|JSONDecode100kRows|Wire10k/.*/decode|DecodeJSONFileList' -test.benchmem -test.benchtime=180ms >>"$tmp/$v.log"
 done
done
cat "$tmp/before.log" "$tmp/after.log"
```
