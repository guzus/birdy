package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/guzus/birdy/internal/store"
	"github.com/guzus/birdy/internal/xapi"
)

// writeServer captures what birdy sends X and replies with a canned body.
type writeServer struct {
	*httptest.Server
	requests atomic.Int32
	lastBody []byte
	lastPath string
	lastRef  string
}

func newWriteServer(t *testing.T, status int, response string) *writeServer {
	t.Helper()
	ws := &writeServer{}
	ws.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws.requests.Add(1)
		body, _ := io.ReadAll(r.Body)
		ws.lastBody = body
		ws.lastPath = r.URL.Path
		ws.lastRef = r.Header.Get("referer")
		w.WriteHeader(status)
		w.Write([]byte(response))
	}))
	t.Cleanup(ws.Close)
	return ws
}

func writeClient(t *testing.T, srv *writeServer) *xapi.Client {
	t.Helper()
	c, err := xapi.NewClient(xapi.Credentials{AuthToken: "a", CT0: "b"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c.SetBaseURL(srv.URL)
	return c
}

const createdOK = `{"data":{"create_tweet":{"tweet_results":{"result":{"rest_id":"999"}}}}}`

func TestNativeTweetOutput(t *testing.T) {
	srv := newWriteServer(t, 200, createdOK)

	var buf bytes.Buffer
	args := nativeArgs{emoji: true, command: "tweet", positional: "hello world", positionals: []string{"hello world"}}
	if err := nativeTweet(context.Background(), writeClient(t, srv), args, &buf); err != nil {
		t.Fatalf("nativeTweet: %v", err)
	}

	want := "✅ Tweet posted successfully!\n🔗 https://x.com/i/status/999\n"
	if buf.String() != want {
		t.Errorf("output mismatch\n got: %q\nwant: %q", buf.String(), want)
	}

	// The composer referer is what X checks on a create.
	if srv.lastRef != "https://x.com/compose/post" {
		t.Errorf("referer = %q, want the composer", srv.lastRef)
	}

	var sent struct {
		Variables map[string]any `json:"variables"`
		QueryID   string         `json:"queryId"`
	}
	if err := json.Unmarshal(srv.lastBody, &sent); err != nil {
		t.Fatalf("request body was not JSON: %v", err)
	}
	if sent.Variables["tweet_text"] != "hello world" {
		t.Errorf("tweet_text = %v", sent.Variables["tweet_text"])
	}
	if _, isReply := sent.Variables["reply"]; isReply {
		t.Error("a plain tweet must not carry a reply block")
	}
	if sent.QueryID == "" {
		t.Error("queryId must be in the body; X routes the mutation by it")
	}
}

func TestNativeReplyTargetsTheTweet(t *testing.T) {
	srv := newWriteServer(t, 200, createdOK)

	var buf bytes.Buffer
	args := nativeArgs{
		emoji:       true,
		command:     "reply",
		positionals: []string{"https://x.com/guzus/status/12345", "nice"},
	}
	if err := nativeReply(context.Background(), writeClient(t, srv), args, &buf); err != nil {
		t.Fatalf("nativeReply: %v", err)
	}

	want := "✅ Reply posted successfully!\n🔗 https://x.com/i/status/999\n"
	if buf.String() != want {
		t.Errorf("output mismatch\n got: %q\nwant: %q", buf.String(), want)
	}

	var sent struct {
		Variables struct {
			Text  string `json:"tweet_text"`
			Reply *struct {
				InReplyTo string `json:"in_reply_to_tweet_id"`
			} `json:"reply"`
		} `json:"variables"`
	}
	json.Unmarshal(srv.lastBody, &sent)
	if sent.Variables.Reply == nil || sent.Variables.Reply.InReplyTo != "12345" {
		t.Errorf("reply target not extracted from the URL: %+v", sent.Variables.Reply)
	}
	if sent.Variables.Text != "nice" {
		t.Errorf("text = %q, want nice", sent.Variables.Text)
	}
}

func TestNativeReplyRequiresBothArguments(t *testing.T) {
	srv := newWriteServer(t, 200, createdOK)
	var buf bytes.Buffer
	args := nativeArgs{command: "reply", positionals: []string{"12345"}}
	if err := nativeReply(context.Background(), writeClient(t, srv), args, &buf); err == nil {
		t.Fatal("expected an error when the reply text is missing")
	}
	if srv.requests.Load() != 0 {
		t.Error("a malformed reply must not reach X")
	}
}

// A create that answers 200 with neither an id nor an error is ambiguous: the
// tweet may exist. It must be reported, never retried.
func TestNativeTweetReportsMissingID(t *testing.T) {
	srv := newWriteServer(t, 200, `{"data":{}}`)
	var buf bytes.Buffer
	args := nativeArgs{command: "tweet", positional: "hi", positionals: []string{"hi"}}

	err := nativeTweet(context.Background(), writeClient(t, srv), args, &buf)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "no ID returned") {
		t.Errorf("error should name the ambiguity, got %v", err)
	}
	if srv.requests.Load() != 1 {
		t.Errorf("a write must not be retried; got %d requests", srv.requests.Load())
	}
}

func TestNativeTweetDoesNotRetryOnError(t *testing.T) {
	srv := newWriteServer(t, 500, `{"errors":[{"message":"boom"}]}`)
	var buf bytes.Buffer
	args := nativeArgs{command: "tweet", positional: "hi", positionals: []string{"hi"}}

	if err := nativeTweet(context.Background(), writeClient(t, srv), args, &buf); err == nil {
		t.Fatal("expected an error")
	}
	if got := srv.requests.Load(); got != 1 {
		t.Errorf("a 500 must not be retried (the post may have landed); got %d requests", got)
	}
}

func TestNativeUnbookmarkReportsEachID(t *testing.T) {
	srv := newWriteServer(t, 200, `{"data":{"tweet_bookmark_delete":"Done"}}`)

	var buf bytes.Buffer
	args := nativeArgs{
		emoji:       true,
		command:     "unbookmark",
		positionals: []string{"1900000000000000001", "https://x.com/a/status/1900000000000000002"},
	}
	if err := nativeUnbookmark(context.Background(), writeClient(t, srv), args, &buf); err != nil {
		t.Fatalf("nativeUnbookmark: %v", err)
	}

	want := "✅ Removed bookmark for 1900000000000000001\n" +
		"✅ Removed bookmark for 1900000000000000002\n"
	if buf.String() != want {
		t.Errorf("output mismatch\n got: %q\nwant: %q", buf.String(), want)
	}
}

func TestNativeUnbookmarkRequiresAnID(t *testing.T) {
	srv := newWriteServer(t, 200, `{}`)
	var buf bytes.Buffer
	if err := nativeUnbookmark(context.Background(), writeClient(t, srv), nativeArgs{command: "unbookmark"}, &buf); err == nil {
		t.Fatal("expected an error with no ids")
	}
	if srv.requests.Load() != 0 {
		t.Error("no ids means no request")
	}
}

// The mutating commands must reject flags bird does not offer them, so those
// invocations fall back rather than being answered differently. --media
// matters most: birdy has no upload path and must never drop it silently.
func TestWriteCommandsRejectUnsupportedFlags(t *testing.T) {
	for _, command := range []string{"tweet", "reply", "follow", "unfollow", "bookmark", "unbookmark", "block", "unblock", "mute", "unmute"} {
		if nativeAcceptsFlags(command, []string{"--json"}) {
			t.Errorf("%s should not accept --json natively", command)
		}
		if nativeAcceptsFlags(command, []string{"--media", "a.png"}) {
			t.Errorf("%s must fall back to bird for --media, not drop it", command)
		}
		if !nativeAcceptsFlags(command, []string{"--plain"}) {
			t.Errorf("%s should still accept --plain", command)
		}
	}
}

// The read-only gate lives in passthrough.go, ahead of the engine choice, so it
// covers the native path too. This pins that: making a write native must never
// be a way around BIRDY_READ_ONLY or a read_only account.
func TestReadOnlyGateCoversNativeWrites(t *testing.T) {
	for _, command := range []string{"tweet", "reply", "follow", "unfollow", "bookmark", "unbookmark", "block", "unblock", "mute", "unmute"} {
		if !nativeSupports(command) {
			t.Fatalf("%s is expected to be native by now", command)
		}
		blocked, name := isMutatingBirdCommand([]string{command, "x"})
		if !blocked || name != command {
			t.Errorf("%s is native but not recognized as mutating; "+
				"it would bypass BIRDY_READ_ONLY", command)
		}

		t.Setenv("BIRDY_READ_ONLY", "1")
		if err := ensureBirdCommandAllowed(nil, []string{command, "x"}); err == nil {
			t.Errorf("%s must be refused in read-only mode", command)
		}

		t.Setenv("BIRDY_READ_ONLY", "")
		readOnly := &store.Account{Name: "ro", ReadOnly: true}
		if err := ensureBirdCommandAllowed(readOnly, []string{command, "x"}); err == nil {
			t.Errorf("%s must be refused for a read-only account", command)
		}
	}
}

func TestNativeUnbookmarkKeepsRateLimitAlongsideOtherOutcomes(t *testing.T) {
	limited := "1900000000000000001"
	successful := "1900000000000000002"
	// Return one 429 and one success after an invalid reference rejected locally.
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var mutation struct {
			Variables struct {
				TweetID string `json:"tweet_id"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&mutation); err != nil {
			t.Error(err)
		}
		switch mutation.Variables.TweetID {
		case limited:
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, "too many requests")
		case successful:
			io.WriteString(w, `{"data":{"tweet_bookmark_delete":"Done"}}`)
		default:
			t.Errorf("unexpected ID %q", mutation.Variables.TweetID)
		}
	}))
	defer mock.Close()
	client, err := xapi.NewClient(xapi.Credentials{AuthToken: "t", CT0: "c"})
	if err != nil {
		t.Fatal(err)
	}
	client.SetBaseURL(mock.URL)
	var stdout bytes.Buffer
	err = nativeUnbookmark(t.Context(), client, nativeArgs{positionals: []string{"bad", limited, successful}}, &stdout)
	if !xapi.IsRateLimited(err) || !strings.Contains(err.Error(), "bad:") || !strings.Contains(err.Error(), "; "+limited+":") {
		t.Fatalf("missing rate limit or per-ID failures: %v", err)
	}
	if !strings.Contains(stdout.String(), "Removed bookmark for "+successful) {
		t.Fatalf("missing success after rate limit: %q", stdout.String())
	}
}

func TestNativeBookmarkReportsEachID(t *testing.T) {
	srv := newWriteServer(t, 200, `{"data":{"tweet_bookmark_put":"Done"}}`)

	var buf bytes.Buffer
	args := nativeArgs{
		emoji:       true,
		command:     "bookmark",
		positionals: []string{"1900000000000000001", "https://x.com/a/status/1900000000000000002"},
	}
	if err := nativeBookmark(context.Background(), writeClient(t, srv), args, &buf); err != nil {
		t.Fatalf("nativeBookmark: %v", err)
	}

	want := "✅ Bookmarked 1900000000000000001\n" +
		"✅ Bookmarked 1900000000000000002\n"
	if buf.String() != want {
		t.Errorf("output mismatch\n got: %q\nwant: %q", buf.String(), want)
	}
	if !strings.HasSuffix(srv.lastPath, "/CreateBookmark") {
		t.Errorf("path = %q, want the CreateBookmark operation", srv.lastPath)
	}
	var sent struct {
		Variables map[string]any `json:"variables"`
		QueryID   string         `json:"queryId"`
	}
	if err := json.Unmarshal(srv.lastBody, &sent); err != nil {
		t.Fatalf("request body was not JSON: %v", err)
	}
	if sent.Variables["tweet_id"] != "1900000000000000002" || sent.QueryID == "" {
		t.Errorf("body = %s, want tweet_id and queryId", srv.lastBody)
	}
}

func TestNativeBookmarkRequiresAnID(t *testing.T) {
	srv := newWriteServer(t, 200, `{}`)
	var buf bytes.Buffer
	err := nativeBookmark(context.Background(), writeClient(t, srv), nativeArgs{command: "bookmark"}, &buf)
	if err == nil || !strings.HasPrefix(err.Error(), "bookmark:") {
		t.Fatalf("expected a bookmark usage error, got %v", err)
	}
	if srv.requests.Load() != 0 {
		t.Error("no ids means no request")
	}
}

func TestNativeBookmarkReportsFailures(t *testing.T) {
	srv := newWriteServer(t, 200, `{"errors":[{"message":"nope"}]}`)
	var buf bytes.Buffer
	args := nativeArgs{command: "bookmark", positionals: []string{"1900000000000000001"}}
	err := nativeBookmark(context.Background(), writeClient(t, srv), args, &buf)
	if err == nil || !strings.Contains(err.Error(), "failed to add bookmark for 1900000000000000001: ") {
		t.Fatalf("err = %v, want the id and X's error", err)
	}
	if srv.requests.Load() != 1 {
		t.Errorf("a write must be attempted once; got %d requests", srv.requests.Load())
	}
}

// blockServer answers the handle lookup and the v1.1 block endpoints. It
// returns the client, the server's URL, and the paths and form bodies seen.
func blockServer(t *testing.T, blockStatus int, blockBody string) (*xapi.Client, string, *[]string, *[]string) {
	t.Helper()
	var paths, forms []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if strings.Contains(r.URL.Path, "UserByScreenName") {
			io.WriteString(w, `{"data":{"user":{"result":{"rest_id":"42","legacy":{"screen_name":"Spammer","name":"Spam"}}}}}`)
			return
		}
		if r.Header.Get("content-type") != "application/x-www-form-urlencoded" || r.Header.Get("x-csrf-token") != "b" {
			t.Errorf("block request headers: content-type %q, csrf %q",
				r.Header.Get("content-type"), r.Header.Get("x-csrf-token"))
		}
		body, _ := io.ReadAll(r.Body)
		forms = append(forms, string(body))
		w.WriteHeader(blockStatus)
		io.WriteString(w, blockBody)
	}))
	t.Cleanup(srv.Close)

	c, err := xapi.NewClient(xapi.Credentials{AuthToken: "a", CT0: "b"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c.SetBaseURL(srv.URL)
	return c, srv.URL, &paths, &forms
}

func TestNativeBlockAndMuteResolveTheHandle(t *testing.T) {
	cases := []struct {
		command string
		run     func(context.Context, *xapi.Client, nativeArgs, io.Writer) error
		path    string
		want    string
	}{
		{"block", nativeBlock, "/blocks/create.json", "✅ Blocked @Spammer\n"},
		{"unblock", nativeUnblock, "/blocks/destroy.json", "✅ Unblocked @Spammer\n"},
		{"mute", nativeMute, "/mutes/users/create.json", "✅ Muted @Spammer\n"},
		{"unmute", nativeUnmute, "/mutes/users/destroy.json", "✅ Unmuted @Spammer\n"},
	}
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			c, base, paths, forms := blockServer(t, 200, `{"id_str":"42","screen_name":"Spammer"}`)
			c.SetBlockEndpoints([]string{base + tc.path})
			c.SetMuteEndpoints([]string{base + tc.path})

			var buf bytes.Buffer
			args := nativeArgs{emoji: true, command: tc.command, positional: "@spammer", positionals: []string{"@spammer"}}
			if err := tc.run(context.Background(), c, args, &buf); err != nil {
				t.Fatalf("%s: %v", tc.command, err)
			}
			if buf.String() != tc.want {
				t.Errorf("output = %q, want %q", buf.String(), tc.want)
			}
			if got := (*paths)[len(*paths)-1]; got != tc.path {
				t.Errorf("last path = %q, want %q", got, tc.path)
			}
			if len(*forms) != 1 || !strings.Contains((*forms)[0], "user_id=42") {
				t.Errorf("forms = %v, want one request with user_id=42", *forms)
			}
		})
	}
}

func TestNativeBlockNamesTheActionOnFailure(t *testing.T) {
	c, base, _, forms := blockServer(t, http.StatusNotFound, `{"errors":[{"code":50,"message":"User not found."}]}`)
	c.SetBlockEndpoints([]string{base + "/blocks/create.json", base + "/blocks/create.json"})

	var buf bytes.Buffer
	args := nativeArgs{command: "block", positional: "@spammer", positionals: []string{"@spammer"}}
	err := nativeBlock(context.Background(), c, args, &buf)
	if err == nil || !strings.Contains(err.Error(), "failed to block @Spammer: ") || !strings.Contains(err.Error(), "User not found") {
		t.Fatalf("err = %v, want it to name the action and the cause", err)
	}
	if len(*forms) != 1 {
		t.Errorf("a terminal answer must not try the next endpoint; got %d block requests", len(*forms))
	}
}

// X handles are at most 15 characters, so a longer all-digits argument is a
// user id and needs no handle lookup. Fifteen digits or fewer could still be a
// handle and are looked up first, as bird does.
func TestNativeBlockTakesLongDigitsAsAUserID(t *testing.T) {
	cases := []struct {
		raw        string
		wantLookup bool
		wantID     string
	}{
		{"1876543210987654321", false, "1876543210987654321"},
		{"1234567890123456", false, "1234567890123456"},
		{"123456789012345", true, "42"},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			c, base, paths, forms := blockServer(t, 200, `{"id_str":"1","screen_name":"Spammer"}`)
			c.SetBlockEndpoints([]string{base + "/blocks/create.json"})

			var buf bytes.Buffer
			args := nativeArgs{command: "block", positional: tc.raw, positionals: []string{tc.raw}}
			if err := nativeBlock(context.Background(), c, args, &buf); err != nil {
				t.Fatalf("block: %v", err)
			}
			looked := false
			for _, p := range *paths {
				if strings.Contains(p, "UserByScreenName") {
					looked = true
				}
			}
			if looked != tc.wantLookup {
				t.Errorf("handle lookup = %v, want %v (paths %v)", looked, tc.wantLookup, *paths)
			}
			if len(*forms) != 1 || !strings.Contains((*forms)[0], "user_id="+tc.wantID) {
				t.Errorf("forms = %v, want user_id=%s", *forms, tc.wantID)
			}
		})
	}
}
