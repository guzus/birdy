package xapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// The fixtures under testdata/ are X's own responses, recorded on 2026-12-08
// with a logged-in session. ai_trend_by_id.json is the story page for
// twitter://trending/2129860205487788303 with its post arrays cut down (5 of
// 20 cluster posts, 3-4 entries per tab); nothing inside a post was edited.

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	return body
}

func TestParseTrendID(t *testing.T) {
	for ref, want := range map[string]string{
		"2129860205487788303":                                    "2129860205487788303",
		" twitter://trending/2129860205487788303 ":               "2129860205487788303",
		"https://x.com/i/trending/2129860205487788303":           "2129860205487788303",
		"https://twitter.com/i/trending/2129860205487788303?s=1": "2129860205487788303",
		"x.com/i/trending/2129860205487788303/":                  "2129860205487788303",
	} {
		got, ok := ParseTrendID(ref)
		if !ok || got != want {
			t.Errorf("ParseTrendID(%q) = %q, %v; want %q", ref, got, ok, want)
		}
	}
	for _, ref := range []string{
		"", "tesla", "twitter://search/?query=tesla&src=trend_click",
		"https://x.com/elonmusk/status/2129840474223776224", "trending/abc",
	} {
		if got, ok := ParseTrendID(ref); ok {
			t.Errorf("ParseTrendID(%q) = %q, want a rejection", ref, got)
		}
	}
}

func TestParseTrendRecordedStory(t *testing.T) {
	trend, err := parseTrend(readFixture(t, "ai_trend_by_id.json"))
	if err != nil {
		t.Fatalf("parseTrend: %v", err)
	}
	if trend == nil {
		t.Fatal("parseTrend returned no story for a recorded one")
	}

	if trend.ID != "2129860205487788303" || trend.Category != "News" || trend.PostCount != 18261 {
		t.Errorf("story = %+v", trend)
	}
	if trend.Name != "Tesla's Full Self-Driving 15.0.3 Tackles Steep Mountain Roads in China" {
		t.Errorf("name = %q", trend.Name)
	}
	if !strings.HasPrefix(trend.Summary, "The new 15.0.3 update") {
		t.Errorf("summary = %q", trend.Summary)
	}

	// Cluster posts first, then the Top tab, then Latest. The Top tab repeats
	// two cluster posts and carries an accounts module; neither adds a post.
	var ids []string
	for _, post := range trend.Posts {
		ids = append(ids, post.ID)
	}
	want := []string{
		"2129783049953186098", "2129840474223776224", "2129840720454484364",
		"2130168905188376904", "2130067518987612212",
		"2130093478873043387",
		"2130201616347230575", "2130201510277705864",
	}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("post ids = %v\nwant %v", ids, want)
	}
}

func TestParseTrendMapsRelayPostFields(t *testing.T) {
	trend, err := parseTrend(readFixture(t, "ai_trend_by_id.json"))
	if err != nil || trend == nil {
		t.Fatalf("parseTrend: %v", err)
	}
	byID := map[string]Tweet{}
	for _, post := range trend.Posts {
		byID[post.ID] = post
	}

	t.Run("reply", func(t *testing.T) {
		post := byID["2129840474223776224"]
		if post.Text != "@wholemars Wow" || post.Author != (Author{Username: "elonmusk", Name: "Elon Musk"}) || post.AuthorID != "44196397" {
			t.Errorf("post = %+v", post)
		}
		// created_at_ms is rendered in the legacy spelling every other
		// command emits, so --since and createdAtIso work unchanged.
		if post.CreatedAt != "Mon Dec 07 07:28:34 +0000 2026" {
			t.Errorf("createdAt = %q", post.CreatedAt)
		}
		if _, ok := ParseCreatedAt(post.CreatedAt); !ok {
			t.Errorf("createdAt %q does not parse as a legacy date", post.CreatedAt)
		}
		if post.ReplyCount != 325 || post.RetweetCount != 158 || post.LikeCount != 4883 {
			t.Errorf("counts = %d/%d/%d", post.ReplyCount, post.RetweetCount, post.LikeCount)
		}
		if m := post.Metrics(); m.QuoteCount != 15 || m.BookmarkCount != 88 || m.ViewCount != 182586 || m.Lang != "und" {
			t.Errorf("metrics = %+v", m)
		}
		if post.ConversationID != "2129783049953186098" || post.InReplyToStatusID != "2129783049953186098" || !post.IsReply() {
			t.Errorf("reply relation = %q / %q", post.ConversationID, post.InReplyToStatusID)
		}
		if post.AuthorProfileImageURL() == "" {
			t.Error("author avatar was dropped")
		}
	})

	t.Run("video", func(t *testing.T) {
		media := byID["2129783049953186098"].Media
		if len(media) != 1 {
			t.Fatalf("media = %+v", media)
		}
		m := media[0]
		if m.Type != "video" || m.Width != 1080 || m.Height != 1920 || m.DurationMs != 328566 {
			t.Errorf("media = %+v", m)
		}
		if !strings.HasPrefix(m.URL, "https://pbs.twimg.com/amplify_video_thumb/") {
			t.Errorf("thumbnail = %q", m.URL)
		}
		// The highest-bitrate mp4, not the HLS playlist listed first.
		if !strings.Contains(m.VideoURL, "/1080x1920/") || !strings.Contains(m.VideoURL, ".mp4") {
			t.Errorf("videoUrl = %q", m.VideoURL)
		}
	})

	t.Run("photo", func(t *testing.T) {
		media := byID["2129840720454484364"].Media
		if len(media) != 1 || media[0].Type != "photo" || media[0].VideoURL != "" || media[0].Width == 0 {
			t.Errorf("media = %+v", media)
		}
	})

	t.Run("quote", func(t *testing.T) {
		post := byID["2130168905188376904"]
		if post.QuotedTweet == nil {
			t.Fatal("quoted post was dropped")
		}
		q := post.QuotedTweet
		if q.ID != "2130067518987612212" || q.Author.Username != "wholemars" || q.LikeCount == 0 || len(q.Media) != 1 {
			t.Errorf("quoted = %+v", q)
		}
		// One level, like every other command: the quote's own quote is not
		// expanded.
		if q.QuotedTweet != nil {
			t.Error("quote resolution went past one level")
		}
	})

	t.Run("long post", func(t *testing.T) {
		post := byID["2130067518987612212"]
		if !strings.HasPrefix(post.Text, "Tesla Self-Driving 15.0.3 entered a completely full parking lot") {
			t.Errorf("text = %q", post.Text)
		}
	})
}

func TestParseTrendUnknownStory(t *testing.T) {
	// X answers an id that names no story with HTTP 200 and an untitled
	// story that has empty tabs.
	trend, err := parseTrend(readFixture(t, "ai_trend_by_id_unknown.json"))
	if err != nil || trend != nil {
		t.Fatalf("parseTrend = %+v, %v; want no story and no error", trend, err)
	}
}

func TestParseTrendFailures(t *testing.T) {
	cases := map[string]string{
		"x error":      `{"errors":[{"message":"must be defined"}]}`,
		"no root":      `{"data":{}}`,
		"wrong type":   `{"data":{"ai_trend_by_rest_id":{"rest_id":"1","result":{"__typename":"TrendUnavailable"}}}}`,
		"not json":     `<html>`,
		"error + null": `{"data":{"ai_trend_by_rest_id":null},"errors":[{"message":"Internal"}]}`,
	}
	for name, body := range cases {
		trend, err := parseTrend([]byte(body))
		if err == nil {
			t.Errorf("%s: parseTrend = %+v, want an error", name, trend)
		}
	}
}

func TestMapRelayTweetSkipsUnreadableNodes(t *testing.T) {
	for name, raw := range map[string]string{
		"tombstone":  `{"__typename":"TweetTombstone"}`,
		"no author":  `{"rest_id":"1","details":{"full_text":"x"}}`,
		"no text":    `{"rest_id":"1","core":{"user_results":{"result":{"core":{"screen_name":"a"}}}}}`,
		"empty text": `{"rest_id":"1","core":{"user_results":{"result":{"core":{"screen_name":"a"}}}},"details":{"full_text":" "}}`,
	} {
		var node relayTweet
		if err := json.Unmarshal([]byte(raw), &node); err != nil {
			t.Fatal(err)
		}
		if post, ok := mapRelayTweet(&node, 1); ok {
			t.Errorf("%s: mapped to %+v, want it skipped", name, post)
		}
	}

	// TweetWithVisibilityResults wraps the post one level down.
	var wrapped relayTweet
	_ = json.Unmarshal([]byte(`{"__typename":"TweetWithVisibilityResults","tweet":{"rest_id":"7",`+
		`"core":{"user_results":{"result":{"rest_id":"9","core":{"screen_name":"a","name":""}}}},`+
		`"details":{"full_text":" hi ","created_at_ms":0}}}`), &wrapped)
	post, ok := mapRelayTweet(&wrapped, 1)
	if !ok || post.ID != "7" || post.Text != "hi" || post.Author.Name != "a" || post.CreatedAt != "" {
		t.Errorf("wrapped post = %+v, %v", post, ok)
	}
}

func TestClientTrendRequest(t *testing.T) {
	body := readFixture(t, "ai_trend_by_id.json")
	var gotPath string
	var gotQuery map[string][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.Query()
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	c, err := NewClient(Credentials{AuthToken: "a", CT0: "c"})
	if err != nil {
		t.Fatal(err)
	}
	c.SetBaseURL(srv.URL)

	trend, err := c.Trend(context.Background(), "twitter://trending/2129860205487788303", 3)
	if err != nil {
		t.Fatalf("Trend: %v", err)
	}
	if len(trend.Posts) != 3 {
		t.Errorf("got %d posts, want the 3 asked for", len(trend.Posts))
	}

	if gotPath != "/qmeJDeSnCj4ZkQSybNqELw/AiTrendById" {
		t.Errorf("path = %q", gotPath)
	}
	// A Relay operation: variables only. X answers 422 when any provided
	// variable is missing.
	if _, ok := gotQuery["features"]; ok {
		t.Error("request carried features; AiTrendById takes none")
	}
	var variables map[string]any
	if err := json.Unmarshal([]byte(gotQuery["variables"][0]), &variables); err != nil {
		t.Fatal(err)
	}
	if variables["trendId"] != "2129860205487788303" {
		t.Errorf("trendId = %v", variables["trendId"])
	}
	if len(variables) != len(trendProvidedVariables)+1 {
		t.Errorf("sent %d variables, want trendId plus %d provided", len(variables), len(trendProvidedVariables))
	}
	for name, want := range trendProvidedVariables {
		if got, ok := variables[name]; !ok || got != want {
			t.Errorf("provided variable %s = %v, want %v", name, got, want)
		}
	}
}

func TestClientTrendRejectsBeforeRequesting(t *testing.T) {
	c, _ := NewClient(Credentials{AuthToken: "a", CT0: "c"})
	c.SetBaseURL("http://127.0.0.1:1")
	if _, err := c.Trend(context.Background(), "tesla", 5); err == nil || !strings.Contains(err.Error(), "not a trend id") {
		t.Errorf("err = %v, want a usage rejection without a request", err)
	}
}

func TestClientTrendUnknownStoryIsTerminal(t *testing.T) {
	body := readFixture(t, "ai_trend_by_id_unknown.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()
	c, _ := NewClient(Credentials{AuthToken: "a", CT0: "c"})
	c.SetBaseURL(srv.URL)

	_, err := c.Trend(context.Background(), "1", 5)
	var apiErr *APIError
	if !asAPIError(err, &apiErr) || !apiErr.Terminal || !strings.Contains(err.Error(), "trend 1 not found") {
		t.Errorf("err = %v, want a terminal not-found", err)
	}
}

// The three search refusals below are recorded SearchTimeline responses. X
// sends all of them with HTTP 200.
func TestSearchRefusalsAreAccountErrors(t *testing.T) {
	cases := []struct {
		fixture string
		gate    string
		locked  bool
	}{
		{"search_srp_deny_latest.json", "LatestTabSrpDenySuspendedUsers", false},
		{"search_srp_deny_top.json", "TopTabSrpDenySuspendedUsers", false},
		{"search_account_locked.json", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			body := readFixture(t, tc.fixture)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
			defer srv.Close()
			c, _ := NewClient(Credentials{AuthToken: "a", CT0: "c"})
			c.SetBaseURL(srv.URL)

			_, err := c.Search(context.Background(), "tesla", 5)
			if err == nil {
				t.Fatal("Search succeeded on a refusal")
			}
			if got := SearchGate(err); got != tc.gate {
				t.Errorf("SearchGate = %q, want %q", got, tc.gate)
			}
			if got := IsAccountLocked(err); got != tc.locked {
				t.Errorf("IsAccountLocked = %v, want %v", got, tc.locked)
			}
			if IsRateLimited(err) {
				t.Error("a refusal must not be recorded as a rate limit")
			}
			var apiErr *APIError
			if !asAPIError(err, &apiErr) || !apiErr.Terminal {
				t.Errorf("err = %#v, want a terminal APIError", err)
			}
		})
	}
}

func TestAccountErrorFromEnvelope(t *testing.T) {
	// The v1.1 spelling: HTTP 403 with code 326 and its own wording.
	err := accountErrorFromEnvelope([]byte(`{"errors":[{"code":326,"message":"To protect our users from spam and other malicious activity, this account is temporarily locked."}]}`), 403)
	if err == nil || !err.AccountLocked || err.StatusCode != 403 {
		t.Errorf("code 326 = %+v, want a locked account", err)
	}
	// A session X no longer recognizes trips a differently named search gate.
	err = accountErrorFromEnvelope([]byte(`{"errors":[{"message":"InvalidArgument: ProductDisabled: Closed gate stopped execution of the pipeline (LatestTabSrpDenyLoggedOutUsersRamp)"}]}`), 0)
	if err == nil || err.SearchGate != "LatestTabSrpDenyLoggedOutUsersRamp" {
		t.Errorf("logged-out gate = %+v", err)
	}
	for _, body := range []string{
		`{"data":{"x":1}}`,
		`{"errors":[{"message":"Rate limit exceeded","code":88}]}`,
		`{"errors":[{"message":"InvalidArgument: ProductDisabled: Closed gate stopped execution of the pipeline (SomeOtherGate)"}]}`,
		`not json`,
	} {
		if err := accountErrorFromEnvelope([]byte(body), 0); err != nil {
			t.Errorf("%s classified as %+v", body, err)
		}
	}
}
