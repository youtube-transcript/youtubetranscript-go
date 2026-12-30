# youtubetranscript-go

Go client for the [YouTubeTranscript.net](https://youtubetranscript.net) API: transcripts with timestamps, your transcript library, and batches. Standard library only, Go 1.22 or newer.

## Install

```sh
go get github.com/youtube-transcript/youtubetranscript-go
```

Create an API key at <https://youtubetranscript.net/account/api-keys>. Requests spend the same credits as the website. Creating a key needs a [subscription or a credit pack](https://youtubetranscript.net/pricing).

## Quick start

```go
package main

import (
	"context"
	"fmt"
	"log"

	yt "github.com/youtube-transcript/youtubetranscript-go"
)

func main() {
	client, err := yt.NewClient() // reads YTT_API_KEY
	if err != nil {
		log.Fatal(err)
	}

	res, err := client.Transcripts.Get(context.Background(), "https://youtu.be/jNQXAC9IVRw", nil)
	if err != nil {
		log.Fatal(err)
	}
	for _, seg := range res.Transcript.Segments {
		fmt.Printf("[%.1fs] %s\n", seg.Start, seg.Text)
	}
}
```

`video` accepts a watch link, a `youtu.be` link, a Shorts link or an 11-character video id. The SDK passes it to the server unchanged.

## Client

```go
client, err := yt.NewClient(
	yt.WithAPIKey("ytt_..."),               // default: $YTT_API_KEY
	yt.WithBaseURL("http://127.0.0.1:3461"), // default: $YTT_BASE_URL, then https://api.youtubetranscript.net
	yt.WithTimeout(30*time.Second),          // per HTTP request, default 60s
	yt.WithMaxRetries(2),                    // default 2, 0 disables retries
	yt.WithHTTPClient(myHTTPClient),         // proxies, custom transports
)
```

Without a key (neither `WithAPIKey` nor `YTT_API_KEY`) `NewClient` returns an `*Error` with code `API_KEY_REQUIRED` and sends nothing.

Every method takes a `context.Context` first. Optional parameters go in an options struct pointer; pass `nil` for the defaults. Optional booleans and integers are pointers: use `yt.Bool(true)` and `yt.Int(0)`.

## Methods

### `client.Transcripts`

| Method | Request | Returns |
|---|---|---|
| `Get(ctx, video, *GetOptions)` | `POST /v1/transcript`, then polls `GET /v1/transcript/job/{id}` on 202 | `*TranscriptResult` |
| `Submit(ctx, video, *SubmitOptions)` | `POST /v1/transcript`, once | `*TranscriptResult` (finished, or a job with `JobID`) |
| `Job(ctx, jobID)` | `GET /v1/transcript/job/{id}` | `*TranscriptResult` |
| `Info(ctx, video)` | `GET /v1/transcript/info` (free) | `*VideoInfo` |
| `List(ctx, *ListOptions)` | `GET /v1/library/transcripts` | `*TranscriptList` |
| `Download(ctx, videoID, *DownloadOptions)` | `GET /v1/library/transcripts/youtube/{id}/download` | `string` |
| `Delete(ctx, videoID, *DeleteOptions)` | `DELETE /v1/library/transcripts/youtube/{id}` | `*Removed` |

```go
res, err := client.Transcripts.Get(ctx, "jNQXAC9IVRw", &yt.GetOptions{
	Language:         "en",            // priority list: "en,auto", "asr", "asr-de"; default "auto"
	Format:           "json",          // or "text"
	IncludeTimestamp: yt.Bool(true),
	SendMetadata:     yt.Bool(true),
	ConfirmCredits:   yt.Bool(true),   // accept videos that cost more than 10 credits
	Timeout:          5 * time.Minute, // whole call including polling, default 300s
	PollInterval:     2 * time.Second, // default 2s
})
```

`Get` sends `waitMs: 10000`, so most videos return in the first response. A 202 is followed by polling every `PollInterval` until the job succeeds. A failed job returns an `*Error` whose `Code` is the job's `error.code` (or `TRANSCRIPT_FAILED`); running past `Timeout` returns code `TIMEOUT` with the `JobID`. A 429 while polling waits for `Retry-After` and continues.

`Submit` never polls. Use it to start a job yourself:

```go
job, err := client.Transcripts.Submit(ctx, "jNQXAC9IVRw", &yt.SubmitOptions{WaitMs: yt.Int(0)})
// job.Status is "pending"/"processing" (job.JobID) or "success"
final, err := client.Transcripts.Job(ctx, job.JobID)
```

`TranscriptResult` fields: `Status`, `JobID`, `Language`, `Format`, `Cached`, `LengthSeconds`, `LengthText`, `Transcript` (`Platform`, `ExternalID`, `Lang`, `Origin`, `Title`, `Channel`, `DurationSec`, `Segments []Segment{Text, Start, Duration}`), `Text` (when `Format` is `"text"`), `Metadata` (when requested), and `Raw`, the original JSON, for fields the SDK does not model.

```go
list, _ := client.Transcripts.List(ctx, &yt.ListOptions{Q: "zoo", Sort: "recent", Page: 1, PageSize: 20})
srt, _ := client.Transcripts.Download(ctx, "jNQXAC9IVRw", &yt.DownloadOptions{Format: "srt"}) // txt, srt, vtt, json, md
_, _ = client.Transcripts.Delete(ctx, "jNQXAC9IVRw", nil)
```

### `client.Batches`

| Method | Request | Returns |
|---|---|---|
| `Create(ctx, *BatchCreateOptions)` | `POST /v1/batch` | `*Batch` |
| `Get(ctx, batchID, *BatchGetOptions)` | `GET /v1/batch/{id}` | `*BatchDetail` (`Batch`, `Items`, `NextPageToken`) |
| `Wait(ctx, batchID, *BatchWaitOptions)` | polls `Get` until `completed` or `failed` | `*BatchDetail` |
| `Export(ctx, batchID, *BatchExportOptions)` | `GET /v1/batch/{id}/export` | `[]byte` |
| `Retry(ctx, batchID)` | `POST /v1/batch/{id}/retry` | `*BatchRetryResult` |
| `Delete(ctx, batchID)` | `DELETE /v1/library/batches/{id}` | `*Removed` |

```go
batch, err := client.Batches.Create(ctx, &yt.BatchCreateOptions{
	Items:    []string{"https://youtu.be/jNQXAC9IVRw", "https://youtu.be/9bZkp7q19f0"},
	Language: "en",
	Name:     "demo",
})
// Or Playlist: "PL..." / Channel: "@handle", with Limit: 50.
// Exactly one of Items, Playlist, Channel; otherwise INVALID_REQUEST locally.

done, err := client.Batches.Wait(ctx, batch.ID, &yt.BatchWaitOptions{Timeout: 30 * time.Minute, PollInterval: 3 * time.Second})
zip, err := client.Batches.Export(ctx, batch.ID, &yt.BatchExportOptions{Format: "zip", Files: "srt", Timestamps: yt.Bool(true)})
```

Batches need a subscription or a credit pack. `Wait` defaults to a 1800 s timeout and a 3 s poll interval.

### `client.Account`

```go
usage, err := client.Account.Usage(ctx)
fmt.Println(usage.Credits.Available, usage.Credits.FreeToday.Remaining, usage.Batch.ItemsPerJob)
```

## Error handling

Every failure is an `*yt.Error`. Get it with `errors.As`:

```go
res, err := client.Transcripts.Get(ctx, "jNQXAC9IVRw", nil)
if err != nil {
	var apiErr *yt.Error
	if errors.As(err, &apiErr) {
		fmt.Println(apiErr.Status, apiErr.Code, apiErr.Message, apiErr.RequestID)
		if apiErr.Code == "LANGUAGE_NOT_AVAILABLE" {
			fmt.Println(apiErr.Details["availableLanguages"])
		}
	}
	return err
}
```

| Field | Meaning |
|---|---|
| `Status` | HTTP status; `0` for local errors |
| `Code` | the server's `error.code`; `HTTP_<status>` for non-JSON responses; `NETWORK_ERROR`; `TIMEOUT`; `API_KEY_REQUIRED`; `INVALID_REQUEST`; `TRANSCRIPT_FAILED`; `CANCELED` (your context was canceled) |
| `Message` | human readable text |
| `RequestID` | the `X-Request-Id` response header, quote it to support |
| `RetryAfter` | the `Retry-After` header as a `time.Duration`; `0` when absent |
| `Details` | the server's `error` object as returned (`availableLanguages`, `creditsRequired`, ...) |
| `Retryable` | true for 429, 5xx and `NETWORK_ERROR` |
| `JobID` | the transcript job, for failed jobs and polling timeouts |

If your own `context` is canceled or expires, the error also unwraps to `context.Canceled` / `context.DeadlineExceeded`, so `errors.Is` works.

## Retries

Retryable failures (429, 5xx, network errors) are retried up to `WithMaxRetries` times (default 2) for:

- `GET` and `DELETE` requests, and
- `POST /v1/transcript`, which always carries an `Idempotency-Key` (a fresh UUID v4 per call). Every retry of the same call reuses the same key, so the server never starts or charges a second extraction.

`POST /v1/batch` and `POST /v1/batch/{id}/retry` are never retried automatically, because a repeat would charge twice. Check `Retryable` and decide yourself.

The wait before a retry is `Retry-After` when the server sends it (at most 60 s), otherwise 0.5 s × 2ⁿ plus 0 to 250 ms of jitter. A request timeout (`TIMEOUT`) is not retried.

## End-to-end check

`examples/e2e` runs the whole API surface against a live server:

```sh
YTT_API_KEY=ytt_... YTT_BASE_URL=https://api.youtubetranscript.net go run ./examples/e2e
```
