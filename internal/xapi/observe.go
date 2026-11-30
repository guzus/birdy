package xapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// TweetState is what one TweetDetail answer proves about a post.
type TweetState int

const (
	// TweetUnknown is any answer that proves neither of the others.
	TweetUnknown TweetState = iota
	// TweetVisible means X returned the post.
	TweetVisible
	// TweetAbsent means X answered for this exact ID with an empty result. It
	// does not say why: a deleted post and one that never existed look alike.
	TweetAbsent
)

// TweetObservation is one answer about a post.
type TweetObservation struct {
	State TweetState
	// Tweet is set only when the post is visible.
	Tweet *Tweet
	// ReturnedIDs holds every rest_id anywhere in the answer, posts and users
	// alike. It is meant for ruling things out, so it errs on including more.
	ReturnedIDs []string
}

// ObserveTweet reads a post and classifies the answer. Unlike MonitoringTweet,
// which reports every answer without the post as "not found", it separates X's
// explicit empty result from answers that are broken, partial or unfamiliar.
func (c *Client) ObserveTweet(ctx context.Context, tweetID string) (*TweetObservation, error) {
	tweetID = strings.TrimSpace(tweetID)
	if tweetID == "" {
		return nil, fmt.Errorf("x api: empty tweet id")
	}
	body, err := c.graphQL(ctx, "TweetDetail", tweetDetailVariables(tweetID), tweetDetailFeatures, tweetDetailFieldToggles)
	if err != nil {
		return nil, err
	}
	return observeTweet(body, tweetID)
}

func observeTweet(body []byte, tweetID string) (*TweetObservation, error) {
	var document any
	if err := json.Unmarshal(body, &document); err != nil {
		return nil, &APIError{Message: "decoding response: " + err.Error()}
	}
	seen := map[string]bool{}
	out := &TweetObservation{}
	collectRestIDs(document, func(id string) {
		if !seen[id] {
			seen[id] = true
			out.ReturnedIDs = append(out.ReturnedIDs, id)
		}
	})
	if post, err := parseMonitoringConversationTweet(body, tweetID); err == nil {
		out.State, out.Tweet = TweetVisible, post
	} else if !seen[tweetID] && isAbsentAnswer(body, tweetID) {
		out.State = TweetAbsent
	}
	return out, nil
}

func collectRestIDs(value any, add func(string)) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if id, ok := child.(string); ok && key == "rest_id" {
				add(id)
			}
			collectRestIDs(child, add)
		}
	case []any:
		for _, child := range v {
			collectRestIDs(child, add)
		}
	}
}

// isAbsentAnswer accepts one shape alone (observed 2026-12-01): no errors, and
// exactly one entry named for this post, a TimelineTweet whose tweet_results is
// an empty object.
func isAbsentAnswer(body []byte, tweetID string) bool {
	var answer struct {
		Data struct {
			Conversation *struct {
				Instructions []struct {
					Type    string `json:"type"`
					Entries []struct {
						EntryID string `json:"entryId"`
						Content struct {
							TypeName    string `json:"__typename"`
							EntryType   string `json:"entryType"`
							ItemContent struct {
								TypeName     string          `json:"__typename"`
								ItemType     string          `json:"itemType"`
								TweetResults json.RawMessage `json:"tweet_results"`
							} `json:"itemContent"`
						} `json:"content"`
					} `json:"entries"`
				} `json:"instructions"`
			} `json:"threaded_conversation_with_injections_v2"`
		} `json:"data"`
		Errors json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Data.Conversation == nil || len(answer.Errors) != 0 {
		return false
	}
	matches := 0
	for _, instruction := range answer.Data.Conversation.Instructions {
		for _, entry := range instruction.Entries {
			if entry.EntryID != "tweet-"+tweetID {
				continue
			}
			item := entry.Content.ItemContent
			var results bytes.Buffer
			if instruction.Type != "TimelineAddEntries" ||
				entry.Content.TypeName != "TimelineTimelineItem" || entry.Content.EntryType != "TimelineTimelineItem" ||
				item.TypeName != "TimelineTweet" || item.ItemType != "TimelineTweet" ||
				json.Compact(&results, item.TweetResults) != nil || results.String() != "{}" {
				return false
			}
			matches++
		}
	}
	return matches == 1
}
