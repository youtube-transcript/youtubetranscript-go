package youtubetranscript

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	defaultBatchWaitTimeout = 1800 * time.Second
	defaultBatchPoll        = 3 * time.Second
)

// BatchesService covers batch jobs.
type BatchesService struct{ c *Client }

// BatchCreateOptions describes a batch. Set exactly one of Items, Playlist, Channel.
type BatchCreateOptions struct {
	// Items are video links (or ids).
	Items []string
	// Playlist is a playlist link or id.
	Playlist string
	// Channel is a channel link, @handle or id.
	Channel string
	// Language is a comma-separated priority list (default "auto").
	Language string
	// Limit caps the videos taken from a playlist or channel (1-500).
	Limit int
	// Name labels the batch (up to 200 characters).
	Name string
}

type batchItemBody struct {
	URL string `json:"url"`
}

type batchCreateBody struct {
	Items    []batchItemBody `json:"items,omitempty"`
	Playlist string          `json:"playlist,omitempty"`
	Channel  string          `json:"channel,omitempty"`
	Language string          `json:"language,omitempty"`
	Limit    int             `json:"limit,omitempty"`
	Name     string          `json:"name,omitempty"`
}

// Create starts a batch (POST /v1/batch). It is never retried automatically:
// a repeated request would be charged twice. Giving none or more than one of
// Items, Playlist and Channel fails locally with INVALID_REQUEST.
func (s *BatchesService) Create(ctx context.Context, opts *BatchCreateOptions) (*Batch, error) {
	if opts == nil {
		return nil, localError("INVALID_REQUEST", "set exactly one of Items, Playlist or Channel")
	}
	sources := 0
	if len(opts.Items) > 0 {
		sources++
	}
	if opts.Playlist != "" {
		sources++
	}
	if opts.Channel != "" {
		sources++
	}
	if sources != 1 {
		return nil, localError("INVALID_REQUEST", "set exactly one of Items, Playlist or Channel")
	}
	body := batchCreateBody{
		Playlist: opts.Playlist,
		Channel:  opts.Channel,
		Language: opts.Language,
		Limit:    opts.Limit,
		Name:     opts.Name,
	}
	for _, u := range opts.Items {
		body.Items = append(body.Items, batchItemBody{URL: u})
	}
	resp, err := s.c.do(ctx, &request{method: http.MethodPost, path: "/v1/batch", body: body})
	if err != nil {
		return nil, err
	}
	var out struct {
		Batch Batch `json:"batch"`
	}
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	return &out.Batch, nil
}

// BatchGetOptions are the optional parameters of Get.
type BatchGetOptions struct {
	// MaxResults is the page size (1-500); 0 means the server default.
	MaxResults int
	// PageToken continues from BatchDetail.NextPageToken.
	PageToken string
}

// Get returns a batch with one page of its videos (GET /v1/batch/{batchId}).
func (s *BatchesService) Get(ctx context.Context, batchID string, opts *BatchGetOptions) (*BatchDetail, error) {
	q := url.Values{}
	if opts != nil {
		if opts.MaxResults > 0 {
			q.Set("maxResults", strconv.Itoa(opts.MaxResults))
		}
		setIf(q, "pageToken", opts.PageToken)
	}
	resp, err := s.c.do(ctx, &request{
		method: http.MethodGet,
		path:   "/v1/batch/" + url.PathEscape(batchID),
		query:  q,
		retry:  true,
	})
	if err != nil {
		return nil, err
	}
	var out BatchDetail
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BatchWaitOptions are the optional parameters of Wait.
type BatchWaitOptions struct {
	// Timeout bounds the wait (default 1800s).
	Timeout time.Duration
	// PollInterval is the wait between polls (default 3s).
	PollInterval time.Duration
}

// Wait polls Get until the batch status is "completed" or "failed" and
// returns the last result. Running past the timeout returns an *Error with
// code TIMEOUT. A 429 while polling waits for Retry-After and continues.
func (s *BatchesService) Wait(ctx context.Context, batchID string, opts *BatchWaitOptions) (*BatchDetail, error) {
	timeout, poll := defaultBatchWaitTimeout, defaultBatchPoll
	if opts != nil {
		if opts.Timeout > 0 {
			timeout = opts.Timeout
		}
		if opts.PollInterval > 0 {
			poll = opts.PollInterval
		}
	}
	deadline := time.Now().Add(timeout)
	for {
		detail, err := s.Get(ctx, batchID, nil)
		wait := poll
		switch {
		case err == nil:
			if st := detail.Batch.Status; st == "completed" || st == "failed" {
				return detail, nil
			}
		case isRateLimited(err):
			wait = rateLimitWait(err, poll)
		default:
			return nil, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, timeoutError("batch", batchID, timeout)
		}
		if err := s.c.sleep(ctx, min(wait, remaining)); err != nil {
			return nil, contextError(err)
		}
	}
}

// BatchExportOptions are the optional parameters of Export.
type BatchExportOptions struct {
	// Format is zip (default), csv, txt, json, srt or vtt.
	Format string
	// Files is the format of each file inside a zip: txt, srt, vtt, json or csv.
	Files string
	// Timestamps keeps timestamps; nil means the server default (true).
	Timestamps *bool
}

// Export downloads a batch (GET /v1/batch/{batchId}/export) and returns the
// raw bytes (a zip archive by default).
func (s *BatchesService) Export(ctx context.Context, batchID string, opts *BatchExportOptions) ([]byte, error) {
	q := url.Values{}
	format := "zip"
	if opts != nil {
		if opts.Format != "" {
			format = opts.Format
		}
		setIf(q, "files", opts.Files)
		if opts.Timestamps != nil {
			q.Set("timestamps", strconv.FormatBool(*opts.Timestamps))
		}
	}
	q.Set("format", format)
	resp, err := s.c.do(ctx, &request{
		method: http.MethodGet,
		path:   "/v1/batch/" + url.PathEscape(batchID) + "/export",
		query:  q,
		retry:  true,
	})
	if err != nil {
		return nil, err
	}
	return resp.body, nil
}

// Retry re-runs the failed videos of a finished batch
// (POST /v1/batch/{batchId}/retry). It is never retried automatically.
func (s *BatchesService) Retry(ctx context.Context, batchID string) (*BatchRetryResult, error) {
	resp, err := s.c.do(ctx, &request{
		method: http.MethodPost,
		path:   "/v1/batch/" + url.PathEscape(batchID) + "/retry",
	})
	if err != nil {
		return nil, err
	}
	var out BatchRetryResult
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Delete removes a batch (DELETE /v1/library/batches/{batchId}).
func (s *BatchesService) Delete(ctx context.Context, batchID string) (*Removed, error) {
	resp, err := s.c.do(ctx, &request{
		method: http.MethodDelete,
		path:   "/v1/library/batches/" + url.PathEscape(batchID),
		retry:  true,
	})
	if err != nil {
		return nil, err
	}
	var out Removed
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
