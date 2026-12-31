package xapihttp

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	xapi "github.com/Clickin/xapi-go"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientStreamsRoundTrip(t *testing.T) {
	type row struct {
		ID int `xapi:"col=id,type=INT"`
	}
	type msg struct {
		Rows []row `xapi:"dataset=rows"`
	}
	hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Content-Type") == "" {
			t.Error("missing content type")
		}
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Errorf("missing custom header: %q", r.Header.Get("Authorization"))
		}
		b, _ := io.ReadAll(r.Body)
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(b)))}, nil
	})}
	var got msg
	if err := (Client{HTTP: hc, Headers: http.Header{"Authorization": {"Bearer test"}}}).Do(context.Background(), http.MethodPost, "http://xapi.test", msg{Rows: []row{{ID: 4}}}, &got, xapi.NexacroJSON10); err != nil {
		t.Fatal(err)
	}
	if got.Rows[0].ID != 4 {
		t.Fatalf("%#v", got)
	}
}

func TestClientHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	err := (Client{HTTP: hc}).Do(ctx, http.MethodPost, "http://xapi.test", struct{}{}, &struct{}{}, xapi.NexacroJSON10)
	if err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("unexpected cancellation error: %v", err)
	}
}

func TestClientReturnsMalformedResponse(t *testing.T) {
	hc := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("not-json"))}, nil
	})}
	if err := (Client{HTTP: hc}).Do(context.Background(), http.MethodPost, "http://xapi.test", struct{}{}, &struct{}{}, xapi.NexacroJSON10); err == nil {
		t.Fatal("malformed response accepted")
	}
}

func TestClientAcceptsXMLProfileContentType(t *testing.T) {
	type row struct {
		ID int `xapi:"col=id,type=INT"`
	}
	type msg struct {
		Rows []row `xapi:"dataset=rows"`
	}
	hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: http.Header{"Content-Type": {"application/xml; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
	})}
	var out msg
	if err := (Client{HTTP: hc}).Do(context.Background(), http.MethodPost, "http://xapi.test", msg{Rows: []row{{ID: 7}}}, &out, xapi.XPlatformXML4000); err != nil {
		t.Fatal(err)
	}
	if len(out.Rows) != 1 || out.Rows[0].ID != 7 {
		t.Fatalf("%#v", out)
	}
}
func TestClientClosesRequestPipeOnNon2xx(t *testing.T) {
	hc := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 500, Status: "500 Server Error", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("error"))}, nil
	})}
	err := (Client{HTTP: hc}).Do(context.Background(), http.MethodPost, "http://xapi.test", struct{}{}, &struct{}{}, xapi.NexacroJSON10)
	if err == nil || !strings.Contains(err.Error(), "unexpected HTTP status") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestClientRejectsWrongResponseFormat(t *testing.T) {
	hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/plain"}}, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	err := (Client{HTTP: hc}).Do(context.Background(), http.MethodPost, "http://xapi.test", struct{}{}, &struct{}{}, xapi.NexacroXML4000)
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("wrong response format: %v", err)
	}
}

func TestDoXMLRowsStopsBeforeEOF(t *testing.T) {
	type row struct {
		ID int `xapi:"col=id,type=INT"`
	}
	var dst struct {
		Rows []row `xapi:"dataset=rows"`
	}
	pr, pw := io.Pipe()
	defer pw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { pw.CloseWithError(ctx.Err()) })
	defer stop()
	client := Client{HTTP: &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		if _, err := io.Copy(io.Discard, req.Body); err != nil {
			return nil, err
		}
		go io.WriteString(pw, `<Root><Dataset id="rows"><ColumnInfo><Column id="id" type="INT"/></ColumnInfo><Rows><Row><Col id="id">123</Col></Row>`)
		return &http.Response{StatusCode: 200, Body: pr}, nil
	})}}
	calls := 0
	err := client.DoXMLRows(ctx, http.MethodPost, "http://xapi.test", struct{}{}, &dst, xapi.XPlatformXML5000, func(ds string, v any) error {
		calls++
		if ds != "rows" || v.(*row).ID != 123 {
			t.Fatalf("unexpected row %v", v)
		}
		return io.ErrUnexpectedEOF
	})
	if err != io.ErrUnexpectedEOF || calls != 1 || dst.Rows != nil {
		t.Fatalf("got %v, %d visits, dst=%v", err, calls, dst)
	}
	if _, err := pw.Write([]byte("x")); err != io.ErrClosedPipe {
		t.Fatalf("body not closed: %v", err)
	}
}
