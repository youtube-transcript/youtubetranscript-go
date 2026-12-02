package youtubetranscript

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "ytt_testkey"

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func newTestClient(t *testing.T, srv *httptest.Server, opts ...Option) *Client {
	t.Helper()
	all := append([]Option{WithAPIKey(testKey), WithBaseURL(srv.URL)}, opts...)
	c, err := NewClient(all...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// recordSleeps replaces the client's sleep so retries run instantly.
func recordSleeps(c *Client) *[]time.Duration {
	var mu sync.Mutex
	var got []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		got = append(got, d)
		mu.Unlock()
		return ctx.Err()
	}
	return &got
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func apiError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("X-Request-Id", "req_123")
	writeJSON(w, status, `{"error":{"code":"`+code+`","message":"boom"}}`)
}

func asAPIError(t *testing.T, err error) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("want *Error, got %T: %v", err, err)
	}
	return e
}

// ---------- construction ----------

func TestNewClientRequiresKey(t *testing.T) {
	t.Setenv("YTT_API_KEY", "")
	c, err := NewClient()
	if c != nil {
		t.Fatal("client should be nil")
	}
	e := asAPIError(t, err)
	if e.Code != "API_KEY_REQUIRED" || e.Status != 0 {
		t.Fatalf("got %+v", e)
	}
}

func TestNewClientEnvAndBaseURL(t *testing.T) {
	t.Setenv("YTT_API_KEY", "ytt_env")
	t.Setenv("YTT_BASE_URL", "http://example.test///")
	c, err := NewClient()
	if err != nil {
		t.Fatal(err)
	}
	if c.apiKey != "ytt_env" || c.baseURL != "http://example.test" {
		t.Fatalf("apiKey=%q baseURL=%q", c.apiKey, c.baseURL)
	}
	if c.timeout != 60*time.Second || c.maxRetries != 2 {
		t.Fatalf("defaults: timeout=%v maxRetries=%d", c.timeout, c.maxRetries)
	}

	// Explicit options win over the environment.
	c, _ = NewClient(WithAPIKey("ytt_arg"), WithBaseURL("http://other.test/"), WithMaxRetries(0), WithTimeout(time.Second))
	if c.apiKey != "ytt_arg" || c.baseURL != "http://other.test" || c.maxRetries != 0 || c.timeout != time.Second {
		t.Fatalf("got %+v", c)
	}

	t.Setenv("YTT_BASE_URL", "")
	c, _ = NewClient()
	if c.baseURL != DefaultBaseURL {
		t.Fatalf("baseURL=%q", c.baseURL)
	}
}

// ---------- headers ----------

func TestHeaders(t *testing.T) {
	var gotGet, gotPost http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			gotGet = r.Header.Clone()
			writeJSON(w, 200, `{"credits":{"available":5}}`)
		case http.MethodPost:
			gotPost = r.Header.Clone()
			writeJSON(w, 200, `{"status":"success","language":"en","format":"json"}`)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv)

	if _, err := c.Account.Usage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotGet.Get("Authorization") != "Bearer "+testKey {
		t.Errorf("Authorization = %q", gotGet.Get("Authorization"))
	}
	if gotGet.Get("User-Agent") != "youtubetranscript-net-go/0.1.0" {
		t.Errorf("User-Agent = %q", gotGet.Get("User-Agent"))
	}
	if gotGet.Get("Accept") != "application/json" {
		t.Errorf("Accept = %q", gotGet.Get("Accept"))
	}
	if gotGet.Get("Content-Type") != "" {
		t.Errorf("GET must not send Content-Type, got %q", gotGet.Get("Content-Type"))
	}

	if _, err := c.Transcripts.Submit(context.Background(), "jNQXAC9IVRw", nil); err != nil {
		t.Fatal(err)
	}
	if gotPost.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q", gotPost.Get("Content-Type"))
	}
	if !uuidV4.MatchString(gotPost.Get("Idempotency-Key")) {
		t.Errorf("Idempotency-Key = %q", gotPost.Get("Idempotency-Key"))
	}
}

// ---------- error mapping ----------

func TestErrorMapping(t *testing.T) {
	t.Run("json error body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Request-Id", "req_abc")
			writeJSON(w, 404, `{"error":{"code":"LANGUAGE_NOT_AVAILABLE","message":"no fr","availableLanguages":["en","de"]}}`)
		}))
		defer srv.Close()
		_, err := newTestClient(t, srv).Transcripts.Info(context.Background(), "x")
		e := asAPIError(t, err)
		if e.Status != 404 || e.Code != "LANGUAGE_NOT_AVAILABLE" || e.Message != "no fr" || e.RequestID != "req_abc" {
			t.Fatalf("got %+v", e)
		}
		if e.Retryable || e.RetryAfter != 0 {
			t.Fatalf("404 must not be retryable: %+v", e)
		}
		langs, _ := e.Details["availableLanguages"].([]any)
		if len(langs) != 2 {
			t.Fatalf("details = %v", e.Details)
		}
	})

	t.Run("429 with Retry-After", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "7")
			apiError(w, 429, "RATE_LIMITED")
		}))
		defer srv.Close()
		_, err := newTestClient(t, srv, WithMaxRetries(0)).Account.Usage(context.Background())
		e := asAPIError(t, err)
		if e.Status != 429 || e.Code != "RATE_LIMITED" || !e.Retryable || e.RetryAfter != 7*time.Second {
			t.Fatalf("got %+v", e)
		}
	})

	t.Run("non-json 502", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(502)
			_, _ = io.WriteString(w, "<html>bad gateway</html>")
		}))
		defer srv.Close()
		_, err := newTestClient(t, srv, WithMaxRetries(0)).Account.Usage(context.Background())
		e := asAPIError(t, err)
		if e.Status != 502 || e.Code != "HTTP_502" || !e.Retryable {
			t.Fatalf("got %+v", e)
		}
	})

	t.Run("non-json 400 is not retryable", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(400)
		}))
		defer srv.Close()
		_, err := newTestClient(t, srv).Account.Usage(context.Background())
		e := asAPIError(t, err)
		if e.Code != "HTTP_400" || e.Retryable {
			t.Fatalf("got %+v", e)
		}
	})

	t.Run("network error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := srv.URL
		srv.Close()
		c, _ := NewClient(WithAPIKey(testKey), WithBaseURL(url), WithMaxRetries(0))
		_, err := c.Account.Usage(context.Background())
		e := asAPIError(t, err)
		if e.Code != "NETWORK_ERROR" || e.Status != 0 || !e.Retryable || errors.Unwrap(e) == nil {
			t.Fatalf("got %+v", e)
		}
	})

	t.Run("request timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		}))
		defer srv.Close()
		c := newTestClient(t, srv, WithTimeout(50*time.Millisecond))
		start := time.Now()
		_, err := c.Account.Usage(context.Background())
		e := asAPIError(t, err)
		if e.Code != "TIMEOUT" || e.Retryable {
			t.Fatalf("got %+v", e)
		}
		if time.Since(start) > time.Second {
			t.Fatalf("timeout took %v (should not retry)", time.Since(start))
		}
	})

	t.Run("caller cancel", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		defer srv.Close()
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(30*time.Millisecond, cancel)
		_, err := newTestClient(t, srv).Account.Usage(ctx)
		e := asAPIError(t, err)
		if e.Code != "CANCELED" || !errors.Is(err, context.Canceled) {
			t.Fatalf("got %+v", e)
		}
	})

	t.Run("error string", func(t *testing.T) {
		e := &Error{Status: 400, Code: "INVALID_VIDEO", Message: "bad", RequestID: "r1"}
		if got := e.Error(); !strings.Contains(got, "INVALID_VIDEO") || !strings.Contains(got, "400") || !strings.Contains(got, "r1") {
			t.Fatalf("Error() = %q", got)
		}
	})
}

// ---------- retry rules ----------

func TestGetRetries(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= 2 {
			apiError(w, 503, "UNAVAILABLE")
			return
		}
		writeJSON(w, 200, `{"credits":{"available":3}}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	sleeps := recordSleeps(c)

	u, err := c.Account.Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.Credits.Available != 3 || n.Load() != 3 {
		t.Fatalf("available=%d calls=%d", u.Credits.Available, n.Load())
	}
	if len(*sleeps) != 2 {
		t.Fatalf("sleeps = %v", *sleeps)
	}
	// 0.5s * 2^n plus 0-250ms jitter.
	if d := (*sleeps)[0]; d < 500*time.Millisecond || d >= 750*time.Millisecond {
		t.Errorf("first backoff %v", d)
	}
	if d := (*sleeps)[1]; d < time.Second || d >= 1250*time.Millisecond {
		t.Errorf("second backoff %v", d)
	}
}

func TestGetGivesUpAfterMaxRetries(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		apiError(w, 500, "INTERNAL")
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithMaxRetries(2))
	recordSleeps(c)
	_, err := c.Account.Usage(context.Background())
	e := asAPIError(t, err)
	if e.Status != 500 || n.Load() != 3 {
		t.Fatalf("status=%d calls=%d", e.Status, n.Load())
	}
}

func TestMaxRetriesZero(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		apiError(w, 500, "INTERNAL")
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithMaxRetries(0))
	recordSleeps(c)
	_, _ = c.Account.Usage(context.Background())
	if n.Load() != 1 {
		t.Fatalf("calls = %d", n.Load())
	}
}

func TestClientErrorsAreNotRetried(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		apiError(w, 401, "INVALID_API_KEY")
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	recordSleeps(c)
	_, err := c.Account.Usage(context.Background())
	if e := asAPIError(t, err); e.Code != "INVALID_API_KEY" || n.Load() != 1 {
		t.Fatalf("code=%s calls=%d", e.Code, n.Load())
	}
}

func TestRetryAfterIsHonouredAndCapped(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch n.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "3")
			apiError(w, 429, "RATE_LIMITED")
		case 2:
			w.Header().Set("Retry-After", "120")
			apiError(w, 429, "RATE_LIMITED")
		default:
			writeJSON(w, 200, `{}`)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	sleeps := recordSleeps(c)
	if _, err := c.Account.Usage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*sleeps) != 2 || (*sleeps)[0] != 3*time.Second || (*sleeps)[1] != 60*time.Second {
		t.Fatalf("sleeps = %v", *sleeps)
	}
}

func TestNetworkErrorIsRetried(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			// Drop the connection without a response.
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
			return
		}
		writeJSON(w, 200, `{"credits":{"available":1}}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	recordSleeps(c)
	u, err := c.Account.Usage(context.Background())
	if err != nil || u.Credits.Available != 1 || n.Load() != 2 {
		t.Fatalf("err=%v calls=%d", err, n.Load())
	}
}

func TestDeleteIsRetried(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/v1/library/batches/b1" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if n.Add(1) == 1 {
			apiError(w, 500, "INTERNAL")
			return
		}
		writeJSON(w, 200, `{"removed":true}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	recordSleeps(c)
	res, err := c.Batches.Delete(context.Background(), "b1")
	if err != nil || !res.Removed || n.Load() != 2 {
		t.Fatalf("err=%v res=%+v calls=%d", err, res, n.Load())
	}
}

func TestTranscriptPostRetriesWithSameIdempotencyKey(t *testing.T) {
	var mu sync.Mutex
	var keys []string
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		bodies = append(bodies, string(b))
		n := len(keys)
		mu.Unlock()
		if n < 3 {
			apiError(w, 502, "UNAVAILABLE")
			return
		}
		writeJSON(w, 200, `{"status":"success","language":"en","format":"json"}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	recordSleeps(c)
	res, err := c.Transcripts.Submit(context.Background(), "jNQXAC9IVRw", nil)
	if err != nil || !res.Done() {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	if len(keys) != 3 {
		t.Fatalf("calls = %d", len(keys))
	}
	if keys[0] == "" || keys[0] != keys[1] || keys[1] != keys[2] {
		t.Fatalf("keys differ: %v", keys)
	}
	if bodies[0] != bodies[2] {
		t.Fatalf("bodies differ: %v", bodies)
	}

	// A second call generates a new key.
	_, _ = c.Transcripts.Submit(context.Background(), "jNQXAC9IVRw", nil)
	if keys[len(keys)-1] == keys[0] {
		t.Fatal("the key must be fresh per call")
	}
}

func TestBatchPostsAreNeverRetried(t *testing.T) {
	var creates, retries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/batch":
			creates.Add(1)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/batch/b1/retry":
			retries.Add(1)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		apiError(w, 500, "INTERNAL")
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	sleeps := recordSleeps(c)

	_, err := c.Batches.Create(context.Background(), &BatchCreateOptions{Items: []string{"a"}})
	if e := asAPIError(t, err); e.Status != 500 {
		t.Fatal(e)
	}
	_, err = c.Batches.Retry(context.Background(), "b1")
	if e := asAPIError(t, err); e.Status != 500 {
		t.Fatal(e)
	}
	if creates.Load() != 1 || retries.Load() != 1 || len(*sleeps) != 0 {
		t.Fatalf("creates=%d retries=%d sleeps=%v", creates.Load(), retries.Load(), *sleeps)
	}
}

// ---------- transcripts ----------

const successBody = `{"status":"success","jobId":"j1","cached":false,"language":"en","format":"json","lengthSeconds":19,"lengthText":"0:19","futureField":1,
"transcript":{"platform":"youtube","externalId":"jNQXAC9IVRw","lang":"en","origin":"original","title":"Me at the zoo","channel":"jawed","durationSec":19,
"segments":[{"text":"hello","start":1.2,"duration":2.5},{"text":"world","start":3.7,"duration":1}]}}`

func TestGetSuccessImmediately(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/transcript" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		writeJSON(w, 200, successBody)
	}))
	defer srv.Close()
	res, err := newTestClient(t, srv).Transcripts.Get(context.Background(), "https://youtu.be/jNQXAC9IVRw", &GetOptions{
		Language: "en", Format: "json", IncludeTimestamp: Bool(false), SendMetadata: Bool(true), ConfirmCredits: Bool(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if body["url"] != "https://youtu.be/jNQXAC9IVRw" || body["waitMs"] != float64(10000) || body["language"] != "en" ||
		body["includeTimestamp"] != false || body["sendMetadata"] != true || body["confirmCredits"] != true {
		t.Fatalf("request body = %v", body)
	}
	if res.Status != "success" || res.JobID != "j1" || res.Language != "en" || res.Format != "json" || res.LengthSeconds != 19 || res.LengthText != "0:19" {
		t.Fatalf("res = %+v", res)
	}
	tr := res.Transcript
	if tr == nil || tr.Title != "Me at the zoo" || tr.ExternalID != "jNQXAC9IVRw" || len(tr.Segments) != 2 || tr.Segments[0].Start != 1.2 || tr.Segments[0].Duration != 2.5 {
		t.Fatalf("transcript = %+v", tr)
	}
	if !strings.Contains(string(res.Raw), "futureField") {
		t.Fatal("Raw must keep unmodelled fields")
	}
}

func TestGetOmitsUnsetOptions(t *testing.T) {
	var raw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw = string(b)
		writeJSON(w, 200, successBody)
	}))
	defer srv.Close()
	if _, err := newTestClient(t, srv).Transcripts.Get(context.Background(), "jNQXAC9IVRw", nil); err != nil {
		t.Fatal(err)
	}
	if raw != `{"url":"jNQXAC9IVRw","waitMs":10000}` {
		t.Fatalf("body = %s", raw)
	}
}

func TestSubmitPassesWaitMsAndReturnsJob(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		writeJSON(w, 202, `{"status":"processing","jobId":"j9","stage":"asr"}`)
	}))
	defer srv.Close()
	res, err := newTestClient(t, srv).Transcripts.Submit(context.Background(), "jNQXAC9IVRw", &SubmitOptions{WaitMs: Int(0)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "processing" || res.JobID != "j9" || res.Stage != "asr" || res.Done() {
		t.Fatalf("res = %+v", res)
	}
	if v, ok := body["waitMs"]; !ok || v != float64(0) {
		t.Fatalf("waitMs = %v (present=%v)", v, ok)
	}
}

func TestGetPolls202ToSuccess(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/transcript":
			writeJSON(w, 202, `{"status":"pending","jobId":"job-1","stage":"queued"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/transcript/job/job-1":
			if polls.Add(1) < 3 {
				writeJSON(w, 200, `{"status":"processing","jobId":"job-1"}`)
				return
			}
			writeJSON(w, 200, successBody)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	res, err := newTestClient(t, srv).Transcripts.Get(context.Background(), "jNQXAC9IVRw", &GetOptions{PollInterval: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Done() || polls.Load() != 3 {
		t.Fatalf("done=%v polls=%d", res.Done(), polls.Load())
	}
}

func TestGetFailedJob(t *testing.T) {
	for name, tc := range map[string]struct {
		job  string
		code string
	}{
		"with code":    {`{"status":"failed","jobId":"job-1","error":{"code":"NO_TRANSCRIPT","message":"no captions"}}`, "NO_TRANSCRIPT"},
		"without code": {`{"status":"failed","jobId":"job-1"}`, "TRANSCRIPT_FAILED"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					writeJSON(w, 202, `{"status":"pending","jobId":"job-1"}`)
					return
				}
				writeJSON(w, 200, tc.job)
			}))
			defer srv.Close()
			_, err := newTestClient(t, srv).Transcripts.Get(context.Background(), "jNQXAC9IVRw", &GetOptions{PollInterval: 5 * time.Millisecond})
			e := asAPIError(t, err)
			if e.Code != tc.code || e.JobID != "job-1" || e.Retryable {
				t.Fatalf("got %+v", e)
			}
		})
	}
}

func TestGetPollingTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			writeJSON(w, 202, `{"status":"pending","jobId":"job-slow"}`)
			return
		}
		writeJSON(w, 200, `{"status":"processing","jobId":"job-slow"}`)
	}))
	defer srv.Close()
	start := time.Now()
	_, err := newTestClient(t, srv).Transcripts.Get(context.Background(), "jNQXAC9IVRw", &GetOptions{Timeout: 80 * time.Millisecond, PollInterval: 10 * time.Millisecond})
	e := asAPIError(t, err)
	if e.Code != "TIMEOUT" || e.JobID != "job-slow" || e.Status != 0 {
		t.Fatalf("got %+v", e)
	}
	if el := time.Since(start); el < 70*time.Millisecond || el > time.Second {
		t.Fatalf("elapsed %v", el)
	}
}

func TestGetPollingContinuesAfter429(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			writeJSON(w, 202, `{"status":"pending","jobId":"job-1"}`)
			return
		}
		if polls.Add(1) <= 4 {
			w.Header().Set("Retry-After", "2")
			apiError(w, 429, "RATE_LIMITED")
			return
		}
		writeJSON(w, 200, successBody)
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithMaxRetries(0)) // 429 reaches the poll loop
	var mu sync.Mutex
	var sleeps []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		sleeps = append(sleeps, d)
		mu.Unlock()
		return nil
	}
	res, err := c.Transcripts.Get(context.Background(), "jNQXAC9IVRw", &GetOptions{PollInterval: time.Second})
	if err != nil || !res.Done() {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	if polls.Load() != 5 {
		t.Fatalf("polls = %d", polls.Load())
	}
	// 4 rate limited polls each wait Retry-After (2s) after the regular 1s poll sleep.
	twos := 0
	for _, d := range sleeps {
		if d == 2*time.Second {
			twos++
		}
	}
	if twos != 4 {
		t.Fatalf("sleeps = %v", sleeps)
	}
}

func TestGetErrorFromPostIsReturned(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiError(w, 400, "INVALID_VIDEO")
	}))
	defer srv.Close()
	_, err := newTestClient(t, srv).Transcripts.Get(context.Background(), "xxxxxxxxxxx", nil)
	e := asAPIError(t, err)
	if e.Code != "INVALID_VIDEO" || e.Status != 400 || e.RequestID != "req_123" {
		t.Fatalf("got %+v", e)
	}
}

func TestJobAndInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/transcript/job/job-1":
			writeJSON(w, 200, `{"status":"processing","jobId":"job-1","stage":"asr","asrProcessedSec":12.5}`)
		case "/v1/transcript/info":
			if r.URL.Query().Get("url") != "https://www.youtube.com/watch?v=jNQXAC9IVRw" {
				t.Errorf("url = %q", r.URL.Query().Get("url"))
			}
			writeJSON(w, 200, `{"platform":"youtube","externalId":"jNQXAC9IVRw","title":"Me at the zoo","lengthSeconds":19,"availableLanguages":["en"],"captionTracks":[{"lang":"en","autoGenerated":false}],"chapters":[{"title":"a","start":0}]}`)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	job, err := c.Transcripts.Job(context.Background(), "job-1")
	if err != nil || job.Status != "processing" || job.Stage != "asr" {
		t.Fatalf("err=%v job=%+v", err, job)
	}
	info, err := c.Transcripts.Info(context.Background(), "https://www.youtube.com/watch?v=jNQXAC9IVRw")
	if err != nil || info.Title != "Me at the zoo" || info.LengthSeconds != 19 || len(info.AvailableLanguages) != 1 || info.CaptionTracks[0].Lang != "en" || len(info.Chapters) != 1 {
		t.Fatalf("err=%v info=%+v", err, info)
	}
}

func TestListDownloadDelete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/v1/library/transcripts":
			if q.Get("q") != "zoo" || q.Get("lang") != "en" || q.Get("sort") != "title" || q.Get("page") != "2" || q.Get("pageSize") != "5" {
				t.Errorf("query = %v", q)
			}
			writeJSON(w, 200, `{"transcripts":[{"externalId":"jNQXAC9IVRw","title":"Me at the zoo","words":40}],"total":1,"page":2,"pageSize":5,"langs":["en"]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/library/transcripts/youtube/jNQXAC9IVRw/download":
			if q.Get("language") != "en" {
				t.Errorf("language = %q", q.Get("language"))
			}
			switch q.Get("format") {
			case "srt":
				_, _ = io.WriteString(w, "1\n00:00:01,000 --> 00:00:02,000\nhi\n")
			case "txt":
				_, _ = io.WriteString(w, "hi")
			case "json":
				_, _ = io.WriteString(w, `{"a":1}`)
			default:
				t.Errorf("format = %q", q.Get("format"))
			}
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/library/transcripts/youtube/jNQXAC9IVRw":
			if q.Get("language") != "fr" {
				t.Errorf("language = %q", q.Get("language"))
			}
			writeJSON(w, 200, `{"removed":true}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	ctx := context.Background()

	list, err := c.Transcripts.List(ctx, &ListOptions{Q: "zoo", Lang: "en", Sort: "title", Page: 2, PageSize: 5})
	if err != nil || list.Total != 1 || list.Transcripts[0].Title != "Me at the zoo" || list.Transcripts[0].Words != 40 || list.PageSize != 5 {
		t.Fatalf("err=%v list=%+v", err, list)
	}
	srt, err := c.Transcripts.Download(ctx, "jNQXAC9IVRw", &DownloadOptions{Format: "srt", Language: "en"})
	if err != nil || !strings.Contains(srt, "-->") {
		t.Fatalf("err=%v srt=%q", err, srt)
	}
	txt, _ := c.Transcripts.Download(ctx, "jNQXAC9IVRw", &DownloadOptions{Language: "en"}) // default txt
	if txt != "hi" {
		t.Fatalf("txt = %q", txt)
	}
	js, _ := c.Transcripts.Download(ctx, "jNQXAC9IVRw", &DownloadOptions{Format: "json", Language: "en"})
	if js != `{"a":1}` {
		t.Fatalf("json = %q", js)
	}
	rm, err := c.Transcripts.Delete(ctx, "jNQXAC9IVRw", &DeleteOptions{Language: "fr"})
	if err != nil || !rm.Removed {
		t.Fatalf("err=%v rm=%+v", err, rm)
	}
}

func TestListWithoutOptionsSendsNoQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			t.Errorf("query = %q", r.URL.RawQuery)
		}
		writeJSON(w, 200, `{"transcripts":[],"total":0,"page":1,"pageSize":24,"langs":[]}`)
	}))
	defer srv.Close()
	if _, err := newTestClient(t, srv).Transcripts.List(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

// ---------- batches ----------

func TestBatchCreateValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("no request must be sent")
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	for name, opts := range map[string]*BatchCreateOptions{
		"nil":           nil,
		"empty":         {},
		"empty items":   {Items: []string{}},
		"items+channel": {Items: []string{"a"}, Channel: "@x"},
		"all three":     {Items: []string{"a"}, Playlist: "p", Channel: "@x"},
		"playlist+chan": {Playlist: "p", Channel: "@x"},
	} {
		_, err := c.Batches.Create(context.Background(), opts)
		e := asAPIError(t, err)
		if e.Code != "INVALID_REQUEST" || e.Status != 0 {
			t.Errorf("%s: got %+v", name, e)
		}
	}
}

func TestBatchCreateBody(t *testing.T) {
	var raw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw = string(b)
		if r.Header.Get("Idempotency-Key") != "" {
			t.Error("batch create must not send Idempotency-Key")
		}
		writeJSON(w, 202, `{"batch":{"id":"b1","status":"pending","counts":{"total":2,"pending":2}}}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	b, err := c.Batches.Create(context.Background(), &BatchCreateOptions{Items: []string{"u1", "u2"}, Language: "en", Name: "n"})
	if err != nil || b.ID != "b1" || b.Counts.Total != 2 {
		t.Fatalf("err=%v b=%+v", err, b)
	}
	if raw != `{"items":[{"url":"u1"},{"url":"u2"}],"language":"en","name":"n"}` {
		t.Fatalf("body = %s", raw)
	}
	_, _ = c.Batches.Create(context.Background(), &BatchCreateOptions{Playlist: "PL1", Limit: 10})
	if raw != `{"playlist":"PL1","limit":10}` {
		t.Fatalf("body = %s", raw)
	}
}

func TestBatchGetWaitExportRetry(t *testing.T) {
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/batch/b1":
			n := gets.Add(1)
			if q.Get("maxResults") == "10" && q.Get("pageToken") == "tok" {
				writeJSON(w, 200, `{"batch":{"id":"b1","status":"processing"},"items":[{"externalId":"v1","status":"success","words":3}],"nextPageToken":"next"}`)
				return
			}
			status := "processing"
			if n >= 4 {
				status = "completed"
			}
			writeJSON(w, 200, `{"batch":{"id":"b1","status":"`+status+`"},"items":[]}`)
		case r.URL.Path == "/v1/batch/b1/export":
			if q.Get("format") != "zip" && q.Get("format") != "csv" {
				t.Errorf("format = %q", q.Get("format"))
			}
			if q.Get("format") == "csv" && (q.Get("files") != "srt" || q.Get("timestamps") != "false") {
				t.Errorf("query = %v", q)
			}
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write([]byte("PK\x03\x04binary\x00data"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/batch/b1/retry":
			writeJSON(w, 200, `{"batch":{"id":"b1","status":"processing"},"retried":2,"credits":4}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	ctx := context.Background()

	page, err := c.Batches.Get(ctx, "b1", &BatchGetOptions{MaxResults: 10, PageToken: "tok"})
	if err != nil || page.NextPageToken != "next" || len(page.Items) != 1 || page.Items[0].Words != 3 {
		t.Fatalf("err=%v page=%+v", err, page)
	}
	gets.Store(0)
	done, err := c.Batches.Wait(ctx, "b1", &BatchWaitOptions{PollInterval: 5 * time.Millisecond, Timeout: 5 * time.Second})
	if err != nil || done.Batch.Status != "completed" || gets.Load() != 4 {
		t.Fatalf("err=%v done=%+v gets=%d", err, done, gets.Load())
	}
	zip, err := c.Batches.Export(ctx, "b1", nil)
	if err != nil || !strings.HasPrefix(string(zip), "PK") || !strings.HasSuffix(string(zip), "\x00data") {
		t.Fatalf("err=%v zip=%q", err, zip)
	}
	if _, err := c.Batches.Export(ctx, "b1", &BatchExportOptions{Format: "csv", Files: "srt", Timestamps: Bool(false)}); err != nil {
		t.Fatal(err)
	}
	rr, err := c.Batches.Retry(ctx, "b1")
	if err != nil || rr.Retried != 2 || rr.Credits != 4 || rr.Batch.ID != "b1" {
		t.Fatalf("err=%v rr=%+v", err, rr)
	}
}

func TestBatchWaitFailedStatusAndTimeout(t *testing.T) {
	status := "failed"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, `{"batch":{"id":"b1","status":"`+status+`"},"items":[]}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	d, err := c.Batches.Wait(context.Background(), "b1", &BatchWaitOptions{PollInterval: 5 * time.Millisecond})
	if err != nil || d.Batch.Status != "failed" {
		t.Fatalf("err=%v d=%+v", err, d)
	}

	status = "processing"
	_, err = c.Batches.Wait(context.Background(), "b1", &BatchWaitOptions{Timeout: 60 * time.Millisecond, PollInterval: 10 * time.Millisecond})
	if e := asAPIError(t, err); e.Code != "TIMEOUT" {
		t.Fatalf("got %+v", e)
	}
}

func TestBatchWaitRidesOut429(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= 2 {
			w.Header().Set("Retry-After", "1")
			apiError(w, 429, "RATE_LIMITED")
			return
		}
		writeJSON(w, 200, `{"batch":{"id":"b1","status":"completed"},"items":[]}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithMaxRetries(0))
	sleeps := recordSleeps(c)
	d, err := c.Batches.Wait(context.Background(), "b1", nil)
	if err != nil || d.Batch.Status != "completed" {
		t.Fatalf("err=%v d=%+v", err, d)
	}
	if len(*sleeps) != 2 || (*sleeps)[0] != time.Second {
		t.Fatalf("sleeps = %v", *sleeps)
	}
}

// ---------- account ----------

func TestUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/usage" {
			t.Errorf("path = %s", r.URL.Path)
		}
		writeJSON(w, 200, `{"credits":{"balance":10,"freeToday":{"limit":3,"used":1,"remaining":2,"resetsAt":"2026-12-03T00:00:00Z"},"available":12,"hasPurchased":true},"batch":{"itemsPerJob":100},"limits":{"taskConcurrency":4,"activeTasks":1}}`)
	}))
	defer srv.Close()
	u, err := newTestClient(t, srv).Account.Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.Credits.Balance != 10 || u.Credits.Available != 12 || !u.Credits.HasPurchased || u.Credits.FreeToday.Remaining != 2 ||
		u.Credits.FreeToday.ResetsAt == "" || u.Batch.ItemsPerJob != 100 || u.Limits.TaskConcurrency != 4 || len(u.Raw) == 0 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestInvalidJSONResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "not json")
	}))
	defer srv.Close()
	_, err := newTestClient(t, srv).Account.Usage(context.Background())
	if e := asAPIError(t, err); e.Code != "INVALID_RESPONSE" {
		t.Fatalf("got %+v", e)
	}
}

func TestIdempotencyKeyFormat(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		k := newIdempotencyKey()
		if !uuidV4.MatchString(k) || seen[k] {
			t.Fatalf("bad or duplicate key %q", k)
		}
		seen[k] = true
	}
}

func TestParseRetryAfter(t *testing.T) {
	if d := parseRetryAfter("5"); d != 5*time.Second {
		t.Errorf("seconds: %v", d)
	}
	if d := parseRetryAfter(""); d != 0 {
		t.Errorf("empty: %v", d)
	}
	if d := parseRetryAfter("garbage"); d != 0 {
		t.Errorf("garbage: %v", d)
	}
	future := time.Now().Add(10 * time.Second).UTC().Format(http.TimeFormat)
	if d := parseRetryAfter(future); d < 8*time.Second || d > 11*time.Second {
		t.Errorf("http date: %v", d)
	}
}
