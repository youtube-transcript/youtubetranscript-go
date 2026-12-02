package youtubetranscript

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	defaultGetTimeout  = 300 * time.Second
	defaultPollSubmit  = 2 * time.Second
	submitWaitMs       = 10000
	defaultDownloadFmt = "txt"
)

// TranscriptsService covers transcripts and the transcript library.
type TranscriptsService struct{ c *Client }

// GetOptions are the optional parameters of Get. Zero values mean "server default".
type GetOptions struct {
	// Language is a comma-separated priority list: BCP-47 codes, "auto",
	// "asr" or "asr-<code>". Default "auto".
	Language string
	// Format is "json" (default) or "text".
	Format string
	// IncludeTimestamp keeps start/duration (json) or [m:ss] prefixes (text).
	IncludeTimestamp *bool
	// SendMetadata adds the Metadata object.
	SendMetadata *bool
	// ConfirmCredits accepts a cost above 10 credits.
	ConfirmCredits *bool
	// Timeout bounds the whole call including polling (default 300s).
	Timeout time.Duration
	// PollInterval is the wait between job polls (default 2s).
	PollInterval time.Duration
}

// SubmitOptions are the optional parameters of Submit.
type SubmitOptions struct {
	Language         string
	Format           string
	IncludeTimestamp *bool
	SendMetadata     *bool
	ConfirmCredits   *bool
	// WaitMs is how long the server may hold the request for a fast result
	// before answering 202 (0-10000). Nil sends no value (server default).
	WaitMs *int
}

type transcriptRequest struct {
	URL              string `json:"url"`
	Language         string `json:"language,omitempty"`
	Format           string `json:"format,omitempty"`
	IncludeTimestamp *bool  `json:"includeTimestamp,omitempty"`
	SendMetadata     *bool  `json:"sendMetadata,omitempty"`
	ConfirmCredits   *bool  `json:"confirmCredits,omitempty"`
	WaitMs           *int   `json:"waitMs,omitempty"`
}

// post sends POST /v1/transcript once per attempt with a single
// Idempotency-Key, so retries reuse the key and are not charged twice.
func (s *TranscriptsService) post(ctx context.Context, body *transcriptRequest) (*TranscriptResult, error) {
	resp, err := s.c.do(ctx, &request{
		method: http.MethodPost,
		path:   "/v1/transcript",
		body:   body,
		header: map[string]string{"Idempotency-Key": newIdempotencyKey()},
		retry:  true,
	})
	if err != nil {
		return nil, err
	}
	return decodeResult(resp)
}

func decodeResult(resp *response) (*TranscriptResult, error) {
	var out TranscriptResult
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	out.Raw = resp.body
	return &out, nil
}

// Submit sends the request once (with an Idempotency-Key) and returns the
// first response as is: a finished transcript (Status "success") or a job
// (Status "pending"/"processing" with JobID) to follow with Job.
// video is a watch / youtu.be / Shorts link or an 11 character video id.
func (s *TranscriptsService) Submit(ctx context.Context, video string, opts *SubmitOptions) (*TranscriptResult, error) {
	var o SubmitOptions
	if opts != nil {
		o = *opts
	}
	return s.post(ctx, &transcriptRequest{
		URL:              video,
		Language:         o.Language,
		Format:           o.Format,
		IncludeTimestamp: o.IncludeTimestamp,
		SendMetadata:     o.SendMetadata,
		ConfirmCredits:   o.ConfirmCredits,
		WaitMs:           o.WaitMs,
	})
}

// Get returns the transcript of a video, polling the job when the server
// answers 202. A failed job returns an *Error (code from the job's
// error.code, else TRANSCRIPT_FAILED); running past opts.Timeout returns an
// *Error with code TIMEOUT and the JobID.
func (s *TranscriptsService) Get(ctx context.Context, video string, opts *GetOptions) (*TranscriptResult, error) {
	var o GetOptions
	if opts != nil {
		o = *opts
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = defaultGetTimeout
	}
	poll := o.PollInterval
	if poll <= 0 {
		poll = defaultPollSubmit
	}
	deadline := time.Now().Add(timeout)

	res, err := s.post(ctx, &transcriptRequest{
		URL:              video,
		Language:         o.Language,
		Format:           o.Format,
		IncludeTimestamp: o.IncludeTimestamp,
		SendMetadata:     o.SendMetadata,
		ConfirmCredits:   o.ConfirmCredits,
		WaitMs:           Int(submitWaitMs),
	})
	if err != nil {
		return nil, err
	}

	jobID := res.JobID
	for res.Status != "success" && res.Status != "failed" {
		if jobID == "" {
			return nil, &Error{Code: "INVALID_RESPONSE", Message: "response has status " + strconv.Quote(res.Status) + " but no jobId"}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, timeoutError("transcript job", jobID, timeout)
		}
		if err := s.c.sleep(ctx, min(poll, remaining)); err != nil {
			return nil, contextError(err)
		}
		next, err := s.Job(ctx, jobID)
		if err != nil {
			if isRateLimited(err) {
				// Not a failure: wait as told, then poll again.
				if serr := s.c.sleep(ctx, rateLimitWait(err, poll)); serr != nil {
					return nil, contextError(serr)
				}
				continue
			}
			return nil, err
		}
		res = next
	}
	if res.Status == "failed" {
		return nil, jobFailedError(res, jobID)
	}
	return res, nil
}

func jobFailedError(res *TranscriptResult, jobID string) *Error {
	e := &Error{Code: "TRANSCRIPT_FAILED", Message: "transcript job failed", JobID: jobID}
	if res.JobID != "" {
		e.JobID = res.JobID
	}
	if res.Error != nil {
		if res.Error.Code != "" {
			e.Code = res.Error.Code
		}
		if res.Error.Message != "" {
			e.Message = res.Error.Message
		}
	}
	return e
}

func timeoutError(what, id string, timeout time.Duration) *Error {
	return &Error{
		Code:    "TIMEOUT",
		Message: what + " " + id + " did not finish within " + timeout.String(),
		JobID:   id,
	}
}

// Job returns a transcript job as the server reports it (GET /v1/transcript/job/{jobId}).
func (s *TranscriptsService) Job(ctx context.Context, jobID string) (*TranscriptResult, error) {
	resp, err := s.c.do(ctx, &request{
		method: http.MethodGet,
		path:   "/v1/transcript/job/" + url.PathEscape(jobID),
		retry:  true,
	})
	if err != nil {
		return nil, err
	}
	return decodeResult(resp)
}

// Info returns the video details and caption languages; it is free
// (GET /v1/transcript/info).
func (s *TranscriptsService) Info(ctx context.Context, video string) (*VideoInfo, error) {
	resp, err := s.c.do(ctx, &request{
		method: http.MethodGet,
		path:   "/v1/transcript/info",
		query:  url.Values{"url": {video}},
		retry:  true,
	})
	if err != nil {
		return nil, err
	}
	var out VideoInfo
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListOptions are the optional parameters of List.
type ListOptions struct {
	// Q searches titles and channels.
	Q string
	// Lang filters by language.
	Lang string
	// Sort is "recent" (default), "oldest" or "title".
	Sort string
	// Page starts at 1; 0 means the server default.
	Page int
	// PageSize is 1-100; 0 means the server default (24).
	PageSize int
}

// List returns one page of the transcript library (GET /v1/library/transcripts).
func (s *TranscriptsService) List(ctx context.Context, opts *ListOptions) (*TranscriptList, error) {
	q := url.Values{}
	if opts != nil {
		setIf(q, "q", opts.Q)
		setIf(q, "lang", opts.Lang)
		setIf(q, "sort", opts.Sort)
		if opts.Page > 0 {
			q.Set("page", strconv.Itoa(opts.Page))
		}
		if opts.PageSize > 0 {
			q.Set("pageSize", strconv.Itoa(opts.PageSize))
		}
	}
	resp, err := s.c.do(ctx, &request{method: http.MethodGet, path: "/v1/library/transcripts", query: q, retry: true})
	if err != nil {
		return nil, err
	}
	var out TranscriptList
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DownloadOptions are the optional parameters of Download.
type DownloadOptions struct {
	// Format is txt (default), srt, vtt, json or md.
	Format string
	// Language selects a saved language; empty means the latest.
	Language string
}

// Download returns a saved transcript as text in the given format
// (GET /v1/library/transcripts/youtube/{videoId}/download). JSON is returned
// as a string too.
func (s *TranscriptsService) Download(ctx context.Context, videoID string, opts *DownloadOptions) (string, error) {
	format, language := defaultDownloadFmt, ""
	if opts != nil {
		if opts.Format != "" {
			format = opts.Format
		}
		language = opts.Language
	}
	q := url.Values{"format": {format}}
	setIf(q, "language", language)
	resp, err := s.c.do(ctx, &request{
		method: http.MethodGet,
		path:   "/v1/library/transcripts/youtube/" + url.PathEscape(videoID) + "/download",
		query:  q,
		retry:  true,
	})
	if err != nil {
		return "", err
	}
	return string(resp.body), nil
}

// DeleteOptions are the optional parameters of Delete.
type DeleteOptions struct {
	// Language removes one language only; empty uses the server default.
	Language string
}

// Delete removes a transcript from the library
// (DELETE /v1/library/transcripts/youtube/{videoId}).
func (s *TranscriptsService) Delete(ctx context.Context, videoID string, opts *DeleteOptions) (*Removed, error) {
	q := url.Values{}
	if opts != nil {
		setIf(q, "language", opts.Language)
	}
	resp, err := s.c.do(ctx, &request{
		method: http.MethodDelete,
		path:   "/v1/library/transcripts/youtube/" + url.PathEscape(videoID),
		query:  q,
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

func setIf(q url.Values, key, value string) {
	if value != "" {
		q.Set(key, value)
	}
}

func isRateLimited(err error) bool {
	e, ok := asError(err)
	return ok && e.Status == http.StatusTooManyRequests
}

// rateLimitWait is Retry-After (capped at 60s), else the poll interval.
func rateLimitWait(err error, poll time.Duration) time.Duration {
	if e, ok := asError(err); ok && e.RetryAfter > 0 {
		return min(e.RetryAfter, maxRetryAfter)
	}
	return poll
}
