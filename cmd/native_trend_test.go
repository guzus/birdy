package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/guzus/birdy/internal/store"
	"github.com/guzus/birdy/internal/xapi"
)

// trendFixtureClient serves a recorded response from internal/xapi/testdata.
func trendFixtureClient(t *testing.T, fixture string) *xapi.Client {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "internal", "xapi", "testdata", fixture))
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	t.Cleanup(srv.Close)
	c, err := xapi.NewClient(xapi.Credentials{AuthToken: "a", CT0: "b"})
	if err != nil {
		t.Fatal(err)
	}
	c.SetBaseURL(srv.URL)
	return c
}

// trend is routed, counted and flagged like search, so a caller can swap one
// for the other.
func TestTrendIsWiredLikeSearch(t *testing.T) {
	if !nativeSupports("trend") || birdCommandHelp["trend"] == nil {
		t.Fatal("trend is not a registered native command")
	}
	if defaultCounts["trend"] != defaultCounts["search"] {
		t.Errorf("trend default count = %d, search = %d", defaultCounts["trend"], defaultCounts["search"])
	}
	for _, args := range [][]string{
		{"twitter://trending/1", "--plain"}, {"1", "--json"}, {"1", "--json-full"}, {"1", "-n", "5"},
		{"1", "--min-likes", "10", "--since", "24h"},
	} {
		if !nativeAcceptsFlags("trend", args) {
			t.Errorf("trend rejects %v, which search accepts", args)
		}
	}
	if nativeAcceptsFlags("trend", []string{"1", "--latest"}) {
		t.Error("trend accepted --latest, a home-only flag")
	}
}

func TestNativeTrendOutputModes(t *testing.T) {
	c := trendFixtureClient(t, "ai_trend_by_id.json")
	run := func(args nativeArgs) string {
		t.Helper()
		args.command, args.positional = "trend", "twitter://trending/2129860205487788303"
		var buf bytes.Buffer
		if err := nativeTrend(context.Background(), c, args, &buf); err != nil {
			t.Fatalf("nativeTrend: %v", err)
		}
		return buf.String()
	}

	t.Run("json", func(t *testing.T) {
		var posts []map[string]any
		if err := json.Unmarshal([]byte(run(nativeArgs{json: true, count: 2})), &posts); err != nil {
			t.Fatal(err)
		}
		if len(posts) != 2 || posts[0]["id"] != "2129783049953186098" || posts[1]["text"] != "@wholemars Wow" {
			t.Errorf("posts = %v", posts)
		}
		if _, ok := posts[0]["url"]; ok {
			t.Error("--json carried --json-full's url field")
		}
	})

	t.Run("json-full", func(t *testing.T) {
		var posts []map[string]any
		if err := json.Unmarshal([]byte(run(nativeArgs{json: true, jsonFull: true, count: 2})), &posts); err != nil {
			t.Fatal(err)
		}
		reply := posts[1]
		if reply["url"] != "https://x.com/elonmusk/status/2129840474223776224" ||
			reply["createdAtIso"] != "2026-12-07T07:28:34Z" || reply["viewCount"] != float64(182586) || reply["isReply"] != true {
			t.Errorf("full post = %v", reply)
		}
	})

	t.Run("plain", func(t *testing.T) {
		got := run(nativeArgs{plain: true, count: 2})
		want := "@elonmusk (Elon Musk):\n@wholemars Wow\ndate: Mon Dec 07 07:28:34 +0000 2026\n" +
			"url: https://x.com/elonmusk/status/2129840474223776224\n" + listSeparator + "\n"
		if !strings.HasSuffix(got, want) || strings.Count(got, listSeparator) != 2 {
			t.Errorf("plain output = %q", got)
		}
	})

	t.Run("filters apply", func(t *testing.T) {
		var posts []map[string]any
		_ = json.Unmarshal([]byte(run(nativeArgs{json: true, count: 50, minLikes: 6000})), &posts)
		if len(posts) == 0 || len(posts) >= 8 {
			t.Errorf("--min-likes kept %d of 8 posts", len(posts))
		}
	})
}

func TestNativeTrendRejectsBadReferences(t *testing.T) {
	for ref, want := range map[string]string{
		"":      "missing story id",
		"tesla": "is not a story id",
		"twitter://search/?query=tesla&src=trend_click": "is not a story id",
	} {
		err := nativeTrend(context.Background(), nil, nativeArgs{command: "trend", positional: ref}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("nativeTrend(%q) = %v, want %q", ref, err, want)
		}
	}
}

func TestDescribeAccountError(t *testing.T) {
	gate := &xapi.APIError{Message: "InvalidArgument: ProductDisabled: Closed gate stopped execution of the pipeline (TopTabSrpDenySuspendedUsers)", SearchGate: "TopTabSrpDenySuspendedUsers"}
	locked := &xapi.APIError{Message: "Authorization: Denied by access control: ... temporarily locked.", AccountLocked: true}

	cases := []struct {
		command string
		err     error
		want    string
	}{
		{"search", gate, "X restricted search for account main (TopTabSrpDenySuspendedUsers)"},
		{"mentions", gate, "X restricted search for account main (TopTabSrpDenySuspendedUsers)"},
		{"search", locked, "X restricted search for account main (locked: log in at x.com to unlock)"},
		{"home", locked, "X refused home for account main (locked: log in at x.com to unlock)"},
	}
	for _, tc := range cases {
		got := describeAccountError(tc.command, "main", tc.err)
		if got.Error() != tc.want {
			t.Errorf("%s: %q, want %q", tc.command, got.Error(), tc.want)
		}
		// Bookkeeping reads X's answer through the rewording.
		if xapi.IsAccountLocked(got) != xapi.IsAccountLocked(tc.err) || xapi.SearchGate(got) != xapi.SearchGate(tc.err) {
			t.Errorf("%s: rewording hid the cause from callers", tc.command)
		}
	}

	if describeAccountError("search", "main", nil) != nil {
		t.Error("nil error must stay nil")
	}
	plain := errors.New("x api: HTTP 500: boom")
	if got := describeAccountError("search", "main", plain); got != plain {
		t.Errorf("an unrelated error was reworded: %v", got)
	}
	limited := &xapi.APIError{StatusCode: 429, RateLimited: true, Message: "Rate limit exceeded"}
	if got := describeAccountError("search", "main", limited); got != error(limited) {
		t.Errorf("a rate limit was reworded: %v", got)
	}
}

func TestRecordNativeUsageMarksALockedAccount(t *testing.T) {
	st, err := store.OpenPath(filepath.Join(t.TempDir(), "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"locked", "gated", "fine"} {
		if err := st.Add(name, "token", "ct0"); err != nil {
			t.Fatal(err)
		}
	}
	account := func(name string) *store.Account {
		a, err := st.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}

	var warnings bytes.Buffer
	recordNativeUsage(&warnings, st, nil, account("locked"),
		describeAccountError("search", "locked", &xapi.APIError{Message: "temporarily locked", AccountLocked: true}))
	recordNativeUsage(&warnings, st, nil, account("gated"),
		describeAccountError("search", "gated", &xapi.APIError{Message: "gate", SearchGate: "LatestTabSrpDenySuspendedUsers"}))
	recordNativeUsage(&warnings, st, nil, account("fine"), nil)
	if warnings.Len() != 0 {
		t.Fatalf("unexpected warnings: %s", warnings.String())
	}

	if account("locked").LockedAt.IsZero() {
		t.Error("a locked answer was not recorded")
	}
	// A search restriction leaves the account usable for everything else,
	// trend included, so it stays in rotation.
	if !account("gated").LockedAt.IsZero() || !account("fine").LockedAt.IsZero() {
		t.Error("an account that is not locked was marked locked")
	}
	if account("gated").RateLimitCount != 0 || account("locked").RateLimitCount != 0 {
		t.Error("a refusal was counted as a rate limit")
	}
}
