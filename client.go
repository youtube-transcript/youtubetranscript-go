// Package youtubetranscript is the Go client for the YouTubeTranscript.net API.
//
//	client, err := youtubetranscript.NewClient() // reads YTT_API_KEY
//	if err != nil { log.Fatal(err) }
//	res, err := client.Transcripts.Get(ctx, "jNQXAC9IVRw", nil)
//
// Only the standard library is used.
package youtubetranscript

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	// Version is the SDK version.
	Version = "0.1.0"
	// DefaultBaseURL is used when neither WithBaseURL nor YTT_BASE_URL is set.
	DefaultBaseURL = "https://api.youtubetranscript.net"
	// DefaultTimeout is the per-request HTTP timeout.
	DefaultTimeout = 60 * time.Second
	// DefaultMaxRetries is the number of automatic retries.
	DefaultMaxRetries = 2

	userAgent = "youtubetranscript-net-go/" + Version
)

// Client talks to the API. It is safe for concurrent use.
type Client struct {
	// Transcripts covers transcript extraction, jobs, info and the library.
	Transcripts *TranscriptsService
	// Batches covers batch jobs.
	Batches *BatchesService
	// Account covers usage and limits.
	Account *AccountService

	apiKey     string
	baseURL    string
	timeout    time.Duration
	maxRetries int
	httpClient *http.Client
	// sleep waits for d or until ctx ends; replaced in tests.
	sleep func(ctx context.Context, d time.Duration) error
}

type config struct {
	apiKey        string
	baseURL       string
	timeout       time.Duration
	maxRetries    int
	maxRetriesSet bool
	httpClient    *http.Client
}

// Option configures NewClient.
type Option func(*config)

// WithAPIKey sets the API key (default: the YTT_API_KEY environment variable).
func WithAPIKey(key string) Option { return func(c *config) { c.apiKey = key } }

// WithBaseURL sets the API origin (default: YTT_BASE_URL, then DefaultBaseURL).
// Trailing slashes are removed.
func WithBaseURL(u string) Option { return func(c *config) { c.baseURL = u } }

// WithTimeout sets the timeout of a single HTTP request (default 60s).
func WithTimeout(d time.Duration) Option { return func(c *config) { c.timeout = d } }

// WithMaxRetries sets how many times a retryable request is retried
// (default 2; 0 disables retries).
func WithMaxRetries(n int) Option {
	return func(c *config) {
		c.maxRetries = n
		c.maxRetriesSet = true
	}
}

// WithHTTPClient replaces the underlying *http.Client (proxies, custom
// transports). Per-request timeouts are applied with contexts, so the
// client's own Timeout can stay zero.
func WithHTTPClient(h *http.Client) Option { return func(c *config) { c.httpClient = h } }

// NewClient builds a client. When no API key is given and YTT_API_KEY is empty
// it returns an *Error with code API_KEY_REQUIRED without sending a request.
func NewClient(opts ...Option) (*Client, error) {
	var cfg config
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if cfg.apiKey == "" {
		cfg.apiKey = os.Getenv("YTT_API_KEY")
	}
	if cfg.apiKey == "" {
		return nil, localError("API_KEY_REQUIRED",
			"no API key: pass WithAPIKey or set the YTT_API_KEY environment variable")
	}
	if cfg.baseURL == "" {
		cfg.baseURL = os.Getenv("YTT_BASE_URL")
	}
	if cfg.baseURL == "" {
		cfg.baseURL = DefaultBaseURL
	}
	if cfg.timeout <= 0 {
		cfg.timeout = DefaultTimeout
	}
	if !cfg.maxRetriesSet {
		cfg.maxRetries = DefaultMaxRetries
	}
	if cfg.maxRetries < 0 {
		cfg.maxRetries = 0
	}
	if cfg.httpClient == nil {
		cfg.httpClient = &http.Client{}
	}
	c := &Client{
		apiKey:     cfg.apiKey,
		baseURL:    strings.TrimRight(cfg.baseURL, "/"),
		timeout:    cfg.timeout,
		maxRetries: cfg.maxRetries,
		httpClient: cfg.httpClient,
		sleep:      sleepContext,
	}
	c.Transcripts = &TranscriptsService{c: c}
	c.Batches = &BatchesService{c: c}
	c.Account = &AccountService{c: c}
	return c, nil
}

// Bool returns a pointer to v, for optional boolean fields in option structs.
func Bool(v bool) *bool { return &v }

// Int returns a pointer to v, for optional integer fields in option structs.
func Int(v int) *int { return &v }
