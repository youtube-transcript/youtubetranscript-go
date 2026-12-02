package youtubetranscript

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"time"
)

const (
	maxRetryAfter = 60 * time.Second
	backoffBase   = 500 * time.Millisecond
	backoffJitter = 250 * time.Millisecond
)

type request struct {
	method string
	path   string // already path-escaped
	query  url.Values
	body   any
	header map[string]string
	// retry enables automatic retries (GET, DELETE, and POST /v1/transcript
	// carrying an Idempotency-Key).
	retry bool
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// do sends the request, retrying retryable failures when req.retry is set.
func (c *Client) do(ctx context.Context, req *request) (*response, error) {
	var payload []byte
	if req.body != nil {
		b, err := json.Marshal(req.body)
		if err != nil {
			return nil, localError("INVALID_REQUEST", "cannot encode request body: "+err.Error())
		}
		payload = b
	}
	for attempt := 0; ; attempt++ {
		resp, err := c.once(ctx, req, payload)
		if err == nil {
			return resp, nil
		}
		var apiErr *Error
		if !req.retry || attempt >= c.maxRetries || !errors.As(err, &apiErr) || !apiErr.Retryable {
			return nil, err
		}
		if serr := c.sleep(ctx, retryDelay(apiErr, attempt)); serr != nil {
			return nil, contextError(serr)
		}
	}
}

// retryDelay is Retry-After (capped at 60s) or 0.5s * 2^attempt plus 0-250ms jitter.
func retryDelay(e *Error, attempt int) time.Duration {
	if e.RetryAfter > 0 {
		return min(e.RetryAfter, maxRetryAfter)
	}
	d := backoffBase << attempt
	return d + time.Duration(rand.Int64N(int64(backoffJitter)))
}

func (c *Client) once(ctx context.Context, req *request, payload []byte) (*response, error) {
	if err := ctx.Err(); err != nil {
		return nil, contextError(err)
	}
	target := c.baseURL + req.path
	if len(req.query) > 0 {
		target += "?" + req.query.Encode()
	}
	rctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	hreq, err := http.NewRequestWithContext(rctx, req.method, target, body)
	if err != nil {
		return nil, localError("INVALID_REQUEST", "cannot build request: "+err.Error())
	}
	hreq.Header.Set("Authorization", "Bearer "+c.apiKey)
	hreq.Header.Set("User-Agent", userAgent)
	hreq.Header.Set("Accept", "application/json")
	if payload != nil {
		hreq.Header.Set("Content-Type", "application/json")
	}
	for k, v := range req.header {
		hreq.Header.Set(k, v)
	}

	hresp, err := c.httpClient.Do(hreq)
	if err != nil {
		return nil, c.transportError(ctx, rctx, err)
	}
	defer hresp.Body.Close()
	data, err := io.ReadAll(hresp.Body)
	if err != nil {
		return nil, c.transportError(ctx, rctx, err)
	}
	if hresp.StatusCode < 200 || hresp.StatusCode >= 300 {
		return nil, newHTTPError(hresp.StatusCode, hresp.Header, data)
	}
	return &response{status: hresp.StatusCode, header: hresp.Header, body: data}, nil
}

// transportError classifies a failure of the HTTP round trip.
func (c *Client) transportError(ctx, rctx context.Context, err error) *Error {
	if cerr := ctx.Err(); cerr != nil {
		return contextError(cerr)
	}
	if errors.Is(rctx.Err(), context.DeadlineExceeded) {
		return &Error{
			Code:    "TIMEOUT",
			Message: fmt.Sprintf("request timed out after %s", c.timeout),
			cause:   err,
		}
	}
	return &Error{Code: "NETWORK_ERROR", Message: err.Error(), Retryable: true, cause: err}
}

// contextError converts the caller's context failure.
func contextError(err error) *Error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: "TIMEOUT", Message: "context deadline exceeded", cause: err}
	}
	return &Error{Code: "CANCELED", Message: "context canceled", cause: err}
}

// decode unmarshals a JSON body into out.
func decode(resp *response, out any) error {
	if err := json.Unmarshal(resp.body, out); err != nil {
		return &Error{
			Status:    resp.status,
			Code:      "INVALID_RESPONSE",
			Message:   "cannot decode response: " + err.Error(),
			RequestID: resp.header.Get("X-Request-Id"),
			cause:     err,
		}
	}
	return nil
}

// newIdempotencyKey returns a random UUID v4.
func newIdempotencyKey() string {
	var b [16]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		// crypto/rand does not fail on supported platforms; fall back to math/rand.
		for i := range b {
			b[i] = byte(rand.IntN(256))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
