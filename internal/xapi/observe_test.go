package xapi

import (
	"slices"
	"strings"
	"testing"
)

// X's answer for a post it has no result for, as observed on 2026-12-01.
const absentAnswer = `{"data":{"threaded_conversation_with_injections_v2":{"instructions":[{"type":"TimelineClearCache"},
{"type":"TimelineAddEntries","entries":[{"entryId":"tweet-100","sortIndex":"9","content":{"__typename":"TimelineTimelineItem","entryType":"TimelineTimelineItem",
"itemContent":{"__typename":"TimelineTweet","itemType":"TimelineTweet","tweetDisplayType":"Tweet","tweet_results":{}}}},
{"entryId":"cursor-bottom-8","sortIndex":"8","content":{"__typename":"TimelineTimelineCursor","cursorType":"Bottom","entryType":"TimelineTimelineCursor","value":"c"}}]},
{"type":"TimelineTerminateTimeline","direction":"Top"}]}}}`

func TestObserveTweetAcceptsOnlyTheExactAbsentAnswer(t *testing.T) {
	entry := absentAnswer[strings.Index(absentAnswer, `{"entryId":"tweet-100"`):strings.Index(absentAnswer, "\n{\"entryId\":\"cursor")]
	for name, c := range map[string]struct {
		body string
		want TweetState
	}{
		"the exact answer":         {absentAnswer, TweetAbsent},
		"an empty object":          {`{}`, TweetUnknown},
		"no conversation":          {`{"data":{}}`, TweetUnknown},
		"no instructions":          {`{"data":{"threaded_conversation_with_injections_v2":{"instructions":[]}}}`, TweetUnknown},
		"errors beside it":         {strings.Replace(absentAnswer, `{"data"`, `{"errors":[{"message":"Timeout"}],"data"`, 1), TweetUnknown},
		"errors of another shape":  {strings.Replace(absentAnswer, `{"data"`, `{"errors":{"x":1},"data"`, 1), TweetUnknown},
		"another post's entry":     {strings.Replace(absentAnswer, "tweet-100", "tweet-1000", 1), TweetUnknown},
		"a tombstone":              {strings.Replace(absentAnswer, `"tweet_results":{}`, `"tweet_results":{"result":{"__typename":"TweetTombstone"}}`, 1), TweetUnknown},
		"an unavailable post":      {strings.Replace(absentAnswer, `"tweet_results":{}`, `"tweet_results":{"result":{"__typename":"TweetUnavailable","reason":"Protected"}}`, 1), TweetUnknown},
		"a renamed result":         {strings.Replace(absentAnswer, `"tweet_results":{}`, `"tweet_results":{"value":{}}`, 1), TweetUnknown},
		"a null result":            {strings.Replace(absentAnswer, `"tweet_results":{}`, `"tweet_results":null`, 1), TweetUnknown},
		"no result field":          {strings.Replace(absentAnswer, `,"tweet_results":{}`, ``, 1), TweetUnknown},
		"an untyped item":          {strings.Replace(absentAnswer, `"__typename":"TimelineTweet",`, ``, 1), TweetUnknown},
		"another instruction":      {strings.Replace(absentAnswer, "TimelineAddEntries", "TimelinePinEntry", 1), TweetUnknown},
		"two entries for the post": {strings.Replace(absentAnswer, entry, entry+entry, 1), TweetUnknown},
		"its ID elsewhere": {strings.Replace(absentAnswer, `{"type":"TimelineClearCache"}`,
			`{"type":"TimelineClearCache","x":[{"deep":{"rest_id":"100"}}]}`, 1), TweetUnknown},
	} {
		got, err := observeTweet([]byte(c.body), "100")
		if err != nil || got.State != c.want || got.Tweet != nil {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	if _, err := observeTweet([]byte(`<html>`), "100"); err == nil {
		t.Error("a page that isn't JSON was accepted")
	}
}

func TestObserveTweetListsEveryReturnedID(t *testing.T) {
	body := strings.Replace(absentAnswer, `{"type":"TimelineClearCache"}`,
		`{"type":"TimelineClearCache","a":{"rest_id":"7","q":[{"rest_id":"8"},{"rest_id":"7"}]}}`, 1)
	got, err := observeTweet([]byte(body), "100")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got.ReturnedIDs)
	if strings.Join(got.ReturnedIDs, ",") != "7,8" || got.State != TweetAbsent {
		t.Fatalf("%+v", got)
	}
}
