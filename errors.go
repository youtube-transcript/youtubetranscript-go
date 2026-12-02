package youtubetranscript

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Error is the single error type returned by every method of this package.
// Extract it with errors.As:
//
//	var apiErr *youtubetranscript.Error
//	if errors.As(err, &apiErr) { fmt.Println(apiErr.Code, apiErr.Status) }
type Error struct {
	// Status is the HTTP status code; 0 for errors raised locally
	// (API_KEY_REQUIRED, INVALID_REQUEST, TIMEOUT while polling, ...).
	Status int
	// Code is the server's error.code, or HTTP_<status> for non-JSON
	// responses, NETWORK_ERROR for connection failures, TIMEOUT for timeouts.
	Code string
	// Message is the human readable message.
	Message string
	// RequestID is the X-Request-Id response header, when present.
	RequestID string
	// RetryAfter is the Retry-After response header; 0 when absent.
	RetryAfter time.Duration
	// Details is the server's error object as returned (for example
	// availableLanguages, creditsRequired); nil for local errors.
	Details map[string]any
	// Retryable is true for 429, 5xx and NETWORK_ERROR.
	Retryable bool
	// JobID is set when the error belongs to a transcript job
	// (a failed job or a polling TIMEOUT).
	JobID string

	cause error
}

// Error implements the error interface.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("youtubetranscript: ")
	b.WriteString(e.Code)
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	if e.Status != 0 {
		b.WriteString(" (HTTP ")
		b.WriteString(strconv.Itoa(e.Status))
		b.WriteString(")")
	}
	if e.RequestID != "" {
		b.WriteString(" [request ")
		b.WriteString(e.RequestID)
		b.WriteString("]")
	}
	return b.String()
}

// Unwrap returns the underlying cause (for example context.Canceled), if any.
func (e *Error) Unwrap() error { return e.cause }

func localError(code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// newHTTPError maps a non-2xx response to an *Error.
func newHTTPError(status int, h http.Header, body []byte) *Error {
	e := &Error{
		Status:     status,
		Code:       fmt.Sprintf("HTTP_%d", status),
		Message:    http.StatusText(status),
		RequestID:  h.Get("X-Request-Id"),
		RetryAfter: parseRetryAfter(h.Get("Retry-After")),
		Retryable:  status == http.StatusTooManyRequests || (status >= 500 && status < 600),
	}
	if e.Message == "" {
		e.Message = "HTTP " + strconv.Itoa(status)
	}
	var env struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err == nil && env.Error != nil {
		if code, ok := env.Error["code"].(string); ok && code != "" {
			e.Code = code
		}
		if msg, ok := env.Error["message"].(string); ok && msg != "" {
			e.Message = msg
		}
		if id, ok := env.Error["jobId"].(string); ok {
			e.JobID = id
		}
		e.Details = env.Error
	}
	return e
}

// parseRetryAfter accepts delta-seconds or an HTTP date.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(v, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// asError extracts an *Error from err.
func asError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}
