# xapi-go

Go API는 XPLATFORM XML 4000/5000, Nexacro XML 4000, Nexacro JSON 1.0, 양쪽 제품의 SSV와 PlatformBinary 5000을 지원합니다.

```go
type Response struct {
	ErrorCode int32 `xapi:"param=ErrorCode,type=INT"`
	Users []User `xapi:"dataset=users"`
}
type User struct {
	ID int32 `xapi:"col=id,type=INT"`
	Balance xapi.Decimal `xapi:"col=balance,type=BIGDECIMAL"`
}
err := xapi.Decode(r, &response, xapi.NexacroJSON10)
```

`Decimal`은 wire lexical value를 문자열로 보존하며 `[]byte` BLOB은 표준 base64를 사용합니다. Codec은 profile과 옵션을 생성 시 고정합니다.

기본 strict 모드에서는 BLOB base64 whitespace를 거부하며, legacy payload에는 `WithCompatibility()`를 사용할 수 있습니다.

`Codec`은 profile과 옵션을 보유하는 재사용 가능한 값입니다. 라이브러리는
전역 singleton을 만들지 않으며, 호출자가 애플리케이션 초기화 시 공통 Codec을
생성하고 공유하거나 profile/options별로 cache해야 합니다. 동일한 DTO type의
reflection schema는 내부적으로 cache됩니다.

```go
codec, err := xapi.NewCodec(
	xapi.NexacroJSON10,
	xapi.WithStrictMode(),
)
if err != nil {
	panic(err)
}

// 요청마다 NewCodec을 호출하지 않고 애플리케이션 수명 동안 재사용합니다.
if err := codec.Decode(r, &response); err != nil {
	// handle error
}
```

XML 응답을 한 행씩 처리하려면 `ReadXMLRows`를 사용합니다. 위의 `Response`처럼
태그로 매핑한 파라미터는 읽는 순서대로 채우고, 데이터셋 슬라이스에는 행을 추가하지 않습니다.

```go
codec, err := xapi.NewCodec(xapi.NexacroXML4000)
if err != nil {
    return err
}
var response Response
err = codec.ReadXMLRows(r, &response, func(dataset string, row any) error {
    return writeUser(row.(*User)) // 이 예제의 데이터셋은 users 하나입니다.
})
```

콜백의 행 포인터는 다음 행에서 재사용하므로 보관하려면 값을 복사하세요.
여러 데이터셋은 `dataset`으로 구분하며, `[]xapi.Tracked[User]`의 경우
`*xapi.Tracked[User]`를 받습니다. 콜백에서 오류를 반환하면 즉시 중단됩니다.
마지막 행 이후에도 XML 검증이 실패할 수 있으므로 HTTP 응답을 한 번에 보내야 한다면
버퍼에 쓴 뒤 반환 오류와 업무 오류 코드를 확인하세요.

HTTP 클라이언트에서도 같은 방식으로 행을 처리할 수 있습니다. 콜백이 반환될 때까지
다음 행을 읽지 않으며, 콜백 오류가 발생하면 응답 본문을 닫습니다.

```go
client := xapihttp.Client{HTTP: http.DefaultClient}
err = client.DoXMLRows(ctx, http.MethodPost, url, request, &response, xapi.NexacroXML4000,
    func(dataset string, row any) error { return writeUser(row.(*User)) })
```

XML encoder는 원본 XPLATFORM/Nexacro driver와 같은 byte를 씁니다. UTF-8
선언, tab 들여쓰기, driver escape(XPLATFORM은 공백과 제어 문자를 `&#N;`로 씀),
type별 기본 `size`, BLOB의 `encrypt="base64"`를 따르고, 숫자·날짜 lexical은
driver의 변환 규칙으로 정규화합니다. Java int/long 범위를 넘는 UINT/ULONG 값은
driver처럼 0으로 쓰입니다. Row는 driver의 saveType ALL과 같이 씁니다. row type을
유지하고, update row에는 원본 행을 붙이며, delete row는 Dataset 끝에 둡니다.

`Profile`의 zero value는 `XPlatformXML5000`
(`xmlns="http://www.tobesoft.com/platform/dataset" ver="5000"`)입니다.
`XPlatformXML4000`은 이전 root(`.../Dataset`, `ver="4000"`)를 명시적으로 쓸 때만
사용합니다.

### SSV와 PlatformBinary 5000

Nexacro Java 2.0.7과 XPLATFORM Java 1.0의 UTF-8 입출력을 기준으로 합니다.
Go 구조체를 인코딩할 때는 XML과 마찬가지로 saveType ALL을 사용합니다.
삭제 행은 마지막에 쓰고, 갱신 행과 원본은 `MaxRows`에서 한 행으로 셉니다.
`WithStrictMode()`에서도 날짜 보정과 원본 행 연결 규칙은 Java와 같습니다.
예를 들어 DATE 값 `20260230`은 `20260302`로 바뀝니다.

- SSV는 `SSV:UTF-8` 헤더를 쓰며 필드 구분자는 US(0x1F), 레코드 구분자는 RS(0x1E)입니다.
  **호환성 변경**으로 `WithSSVSeparators`에 다른 문자를 지정해도 두 Java 드라이버처럼
  표준 구분자만 사용합니다. `WithSSVCodePage`는 UTF-8만 지원합니다.
- SSV에서 빈 문자열과 null은 다릅니다. Nexacro는 0x03, XPLATFORM은 0x02를
  null로 읽습니다. XPLATFORM은 비어 있는 INT 필드를 0으로 읽습니다.
- 두 제품의 SSV BLOB 파라미터와 XPLATFORM의 일반 BLOB 컬럼은 Base64 텍스트 자체의
  바이트를 반환합니다. 예를 들어 `YWJj`는 4바이트입니다. Nexacro의 BLOB 컬럼은
  이를 디코딩하여 3바이트 `abc`를 반환합니다.
- SSV와 Binary는 PlatformZlib 서명(FF AD)을 감지해 압축을 풉니다.
  압축 전후 크기 모두 `MaxDocumentBytes`로 제한하며 Binary는 최대 10 MiB입니다.
  공개 Go 인코더는 압축하지 않은 데이터를 반환합니다.

XML legacy 변형은 `WithXMLParameterValueAttribute()`와
`WithXMLVersionAttribute()`로 명시적으로 출력할 수 있으며, decoder는 두 Parameter
표현과 `ver`/`version` root attribute를 모두 읽습니다.

ConstColumn의 고정 wire 값은 `xapi:"const=market,type=STRING,value=KSE"`처럼
tag에 lexical value를 지정할 수 있습니다.

라이브러리는 순수 Go이며 cgo를 켜도 C 라이브러리를 요구하지 않습니다. conformance
어댑터(`cmd/xapi-conformance`)만 cgo 빌드에서 시스템 zlib(`zlib.h`, `-lz`)을 링크해
Java driver와 같은 PlatformZlib 압축 byte를 만듭니다. cgo 없이 빌드하면
`compress/zlib`을 쓰며, 압축 결과는 같은 내용으로 풀리지만 byte가 다를 수 있습니다.

vendor-specific protocol 변형과 release readiness 상태는 compatibility 문서와 audit에 명시적으로 기록되어 있습니다.

현재 release readiness와 미충족 기준은 [docs/release-audit.md](docs/release-audit.md)에 evidence와 함께 기록되어 있습니다.
구현 phase별 범위와 검증 결과는 [docs/phase-report.md](docs/phase-report.md)에 정리되어 있습니다.
