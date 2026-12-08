package xapi

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// X's story page (x.com/i/trending/<id>, the target of a `news` item's
// twitter://trending/<id> link) is not a search. Its web client reads it with
// the AiTrendById operation, which returns the story and its posts in one
// response and is served to accounts X has shut out of SearchTimeline.
//
// The operation belongs to X's Relay-based web client, which differs from the
// operations bird was built on in three ways this file has to absorb:
//
//   - there are no `features`; the client instead sends "provided variables",
//     feature switches spelled as __relay_internal__pv__* query variables, and
//     X rejects the request (HTTP 422) when any is missing;
//   - a post is no longer legacy-shaped: text and time live under `details`,
//     counts under `counts`, media under `media_entities2`;
//   - timeline entries are snake_case (`entry_id`, `tweet_results`).
const trendOperation = "AiTrendById"

// trendProvidedVariables are the switches the AiTrendById query declares, read
// from the query's providedVariables block in X's web bundle on 2026-12-08.
// Only the logged-in switch is on: the rest gate presentation extras
// (translations, Grok buttons, post context) that birdy does not render.
var trendProvidedVariables = map[string]bool{
	"__relay_internal__pv__xclientsfeaturesappviewerisloggedinrelayprovider":                                  true,
	"__relay_internal__pv__replydownvoteenabledrelayprovider":                                                 false,
	"__relay_internal__pv__xclientsfeaturestweetcomponentspostctapostctafetchenabledrelayprovider":            false,
	"__relay_internal__pv__xclientsfeaturestweetcomponentsgrokanalyzepostrelayprovider":                       false,
	"__relay_internal__pv__xclientsfeaturestranslationgroktranslatedpostenabledrelayprovider":                 false,
	"__relay_internal__pv__xclientsfeaturestranslationnoteautotranslationenabledrelayprovider":                false,
	"__relay_internal__pv__xclientsfeaturestweetliveeventpostcontextliveeventpostcontextenabledrelayprovider": false,
	"__relay_internal__pv__xclientsfeaturestweetsportspostcontextenabledrelayprovider":                        false,
	"__relay_internal__pv__timelineuserbioautotranslationrelayprovider":                                       false,
}

// Trend is one X story: the headline `news` listed, and the posts under it.
type Trend struct {
	ID        string
	Name      string
	Category  string
	Summary   string
	PostCount int64
	// Posts are the story's posts, deduplicated: X's own cluster for the
	// story first, then the page's Top and Latest tabs.
	Posts []Tweet
}

var trendRefPattern = regexp.MustCompile(`(?i)(?:^|/)trending/(\d{1,25})(?:[/?#]|$)`)

var trendIDPattern = regexp.MustCompile(`^\d{1,25}$`)

// ParseTrendID reads a story id from a bare id, a `news` item id
// (twitter://trending/<id>) or a story URL (https://x.com/i/trending/<id>).
func ParseTrendID(ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if trendIDPattern.MatchString(ref) {
		return ref, true
	}
	if m := trendRefPattern.FindStringSubmatch(ref); m != nil {
		return m[1], true
	}
	return "", false
}

// Trend fetches a story and up to count of its posts. The page embeds roughly
// fifty posts across its tabs and this does not page past them, so a larger
// count returns what the page carries.
func (c *Client) Trend(ctx context.Context, ref string, count int) (*Trend, error) {
	id, ok := ParseTrendID(ref)
	if !ok {
		return nil, fmt.Errorf("x api: %q is not a trend id, twitter://trending/<id> link or x.com/i/trending/<id> URL", ref)
	}

	variables := map[string]any{"trendId": id}
	for name, value := range trendProvidedVariables {
		variables[name] = value
	}
	body, err := c.graphQL(ctx, trendOperation, variables, nil, nil)
	if err != nil {
		return nil, err
	}

	trend, err := parseTrend(body)
	if err != nil {
		return nil, err
	}
	if trend == nil {
		return nil, &APIError{Message: fmt.Sprintf("trend %s not found", id), Terminal: true}
	}
	if trend.ID == "" {
		trend.ID = id
	}
	trend.Posts = limitTweets(trend.Posts, count)
	return trend, nil
}

type relayTweetResults struct {
	Result *relayTweet `json:"result"`
}

// relayTweet is a post as the Relay web client receives it.
type relayTweet struct {
	Typename string `json:"__typename"`
	RestID   string `json:"rest_id"`
	// Tweet is set on a TweetWithVisibilityResults envelope.
	Tweet *relayTweet `json:"tweet"`
	Core  *struct {
		UserResults struct {
			Result *struct {
				RestID string `json:"rest_id"`
				Core   *struct {
					Name       string `json:"name"`
					ScreenName string `json:"screen_name"`
				} `json:"core"`
				Avatar *struct {
					ImageURL string `json:"image_url"`
				} `json:"avatar"`
			} `json:"result"`
		} `json:"user_results"`
	} `json:"core"`
	Counts *struct {
		BookmarkCount int `json:"bookmark_count"`
		FavoriteCount int `json:"favorite_count"`
		QuoteCount    int `json:"quote_count"`
		ReplyCount    int `json:"reply_count"`
		RetweetCount  int `json:"retweet_count"`
	} `json:"counts"`
	Details *struct {
		CreatedAtMs int64  `json:"created_at_ms"`
		FullText    string `json:"full_text"`
	} `json:"details"`
	Legacy *struct {
		ConversationIDStr string `json:"conversation_id_str"`
		Lang              string `json:"lang"`
	} `json:"legacy"`
	MediaEntities []relayMedia `json:"media_entities2"`
	NoteTweet     *struct {
		NoteTweetResults struct {
			Result *struct {
				Text string `json:"text"`
			} `json:"result"`
		} `json:"note_tweet_results"`
	} `json:"note_tweet"`
	QuotedTweetResults *relayTweetResults `json:"quoted_tweet_results"`
	ReplyToResults     *struct {
		RestID string `json:"rest_id"`
	} `json:"reply_to_results"`
	Views *struct {
		Count string `json:"count"`
	} `json:"views"`
}

// relayMedia embeds rawMedia because media_entities2 kept the legacy field
// names; only the dimensions moved, from sizes to original_info.
type relayMedia struct {
	rawMedia
	OriginalInfo *struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"original_info"`
}

type relayTimelineItem struct {
	TweetResults *relayTweetResults `json:"tweet_results"`
}

type relayTimeline struct {
	Instructions []struct {
		Entries []struct {
			Content struct {
				Content *relayTimelineItem `json:"content"`
				Items   []struct {
					Item struct {
						Content *relayTimelineItem `json:"content"`
					} `json:"item"`
				} `json:"items"`
			} `json:"content"`
		} `json:"entries"`
	} `json:"instructions"`
}

// parseTrend maps an AiTrendById response. It returns nil, nil for X's answer
// to an id that names no story, which is a well-formed but empty story.
func parseTrend(body []byte) (*Trend, error) {
	var resp struct {
		Data struct {
			AiTrend *struct {
				RestID string `json:"rest_id"`
				Result *struct {
					Typename string `json:"__typename"`
					Core     *struct {
						Name     string `json:"name"`
						Category string `json:"category"`
						Summary  string `json:"summary"`
					} `json:"core"`
					PostCount    string              `json:"post_count"`
					ClusterPosts []relayTweetResults `json:"cluster_posts_results"`
					Page         *struct {
						Article *struct {
							Title string `json:"title"`
						} `json:"article"`
						PostTimelines []struct {
							PostTimeline struct {
								Timeline *relayTimeline `json:"timeline"`
							} `json:"post_timeline"`
						} `json:"post_timelines"`
					} `json:"page"`
				} `json:"result"`
			} `json:"ai_trend_by_rest_id"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, &APIError{Message: "decoding trend response: " + err.Error()}
	}

	if resp.Data.AiTrend == nil || resp.Data.AiTrend.Result == nil {
		if len(resp.Errors) > 0 {
			messages := make([]string, 0, len(resp.Errors))
			for _, e := range resp.Errors {
				messages = append(messages, e.Message)
			}
			return nil, &APIError{Message: joinMessages(messages)}
		}
		if resp.Data.AiTrend != nil {
			return nil, nil
		}
		return nil, &APIError{Message: "unrecognized trend response shape: no ai_trend_by_rest_id"}
	}

	result := resp.Data.AiTrend.Result
	if result.Typename != "" && result.Typename != "AiTrend" {
		return nil, &APIError{Message: "unrecognized trend result type " + result.Typename}
	}

	trend := &Trend{ID: resp.Data.AiTrend.RestID}
	if result.Core != nil {
		trend.Name = result.Core.Name
		trend.Category = result.Core.Category
		trend.Summary = result.Core.Summary
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(result.PostCount), 10, 64); err == nil && n > 0 {
		trend.PostCount = n
	}

	seen := map[string]bool{}
	add := func(results *relayTweetResults) {
		if results == nil {
			return
		}
		post, ok := mapRelayTweet(results.Result, quoteDepth())
		if !ok || seen[post.ID] {
			return
		}
		seen[post.ID] = true
		trend.Posts = append(trend.Posts, post)
	}

	for i := range result.ClusterPosts {
		add(&result.ClusterPosts[i])
	}
	if result.Page != nil {
		if trend.Name == "" && result.Page.Article != nil {
			trend.Name = result.Page.Article.Title
		}
		for _, tab := range result.Page.PostTimelines {
			if tab.PostTimeline.Timeline == nil {
				continue
			}
			for _, instruction := range tab.PostTimeline.Timeline.Instructions {
				for _, entry := range instruction.Entries {
					if entry.Content.Content != nil {
						add(entry.Content.Content.TweetResults)
					}
					for _, item := range entry.Content.Items {
						if item.Item.Content != nil {
							add(item.Item.Content.TweetResults)
						}
					}
				}
			}
		}
	}

	// X answers an id that names no story with an untitled, empty one.
	if trend.Name == "" && len(trend.Posts) == 0 {
		return nil, nil
	}
	return trend, nil
}

// mapRelayTweet converts a Relay-shaped post. It returns false for a node that
// is not a readable post (tombstone, missing author or text), like mapTweet.
func mapRelayTweet(raw *relayTweet, depth int) (Tweet, bool) {
	if raw != nil && raw.Tweet != nil {
		raw = raw.Tweet
	}
	if raw == nil || raw.RestID == "" || raw.Details == nil {
		return Tweet{}, false
	}
	if raw.Core == nil || raw.Core.UserResults.Result == nil || raw.Core.UserResults.Result.Core == nil {
		return Tweet{}, false
	}
	user := raw.Core.UserResults.Result
	if user.Core.ScreenName == "" {
		return Tweet{}, false
	}

	text := strings.TrimSpace(raw.Details.FullText)
	if raw.NoteTweet != nil && raw.NoteTweet.NoteTweetResults.Result != nil {
		if note := strings.TrimSpace(raw.NoteTweet.NoteTweetResults.Result.Text); note != "" {
			text = note
		}
	}
	if text == "" {
		return Tweet{}, false
	}

	name := user.Core.Name
	if name == "" {
		name = user.Core.ScreenName
	}
	post := Tweet{
		ID:       raw.RestID,
		Text:     text,
		Author:   Author{Username: user.Core.ScreenName, Name: name},
		AuthorID: user.RestID,
		Media:    mapRelayMedia(raw.MediaEntities),
	}
	if user.Avatar != nil {
		post.authorProfileImageURL = user.Avatar.ImageURL
	}
	if raw.Details.CreatedAtMs > 0 {
		// The legacy created_at spelling, so --json and --since treat a story
		// post exactly like a search result.
		post.CreatedAt = time.UnixMilli(raw.Details.CreatedAtMs).UTC().Format(time.RubyDate)
	}
	if raw.Counts != nil {
		post.ReplyCount = raw.Counts.ReplyCount
		post.RetweetCount = raw.Counts.RetweetCount
		post.LikeCount = raw.Counts.FavoriteCount
		post.quoteCount = raw.Counts.QuoteCount
		post.bookmarkCount = raw.Counts.BookmarkCount
	}
	if raw.Legacy != nil {
		post.ConversationID = raw.Legacy.ConversationIDStr
		post.lang = raw.Legacy.Lang
	}
	if raw.ReplyToResults != nil {
		post.InReplyToStatusID = raw.ReplyToResults.RestID
	}
	if raw.Views != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(raw.Views.Count)); err == nil && n >= 0 {
			post.viewCount = n
		}
	}
	if depth > 0 && raw.QuotedTweetResults != nil {
		if quoted, ok := mapRelayTweet(raw.QuotedTweetResults.Result, depth-1); ok {
			post.QuotedTweet = &quoted
		}
	}
	return post, true
}

func mapRelayMedia(items []relayMedia) []Media {
	var media []Media
	for _, item := range items {
		if item.Type == "" || item.MediaURLHTTPS == "" {
			continue
		}
		m := Media{Type: item.Type, URL: item.MediaURLHTTPS}
		if item.OriginalInfo != nil {
			m.Width, m.Height = item.OriginalInfo.Width, item.OriginalInfo.Height
		}
		if item.Type == "video" || item.Type == "animated_gif" {
			m.VideoURL = bestMP4Variant(item.rawMedia)
			if item.VideoInfo != nil {
				m.DurationMs = item.VideoInfo.DurationMillis
			}
		}
		media = append(media, m)
	}
	return media
}
