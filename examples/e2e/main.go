// Command e2e runs the end-to-end acceptance against a real API.
//
//	YTT_API_KEY=ytt_... go run ./examples/e2e
//
// Every step prints "ok <name>"; the first failing step prints "FAIL <name>: ..."
// and exits with status 1. The API key is never printed.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	yt "github.com/youtube-transcript/youtubetranscript-go"
)

const (
	zooURL  = "https://www.youtube.com/watch?v=jNQXAC9IVRw"
	zooID   = "jNQXAC9IVRw"
	gangnam = "https://youtu.be/9bZkp7q19f0"
)

func fail(step string, format string, args ...any) {
	fmt.Printf("FAIL %s: %s\n", step, fmt.Sprintf(format, args...))
	os.Exit(1)
}

func check(step string, err error) {
	if err != nil {
		fail(step, "%v", err)
	}
}

func ok(step string) { fmt.Println("ok " + step) }

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	client, err := yt.NewClient() // YTT_API_KEY, YTT_BASE_URL
	check("client", err)

	// 1. account.usage
	step := "account.usage"
	usage, err := client.Account.Usage(ctx)
	check(step, err)
	var rawUsage struct {
		Credits struct {
			Available json.Number `json:"available"`
		} `json:"credits"`
	}
	check(step, json.Unmarshal(usage.Raw, &rawUsage))
	if _, err := rawUsage.Credits.Available.Int64(); err != nil {
		fail(step, "credits.available is not a number: %q", rawUsage.Credits.Available)
	}
	ok(step)

	// 2. transcripts.info
	step = "transcripts.info"
	info, err := client.Transcripts.Info(ctx, zooURL)
	check(step, err)
	if info.Title == "" {
		fail(step, "title is empty")
	}
	ok(step)

	// 3. transcripts.get (json)
	step = "transcripts.get"
	res, err := client.Transcripts.Get(ctx, zooID, nil)
	check(step, err)
	if res.Status != "success" {
		fail(step, "status = %q", res.Status)
	}
	if res.Transcript == nil || len(res.Transcript.Segments) == 0 {
		fail(step, "transcript.segments is empty")
	}
	var rawRes struct {
		Transcript struct {
			Segments []map[string]any `json:"segments"`
		} `json:"transcript"`
	}
	check(step, json.Unmarshal(res.Raw, &rawRes))
	if _, has := rawRes.Transcript.Segments[0]["start"]; !has {
		fail(step, "first segment has no start")
	}
	ok(step)

	// 4. transcripts.get (format=text, short link)
	step = "transcripts.get format=text"
	text, err := client.Transcripts.Get(ctx, "https://youtu.be/"+zooID, &yt.GetOptions{Format: "text"})
	check(step, err)
	if strings.TrimSpace(text.Text) == "" {
		fail(step, "text is empty")
	}
	ok(step)

	// 5. transcripts.download
	step = "transcripts.download srt"
	srt, err := client.Transcripts.Download(ctx, zooID, &yt.DownloadOptions{Format: "srt"})
	check(step, err)
	if !strings.Contains(srt, "-->") {
		fail(step, "no --> in srt: %.80q", srt)
	}
	ok(step)
	step = "transcripts.download vtt"
	vtt, err := client.Transcripts.Download(ctx, zooID, &yt.DownloadOptions{Format: "vtt"})
	check(step, err)
	if !strings.HasPrefix(vtt, "WEBVTT") {
		fail(step, "vtt does not start with WEBVTT: %.80q", vtt)
	}
	ok(step)

	// 6. transcripts.list
	step = "transcripts.list"
	list, err := client.Transcripts.List(ctx, &yt.ListOptions{PageSize: 5})
	check(step, err)
	if list.Transcripts == nil {
		fail(step, "transcripts is not an array")
	}
	if list.Total < 1 {
		fail(step, "total = %d", list.Total)
	}
	ok(step)

	// 7. batches: create -> wait -> export -> delete
	step = "batches.create"
	batch, err := client.Batches.Create(ctx, &yt.BatchCreateOptions{Items: []string{zooURL, gangnam}})
	check(step, err)
	if batch.ID == "" {
		fail(step, "batch id is empty")
	}
	ok(step)
	step = "batches.wait"
	done, err := client.Batches.Wait(ctx, batch.ID, &yt.BatchWaitOptions{Timeout: 10 * time.Minute})
	check(step, err)
	if done.Batch.Status != "completed" {
		fail(step, "status = %q", done.Batch.Status)
	}
	ok(step)
	step = "batches.export"
	zip, err := client.Batches.Export(ctx, batch.ID, nil)
	check(step, err)
	if len(zip) < 2 || string(zip[:2]) != "PK" {
		fail(step, "export does not start with PK (%d bytes)", len(zip))
	}
	ok(step)
	step = "batches.delete"
	removed, err := client.Batches.Delete(ctx, batch.ID)
	check(step, err)
	if !removed.Removed {
		fail(step, "removed = false")
	}
	ok(step)

	// 8. errors
	step = "error INVALID_VIDEO"
	_, err = client.Transcripts.Get(ctx, "https://www.youtube.com/watch?v=xxxxxxxxxxx", nil)
	var apiErr *yt.Error
	if !errors.As(err, &apiErr) {
		fail(step, "expected *Error, got %v", err)
	}
	if apiErr.Code != "INVALID_VIDEO" || apiErr.Status != 400 || apiErr.RequestID == "" {
		fail(step, "code=%q status=%d requestId=%q", apiErr.Code, apiErr.Status, apiErr.RequestID)
	}
	ok(step)

	step = "error INVALID_API_KEY"
	bad, err := yt.NewClient(yt.WithAPIKey("ytt_" + strings.Repeat("A", 43)))
	check(step, err)
	_, err = bad.Account.Usage(ctx)
	if !errors.As(err, &apiErr) {
		fail(step, "expected *Error, got %v", err)
	}
	if apiErr.Code != "INVALID_API_KEY" || apiErr.Status != 401 {
		fail(step, "code=%q status=%d", apiErr.Code, apiErr.Status)
	}
	ok(step)

	// 9. no key
	step = "error API_KEY_REQUIRED"
	os.Unsetenv("YTT_API_KEY")
	_, err = yt.NewClient()
	if !errors.As(err, &apiErr) || apiErr.Code != "API_KEY_REQUIRED" {
		fail(step, "got %v", err)
	}
	ok(step)
}
