// Package xapihttp contains the optional net/http integration for xapi.
package xapihttp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	xapi "github.com/Clickin/xapi-go"
)

// Client sends one xapi request and decodes its response. The core xapi
// package remains independent of net/http.
type Client struct {
	HTTP    *http.Client
	Headers http.Header
}

func (c Client) Do(ctx context.Context, method, url string, src, dst any, profile xapi.Profile, options ...xapi.Option) error {
	return c.do(ctx, method, url, src, profile, options, func(r io.Reader) error {
		return xapi.Decode(r, dst, profile, options...)
	})
}

// DoXMLRows streams response rows synchronously. As in Codec.ReadXMLRows,
// the row pointer is valid only during visit. A visitor error stops the read
// and closes the response. A later parse error may follow successful visits.
func (c Client) DoXMLRows(ctx context.Context, method, url string, src, dst any, profile xapi.Profile, visit func(string, any) error, options ...xapi.Option) error {
	if visit == nil || (profile != xapi.XPlatformXML4000 && profile != xapi.XPlatformXML5000 && profile != xapi.NexacroXML4000) {
		return fmt.Errorf("xapihttp: DoXMLRows requires an XML profile and visitor")
	}
	codec, err := xapi.NewCodec(profile, options...)
	if err != nil {
		return err
	}
	return c.do(ctx, method, url, src, profile, options, func(r io.Reader) error {
		return codec.ReadXMLRows(r, dst, visit)
	})
}

func (c Client) do(ctx context.Context, method, url string, src any, profile xapi.Profile, options []xapi.Option, decode func(io.Reader) error) error {
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() { err := xapi.Encode(pw, src, profile, options...); _ = pw.CloseWithError(err) }()
	req, err := http.NewRequestWithContext(ctx, method, url, pr)
	if err != nil {
		_ = pr.Close()
		return err
	}
	req.Header.Set("Content-Type", xapi.ContentType(profile))
	for key, values := range c.Headers {
		if strings.EqualFold(key, "Content-Type") {
			continue
		}
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	resp, err := hc.Do(req)
	if err != nil {
		_ = pr.Close()
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("xapihttp: unexpected HTTP status %s", resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		if rp, e := xapi.ProfileFromContentType(ct); e != nil {
			return e
		} else if xapi.ContentType(rp) != xapi.ContentType(profile) {
			return fmt.Errorf("xapihttp: response profile %s does not match requested %s", rp, profile)
		}
	}
	return decode(resp.Body)
}
