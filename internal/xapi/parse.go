package xapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Author identifies who posted a tweet.
type Author struct {
	Username string `json:"username"`
	Name     string `json:"name"`
}

// Media is a single attachment on a tweet. For photos, URL is the image. For
// videos and animated GIFs, URL is the still thumbnail and VideoURL is the
// playable mp4.
//
// Field order is bird's assignment order in extractMedia
// (lib/twitter-client-utils.js:316-349) because `--json` is a byte-for-byte
// contract and Go marshals in declaration order. The omitempty tags are correct
// here and must stay: bird assigns width/height only when X sent a size block,
// previewUrl only for sizes.small, and videoUrl/durationMs only for video and
// animated_gif, so "absent" is the right encoding rather than a zero.
type Media struct {
	Type       string `json:"type"`
	URL        string `json:"url"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	PreviewURL string `json:"previewUrl,omitempty"`
	VideoURL   string `json:"videoUrl,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
}

// Article is the header of an X "Article" (long-form) post. Title is always set
// when Article is non-nil — bird emits no article object at all without one.
// PreviewText is only served by timeline responses.
type Article struct {
	Title       string `json:"title"`
	PreviewText string `json:"previewText,omitempty"`
}

// Tweet is a single post.
//
// Field order mirrors bird's mapTweetResult literal
// (lib/twitter-client-utils.js:395-405). The engagement counts carry no
// omitempty on purpose: bird reads them from legacy, where they are always
// present numbers, so a genuine 0 is emitted rather than dropped. Go's
// omitempty conflates "zero" with "absent", a distinction bird makes and live
// payloads exercise constantly.
type Tweet struct {
	ID                string `json:"id"`
	Text              string `json:"text"`
	CreatedAt         string `json:"createdAt,omitempty"`
	ReplyCount        int    `json:"replyCount"`
	RetweetCount      int    `json:"retweetCount"`
	LikeCount         int    `json:"likeCount"`
	ConversationID    string `json:"conversationId,omitempty"`
	InReplyToStatusID string `json:"inReplyToStatusId,omitempty"`
	Author            Author `json:"author"`
	AuthorID          string `json:"authorId,omitempty"`
	// QuotedTweet is the tweet this one quotes, when it quotes one.
	QuotedTweet *Tweet  `json:"quotedTweet,omitempty"`
	Media       []Media `json:"media,omitempty"`
	// Article is set when the post is an X Article. Text then carries the
	// rendered article body, not legacy.full_text — which for an article is
	// only a t.co shortlink.
	Article *Article `json:"article,omitempty"`
	// RepostedTweet is the original post when this timeline entry is a repost.
	// X carries it as legacy.retweeted_status_result; keeping the relation
	// explicit avoids inferring reposts from localized display text.
	RepostedTweet *Tweet `json:"repostedTweet,omitempty"`

	// Extra metadata stays unexported so --json remains byte-identical.
	continuityAnchor      bool
	quoteCount            int
	viewCount             int
	bookmarkCount         int
	lang                  string
	authorProfileImageURL string
}

// TweetMetrics are engagement and language fields X reports but bird omits.
type TweetMetrics struct {
	QuoteCount    int
	ViewCount     int
	BookmarkCount int
	Lang          string
}

// AuthorProfileImageURL returns the photo URL carried by the tweet's author.
func (t Tweet) AuthorProfileImageURL() string { return t.authorProfileImageURL }

// Metrics returns the extra counts captured from the GraphQL payload.
func (t Tweet) Metrics() TweetMetrics {
	return TweetMetrics{
		QuoteCount:    t.quoteCount,
		ViewCount:     t.viewCount,
		BookmarkCount: t.bookmarkCount,
		Lang:          t.lang,
	}
}

// --- Raw response shapes -----------------------------------------------------
//
// These mirror only the parts of X's GraphQL payload we consume. Optional
// fields are pointers so a missing object is distinguishable from a zero value.

type graphQLResponse struct {
	Data struct {
		Conversation *struct {
			Instructions []instruction `json:"instructions"`
		} `json:"threaded_conversation_with_injections_v2"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

type instruction struct {
	Entries []entry `json:"entries"`
}

type entry struct {
	Content struct {
		TypeName    string       `json:"__typename"`
		EntryType   string       `json:"entryType"`
		ItemContent *itemContent `json:"itemContent"`
		// A pagination cursor lives in its own entry, alongside the tweets. A
		// page can therefore be full and still be the last one, or empty and
		// still have more.
		CursorType string `json:"cursorType"`
		Value      string `json:"value"`
		// A standalone cursor must never carry a tweet payload directly.
		TweetResults json.RawMessage `json:"tweet_results"`
		Item         *struct {
			ItemContent *itemContent `json:"itemContent"`
		} `json:"item"`
		Items *[]timelineModuleItem `json:"items"`
	} `json:"content"`
}

type itemContent struct {
	TypeName        string `json:"__typename"`
	ItemType        string `json:"itemType"`
	CursorType      string `json:"cursorType"`
	Value           string `json:"value"`
	typeShapeErr    string
	hasTweetResults bool
	TweetResults    *struct {
		Result *tweetResult `json:"result"`
	} `json:"tweet_results"`
}

func (item *itemContent) UnmarshalJSON(data []byte) error {
	type alias itemContent
	var decoded struct {
		alias
		ItemType itemDiscriminator `json:"itemType"`
		TypeName itemDiscriminator `json:"__typename"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*item = itemContent(decoded.alias)
	item.ItemType, item.TypeName = decoded.ItemType.value, decoded.TypeName.value
	// Only a cursor needs to distinguish absent tweet_results from explicit
	// null. Ordinary tweets already carry everything we need in the typed
	// decode. A malformed discriminator takes the original exact-key path
	// because encoding/json also matches struct fields case-insensitively.
	if !decoded.ItemType.sawEmpty && !decoded.TypeName.sawEmpty &&
		item.ItemType != "TimelineTimelineCursor" && item.TypeName != "TimelineTimelineCursor" {
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return err
	}
	for _, key := range []string{"itemType", "__typename"} {
		raw, present := object[key]
		if !present {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil || value == "" {
			item.typeShapeErr = fmt.Sprintf("%s is present but not a nonempty string", key)
		}
	}
	_, item.hasTweetResults = object["tweet_results"]
	return nil
}

type itemDiscriminator struct {
	value    string
	sawEmpty bool
}

func (d *itemDiscriminator) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &d.value); err != nil {
		return err
	}
	// null leaves an existing string intact when a key occurs twice.
	if d.value == "" || bytes.Equal(data, []byte("null")) {
		d.sawEmpty = true
	}
	return nil
}

// IsContinuityAnchor identifies a primary profile-replies timeline item.
func (t Tweet) IsContinuityAnchor() bool { return t.continuityAnchor }

type timelineModuleItem struct {
	Dispensable *bool        `json:"dispensable"`
	ItemContent *itemContent `json:"itemContent"`
	Item        *struct {
		ItemContent *itemContent `json:"itemContent"`
	} `json:"item"`
	Content *struct {
		ItemContent *itemContent `json:"itemContent"`
	} `json:"content"`
}

// tweetResult is one tweet node. X sometimes wraps the real tweet in a
// TweetWithVisibilityResults envelope, in which case the payload lives under
// "tweet" — see unwrap.
type tweetResult struct {
	TypeName string       `json:"__typename"`
	RestID   string       `json:"rest_id"`
	Tweet    *tweetResult `json:"tweet"`

	QuotedStatusResult *relationResult `json:"quoted_status_result"`

	Core *struct {
		UserResults struct {
			Result *struct {
				RestID string `json:"rest_id"`
				Legacy *struct {
					ScreenName           string `json:"screen_name"`
					Name                 string `json:"name"`
					ProfileImageURLHTTPS string `json:"profile_image_url_https"`
				} `json:"legacy"`
				Core *struct {
					ScreenName string `json:"screen_name"`
					Name       string `json:"name"`
				} `json:"core"`
				Avatar *struct {
					ImageURL string `json:"image_url"`
				} `json:"avatar"`
			} `json:"result"`
		} `json:"user_results"`
	} `json:"core"`

	Legacy *struct {
		FullText            string `json:"full_text"`
		CreatedAt           string `json:"created_at"`
		Lang                string `json:"lang"`
		ReplyCount          int    `json:"reply_count"`
		RetweetCount        int    `json:"retweet_count"`
		FavoriteCount       int    `json:"favorite_count"`
		QuoteCount          int    `json:"quote_count"`
		BookmarkCount       int    `json:"bookmark_count"`
		ConversationIDStr   string `json:"conversation_id_str"`
		InReplyToStatusIDSt string `json:"in_reply_to_status_id_str"`
		// QuotedStatusIDStr is the post a quote declares it quotes, present
		// even when X withholds quoted_status_result's content.
		QuotedStatusIDStr string `json:"quoted_status_id_str"`
		ExtendedEntities  *struct {
			Media []rawMedia `json:"media"`
		} `json:"extended_entities"`
		Entities *struct {
			Media []rawMedia `json:"media"`
		} `json:"entities"`
		RetweetedStatusResult *relationResult `json:"retweeted_status_result"`
	} `json:"legacy"`

	Views *struct {
		Count string `json:"count"`
	} `json:"views"`

	// NoteTweet carries long-form post text, which is truncated in
	// legacy.full_text. This is X's "long post" feature and is NOT the same
	// thing as Article below.
	NoteTweet *struct {
		NoteTweetResults struct {
			Result *struct {
				Text string `json:"text"`
			} `json:"result"`
		} `json:"note_tweet_results"`
	} `json:"note_tweet"`

	// Article carries an X Article (long-form, rich formatting). Timeline
	// responses give title + preview_text only; TweetDetail additionally gives
	// plain_text and the Draft.js content_state. See article.go.
	Article *articleNode `json:"article"`
}

// relationResult is a quoted_status_result or retweeted_status_result.
// empty records an object with no keys at all, which is how X withholds a
// quoted post the quote still declares (seen live on 2026-10-21); any other
// object without a result stays indistinguishable from a moved field.
type relationResult struct {
	Result *tweetResult `json:"result"`
	empty  bool
}

func (r *relationResult) UnmarshalJSON(data []byte) error {
	var decoded struct {
		Result *tweetResult `json:"result"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	r.Result = decoded.Result
	trimmed := bytes.TrimSpace(data)
	r.empty = len(trimmed) >= 2 && trimmed[0] == '{' && len(bytes.TrimSpace(trimmed[1:len(trimmed)-1])) == 0
	return nil
}

type rawMedia struct {
	Type          string `json:"type"`
	MediaURLHTTPS string `json:"media_url_https"`
	Sizes         *struct {
		Large  *mediaSize `json:"large"`
		Medium *mediaSize `json:"medium"`
		Small  *mediaSize `json:"small"`
	} `json:"sizes"`
	VideoInfo *struct {
		DurationMillis int64 `json:"duration_millis"`
		Variants       []struct {
			ContentType string `json:"content_type"`
			URL         string `json:"url"`
			Bitrate     *int   `json:"bitrate"`
		} `json:"variants"`
	} `json:"video_info"`
}

type mediaSize struct {
	W int `json:"w"`
	H int `json:"h"`
}

// --- Mapping -----------------------------------------------------------------

// unwrap peels the TweetWithVisibilityResults envelope when present.
func (t *tweetResult) unwrap() *tweetResult {
	if t == nil {
		return nil
	}
	if t.Tweet != nil {
		return t.Tweet
	}
	return t
}

// mapTweet converts a raw node into a Tweet. It returns false for nodes that
// are not usable tweets (tombstones, ads, missing author or text).
func mapTweet(raw *tweetResult) (Tweet, bool) {
	raw = raw.unwrap()
	if raw == nil || raw.RestID == "" {
		return Tweet{}, false
	}

	username, name, authorID, profileImageURL := mapAuthor(raw)
	if username == "" {
		return Tweet{}, false
	}

	text := extractText(raw)
	if text == "" {
		return Tweet{}, false
	}

	t := Tweet{
		ID:                    raw.RestID,
		Text:                  text,
		AuthorID:              authorID,
		Author:                Author{Username: username, Name: name},
		authorProfileImageURL: profileImageURL,
		Media:                 extractMedia(raw),
		Article:               extractArticleMetadata(raw),
	}

	applyTweetMetrics(&t, raw)

	// A quote carries the tweet it quotes. Roughly a third of a live timeline
	// has one, and dropping it silently strips the context that makes the
	// quoting tweet mean anything — a consumer scoring "is this a quote" reads
	// constant-false. Depth is bounded because quotes nest.
	if depth := quoteDepth(); depth > 0 {
		t.QuotedTweet = mapQuoted(raw, depth)
	}
	t.RepostedTweet = mapReposted(raw)
	return t, true
}

// mapReposted resolves the one original post carried by a repost entry. X does
// not nest reposts, so one level represents the relation without inventing a
// recursive contract. The original can itself quote another post.
func mapReposted(raw *tweetResult) *Tweet {
	if raw == nil || raw.Legacy == nil || raw.Legacy.RetweetedStatusResult == nil {
		return nil
	}
	inner := raw.Legacy.RetweetedStatusResult.Result.unwrap()
	if inner == nil {
		return nil
	}
	reposted, ok := mapTweetWithoutRepost(inner)
	if !ok {
		return nil
	}
	return &reposted
}

func mapTweetWithoutRepost(raw *tweetResult) (Tweet, bool) {
	if raw == nil || raw.RestID == "" {
		return Tweet{}, false
	}
	username, name, authorID, profileImageURL := mapAuthor(raw)
	text := extractText(raw)
	if username == "" || text == "" {
		return Tweet{}, false
	}
	t := Tweet{
		ID: raw.RestID, Text: text, AuthorID: authorID,
		Author:                Author{Username: username, Name: name},
		authorProfileImageURL: profileImageURL,
		Media:                 extractMedia(raw), Article: extractArticleMetadata(raw),
	}
	applyTweetMetrics(&t, raw)
	if depth := quoteDepth(); depth > 0 {
		t.QuotedTweet = mapQuoted(raw, depth)
	}
	return t, true
}

const monitoringRelationDepth = 8

var monitoringTweetIDPattern = regexp.MustCompile(`^[1-9][0-9]{4,24}$`)

// mapMonitoringTweet preserves relation presence independently of the legacy
// BIRDY_QUOTE_DEPTH display preference. Present-but-malformed relations fail;
// they never degrade into an ordinary post.
func mapMonitoringTweet(raw *tweetResult) (Tweet, error) {
	return mapMonitoringTweetDepth(raw, monitoringRelationDepth)
}

func mapMonitoringTweetDepth(raw *tweetResult, depth int) (Tweet, error) {
	// Decide on X's wrapper before reading what is inside it. A teaser that
	// happens to carry a body is still not the post, and returning it under
	// the real post's id would mark that post seen before it was ever read.
	if teaser, ok := previewTeaser(raw); ok {
		id := ""
		if teaser != nil {
			id = teaser.RestID
		}
		return Tweet{}, &previewOnlyError{previewID: id}
	}
	raw = raw.unwrap()
	if raw == nil {
		return Tweet{}, &APIError{Message: "malformed monitoring tweet"}
	}
	post, ok := mapTweetWithoutRepost(raw)
	if !ok {
		return Tweet{}, &APIError{Message: fmt.Sprintf("malformed tweet timeline entry for id %q", raw.RestID)}
	}
	// mapTweetWithoutRepost follows the legacy quote-depth environment. Clear
	// that result and rebuild the monitoring relation deterministically.
	post.QuotedTweet = nil
	if relation := raw.QuotedStatusResult; relation != nil {
		target := relation.Result
		switch {
		case depth <= 0:
			return Tweet{}, &APIError{Message: fmt.Sprintf("tweet %q has malformed quoted_status_result", raw.RestID)}
		case target == nil && relation.empty && declaredQuoteID(raw) != "":
			// X withholds the quoted post (deleted, protected, blocked) but
			// the quote still names it. Without that name an empty relation
			// is ambiguous and fails below.
			return Tweet{}, &relationUnavailableError{postID: raw.RestID, via: "quote", targetID: declaredQuoteID(raw), shape: "empty quoted_status_result"}
		case target == nil:
			return Tweet{}, &APIError{Message: fmt.Sprintf("tweet %q has malformed quoted_status_result", raw.RestID)}
		case isKnownNonTweetResult(target):
			return Tweet{}, &relationUnavailableError{postID: raw.RestID, via: "quote", targetID: declaredQuoteID(raw), shape: target.unwrap().TypeName}
		}
		quoted, err := mapMonitoringTweetDepth(target, depth-1)
		if err != nil {
			return Tweet{}, throughRelation(err, "quote", raw.RestID)
		}
		post.QuotedTweet = &quoted
	}
	if raw.Legacy != nil && raw.Legacy.RetweetedStatusResult != nil {
		// A repost declares no target id, so an empty relation here has
		// nothing to corroborate it and stays malformed.
		target := raw.Legacy.RetweetedStatusResult.Result
		if depth <= 0 || target == nil {
			return Tweet{}, &APIError{Message: fmt.Sprintf("tweet %q has malformed retweeted_status_result", raw.RestID)}
		}
		if isKnownNonTweetResult(target) {
			return Tweet{}, &relationUnavailableError{postID: raw.RestID, via: "repost", shape: target.unwrap().TypeName}
		}
		reposted, err := mapMonitoringTweetDepth(target, depth-1)
		if err != nil {
			return Tweet{}, throughRelation(err, "repost", raw.RestID)
		}
		post.RepostedTweet = &reposted
	}
	return post, nil
}

// declaredQuoteID is the post a quote names in legacy.quoted_status_id_str,
// or "" when it names none.
func declaredQuoteID(raw *tweetResult) string {
	if raw.Legacy == nil || !monitoringTweetIDPattern.MatchString(raw.Legacy.QuotedStatusIDStr) {
		return ""
	}
	return raw.Legacy.QuotedStatusIDStr
}

// relationUnavailableError means a post quotes or reposts a post X will not
// show: a typed tombstone or unavailable marker (deleted post, suspended or
// protected author), or an empty quoted_status_result for a quoted post the
// quote still names. That is ordinary X, not drift, but the relation cannot
// be represented, and returning the post without it would pass the post off
// as an ordinary one. postID and via name the outermost hop, as for
// previewOnlyError.
type relationUnavailableError struct {
	postID   string
	via      string
	targetID string
	shape    string
}

func (e *relationUnavailableError) Error() string {
	target := "a post"
	if e.targetID != "" {
		target = fmt.Sprintf("tweet %q", e.targetID)
	}
	return fmt.Sprintf("x api: tweet %q %ss %s that X will not show (%s)", e.postID, e.via, target, e.shape)
}

// previewOnlyError means X served a post only as a locked preview
// (TweetPreviewDisplay, "Subscribe to unlock"), as it does for a
// subscriber-only post the reading account has not unlocked. via is empty
// when the post itself is the preview; otherwise it is "quote" or "repost",
// the hop by which postID reached the preview (the outermost hop wins).
type previewOnlyError struct {
	previewID string
	postID    string
	via       string
}

func (e *previewOnlyError) Error() string {
	const preview = "a preview-only post (TweetPreviewDisplay, e.g. subscriber-only) this account cannot read"
	if e.via == "" {
		return fmt.Sprintf("x api: tweet %q is %s", e.previewID, preview)
	}
	return fmt.Sprintf("x api: tweet %q %ss tweet %q, %s", e.postID, e.via, e.previewID, preview)
}

// previewTeaser returns the teaser tweet inside X's locked-preview wrapper,
// looking through one TweetWithVisibilityResults envelope. ok is false when
// node is not a preview; the teaser itself may be nil or lack an id.
func previewTeaser(node *tweetResult) (teaser *tweetResult, ok bool) {
	if node != nil && node.TypeName == "TweetWithVisibilityResults" {
		node = node.Tweet
	}
	if node == nil || node.TypeName != "TweetPreviewDisplay" {
		return nil, false
	}
	return node.Tweet, true
}

// throughRelation names postID and its hop on a preview or unavailable post
// found below that post's quote or repost. Every other error passes through
// unchanged, so a malformed relation keeps failing closed.
func throughRelation(err error, via, postID string) error {
	var preview *previewOnlyError
	if errors.As(err, &preview) {
		return &previewOnlyError{previewID: preview.previewID, postID: postID, via: via}
	}
	var unavailable *relationUnavailableError
	if errors.As(err, &unavailable) {
		return &relationUnavailableError{postID: postID, via: via, targetID: unavailable.targetID, shape: unavailable.shape}
	}
	return err
}

func validateMonitoringTweetIDs(post *Tweet) error {
	if !monitoringTweetIDPattern.MatchString(post.ID) {
		return &APIError{Message: fmt.Sprintf("monitoring tweet has malformed id %q", post.ID)}
	}
	if post.InReplyToStatusID != "" && (!monitoringTweetIDPattern.MatchString(post.InReplyToStatusID) || post.InReplyToStatusID == post.ID) {
		return &APIError{Message: fmt.Sprintf("tweet %q has malformed reply relation", post.ID)}
	}
	for _, relation := range []struct {
		name    string
		related *Tweet
	}{{name: "quote", related: post.QuotedTweet}, {name: "repost", related: post.RepostedTweet}} {
		name, related := relation.name, relation.related
		if related == nil {
			continue
		}
		if related.ID == post.ID {
			return &APIError{Message: fmt.Sprintf("tweet %q has self-referencing %s relation", post.ID, name)}
		}
		if err := validateMonitoringTweetIDs(related); err != nil {
			return err
		}
	}
	return nil
}

// mapQuoted resolves the quoted tweet, descending at most depth levels.
func mapQuoted(raw *tweetResult, depth int) *Tweet {
	if depth <= 0 || raw.QuotedStatusResult == nil || raw.QuotedStatusResult.Result == nil {
		return nil
	}
	inner := raw.QuotedStatusResult.Result.unwrap()
	if inner == nil || inner.RestID == "" {
		return nil
	}

	username, name, authorID, profileImageURL := mapAuthor(inner)
	if username == "" {
		return nil
	}
	text := extractText(inner)
	if text == "" {
		return nil
	}

	quoted := Tweet{
		ID:                    inner.RestID,
		Text:                  text,
		AuthorID:              authorID,
		Author:                Author{Username: username, Name: name},
		authorProfileImageURL: profileImageURL,
		Media:                 extractMedia(inner),
		Article:               extractArticleMetadata(inner),
	}
	applyTweetMetrics(&quoted, inner)
	quoted.QuotedTweet = mapQuoted(inner, depth-1)
	return &quoted
}

// quoteDepth mirrors bird's --quote-depth global: one level by default, and 0
// disables quote resolution entirely.
func quoteDepth() int {
	raw := strings.TrimSpace(os.Getenv("BIRDY_QUOTE_DEPTH"))
	if raw == "" {
		return 1
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 1
	}
	return n
}

// mapAuthor reads the handle from whichever of the two shapes X returns.
func mapAuthor(raw *tweetResult) (username, name, authorID, profileImageURL string) {
	if raw.Core == nil || raw.Core.UserResults.Result == nil {
		return "", "", "", ""
	}
	user := raw.Core.UserResults.Result
	authorID = user.RestID

	if user.Legacy != nil {
		username = user.Legacy.ScreenName
		name = user.Legacy.Name
		profileImageURL = user.Legacy.ProfileImageURLHTTPS
	}
	// Newer payloads moved these onto a nested "core" object.
	if username == "" && user.Core != nil {
		username = user.Core.ScreenName
	}
	if name == "" && user.Core != nil {
		name = user.Core.Name
	}
	if name == "" {
		name = username
	}
	if user.Avatar != nil && user.Avatar.ImageURL != "" {
		profileImageURL = user.Avatar.ImageURL
	}
	return username, name, authorID, profileImageURL
}

func applyTweetMetrics(t *Tweet, raw *tweetResult) {
	if t == nil || raw == nil {
		return
	}
	if raw.Legacy != nil {
		t.CreatedAt = raw.Legacy.CreatedAt
		t.ReplyCount = raw.Legacy.ReplyCount
		t.RetweetCount = raw.Legacy.RetweetCount
		t.LikeCount = raw.Legacy.FavoriteCount
		t.ConversationID = raw.Legacy.ConversationIDStr
		t.InReplyToStatusID = raw.Legacy.InReplyToStatusIDSt
		t.quoteCount = raw.Legacy.QuoteCount
		t.bookmarkCount = raw.Legacy.BookmarkCount
		t.lang = raw.Legacy.Lang
	}
	if raw.Views != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(raw.Views.Count)); err == nil && n >= 0 {
			t.viewCount = n
		}
	}
}

// extractText is bird's extractTweetText precedence: an X Article's rendered
// body first, then long-form note text, then the truncated legacy full_text.
//
// The article branch has to come first and cannot be skipped: for an article
// post legacy.full_text is a t.co shortlink, not a shortened body, so falling
// through to it returns a wrong answer rather than a degraded one.
func extractText(raw *tweetResult) string {
	if text := extractArticleText(raw); text != "" {
		return text
	}
	if raw.NoteTweet != nil && raw.NoteTweet.NoteTweetResults.Result != nil {
		if text := strings.TrimSpace(raw.NoteTweet.NoteTweetResults.Result.Text); text != "" {
			return text
		}
	}
	if raw.Legacy != nil {
		return strings.TrimSpace(raw.Legacy.FullText)
	}
	return ""
}

// extractMedia maps attachments. extended_entities is preferred because only it
// carries video_info; plain entities omits video variants entirely.
func extractMedia(raw *tweetResult) []Media {
	if raw.Legacy == nil {
		return nil
	}

	var rawItems []rawMedia
	switch {
	case raw.Legacy.ExtendedEntities != nil && len(raw.Legacy.ExtendedEntities.Media) > 0:
		rawItems = raw.Legacy.ExtendedEntities.Media
	case raw.Legacy.Entities != nil:
		rawItems = raw.Legacy.Entities.Media
	}
	if len(rawItems) == 0 {
		return nil
	}

	media := make([]Media, 0, len(rawItems))
	for _, item := range rawItems {
		if item.Type == "" || item.MediaURLHTTPS == "" {
			continue
		}

		m := Media{Type: item.Type, URL: item.MediaURLHTTPS}

		if item.Sizes != nil {
			if item.Sizes.Large != nil {
				m.Width, m.Height = item.Sizes.Large.W, item.Sizes.Large.H
			} else if item.Sizes.Medium != nil {
				m.Width, m.Height = item.Sizes.Medium.W, item.Sizes.Medium.H
			}
			if item.Sizes.Small != nil {
				m.PreviewURL = item.MediaURLHTTPS + ":small"
			}
		}

		if item.Type == "video" || item.Type == "animated_gif" {
			m.VideoURL = bestMP4Variant(item)
			if item.VideoInfo != nil {
				m.DurationMs = item.VideoInfo.DurationMillis
			}
		}

		media = append(media, m)
	}
	if len(media) == 0 {
		return nil
	}
	return media
}

// bestMP4Variant picks the highest-bitrate mp4. Variants without a bitrate
// (HLS playlists are filtered out by content type) fall back to the first mp4.
func bestMP4Variant(item rawMedia) string {
	if item.VideoInfo == nil {
		return ""
	}

	type variant struct {
		url     string
		bitrate int
		ranked  bool
	}
	var mp4s []variant
	for _, v := range item.VideoInfo.Variants {
		if v.ContentType != "video/mp4" || v.URL == "" {
			continue
		}
		vr := variant{url: v.URL}
		if v.Bitrate != nil {
			vr.bitrate, vr.ranked = *v.Bitrate, true
		}
		mp4s = append(mp4s, vr)
	}
	if len(mp4s) == 0 {
		return ""
	}

	ranked := make([]variant, 0, len(mp4s))
	for _, v := range mp4s {
		if v.ranked {
			ranked = append(ranked, v)
		}
	}
	if len(ranked) > 0 {
		sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].bitrate > ranked[j].bitrate })
		return ranked[0].url
	}
	return mp4s[0].url
}

// --- Instruction walking -----------------------------------------------------

// collectFromEntry gathers every tweet node an entry can hold. A conversation
// entry may carry a single tweet or a module of several (thread continuations).
func collectFromEntry(e entry, allowTweetDetailCursors bool) ([]*tweetResult, error) {
	var out []*tweetResult
	module := e.Content.TypeName == "TimelineTimelineModule" || e.Content.EntryType == "TimelineTimelineModule"
	exactTweetDetailModule := e.Content.TypeName == "TimelineTimelineModule" && e.Content.EntryType == "TimelineTimelineModule"
	if allowTweetDetailCursors && (e.Content.EntryType == "TimelineTimelineCursor" || e.Content.TypeName == "TimelineTimelineCursor" || e.Content.CursorType != "") {
		if e.Content.EntryType != "TimelineTimelineCursor" || e.Content.TypeName != "TimelineTimelineCursor" {
			return nil, &APIError{Message: "malformed TweetDetail entry cursor: both matching discriminators are required"}
		}
		if e.Content.CursorType != "ShowMoreThreads" && e.Content.CursorType != "Bottom" {
			return nil, &APIError{Message: fmt.Sprintf("unsupported TweetDetail entry cursor type %q", e.Content.CursorType)}
		}
		if strings.TrimSpace(e.Content.Value) == "" {
			return nil, &APIError{Message: fmt.Sprintf("malformed TweetDetail %s entry cursor: empty value", e.Content.CursorType)}
		}
		if e.Content.ItemContent != nil || e.Content.Item != nil || e.Content.Items != nil || len(e.Content.TweetResults) != 0 {
			return nil, &APIError{Message: "malformed TweetDetail entry cursor: mixed cursor and data payload"}
		}
		return nil, nil
	}
	if module && e.Content.Items == nil {
		return nil, &APIError{Message: "malformed timeline module: missing items collection"}
	}
	if module && e.Content.ItemContent != nil {
		return nil, &APIError{Message: "malformed timeline module: mixed direct itemContent and items"}
	}
	if e.Content.Items != nil && len(*e.Content.Items) == 0 && !module {
		return nil, &APIError{Message: "unrecognized timeline entry: untyped empty items collection"}
	}

	push := func(ic *itemContent) error {
		if ic.TweetResults == nil {
			if isKnownNonTweetItemContent(ic) {
				return nil
			}
			return &APIError{Message: fmt.Sprintf("unrecognized timeline item content type %q: missing tweet_results", firstNonEmpty(ic.ItemType, ic.TypeName))}
		}
		if ic.TweetResults.Result == nil {
			// This is X's explicit deleted/withheld tombstone shape. An
			// untyped tweet_results:{} is not safe: it is indistinguishable
			// from a renamed or moved result field.
			if ic.TypeName == "TimelineTweet" || ic.ItemType == "TimelineTweet" {
				return nil
			}
			return &APIError{Message: fmt.Sprintf("unrecognized timeline item content type %q: missing tweet result", firstNonEmpty(ic.ItemType, ic.TypeName))}
		}
		out = append(out, ic.TweetResults.Result)
		return nil
	}

	if e.Content.ItemContent != nil {
		if err := push(e.Content.ItemContent); err != nil {
			return nil, err
		}
	}
	if e.Content.Item != nil {
		if e.Content.Item.ItemContent == nil {
			return nil, &APIError{Message: "malformed timeline item wrapper: missing itemContent"}
		}
		if err := push(e.Content.Item.ItemContent); err != nil {
			return nil, err
		}
	}
	if e.Content.Items != nil {
		for index, item := range *e.Content.Items {
			if allowTweetDetailCursors && exactTweetDetailModule && item.Item != nil && item.Item.ItemContent != nil {
				if cursor, err := validateTweetDetailModuleCursor(item.Item.ItemContent); cursor {
					if err != nil {
						return nil, err
					}
					if item.ItemContent != nil || (item.Content != nil && item.Content.ItemContent != nil) {
						return nil, &APIError{Message: "malformed TweetDetail module cursor: mixed item wrappers"}
					}
					continue
				}
			}

			var contents []*itemContent
			if item.ItemContent != nil {
				contents = append(contents, item.ItemContent)
			}
			if item.Item != nil && item.Item.ItemContent != nil {
				contents = append(contents, item.Item.ItemContent)
			}
			if item.Content != nil && item.Content.ItemContent != nil {
				contents = append(contents, item.Content.ItemContent)
			}
			if len(contents) == 0 {
				return nil, &APIError{Message: fmt.Sprintf("malformed timeline module item %d: missing itemContent", index)}
			}
			for _, content := range contents {
				if err := push(content); err != nil {
					return nil, err
				}
			}
		}
	}
	if e.Content.ItemContent == nil && e.Content.Item == nil && e.Content.Items == nil && e.Content.CursorType == "" {
		if !isKnownNonTweetEntryType(e.Content.TypeName) && !isKnownNonTweetEntryType(e.Content.EntryType) {
			return nil, &APIError{Message: "unrecognized timeline entry: no item content"}
		}
	}
	return out, nil
}

func validateStrictTimelineItemTypes(e entry) error {
	if _, err := consistentDiscriminator(e.Content.EntryType, e.Content.TypeName, "timeline entry content"); err != nil {
		return err
	}
	validate := func(item *itemContent) error {
		if item.typeShapeErr != "" {
			return &APIError{Message: "malformed timeline item discriminator: " + item.typeShapeErr}
		}
		kind, err := consistentDiscriminator(item.ItemType, item.TypeName, "timeline item content")
		if err != nil {
			return err
		}
		if isKnownNonTweetType(kind) && item.TweetResults != nil {
			return &APIError{Message: fmt.Sprintf("non-tweet timeline item %q unexpectedly carries tweet_results", kind)}
		}
		return nil
	}
	if e.Content.ItemContent != nil {
		if err := validate(e.Content.ItemContent); err != nil {
			return err
		}
	}
	if e.Content.Item != nil && e.Content.Item.ItemContent != nil {
		if err := validate(e.Content.Item.ItemContent); err != nil {
			return err
		}
	}
	if e.Content.Items != nil {
		for _, moduleItem := range *e.Content.Items {
			for _, item := range []*itemContent{
				moduleItem.ItemContent,
				itemContentFromItem(moduleItem.Item),
				itemContentFromContent(moduleItem.Content),
			} {
				if item != nil {
					if err := validate(item); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func itemContentFromItem(item *struct {
	ItemContent *itemContent `json:"itemContent"`
}) *itemContent {
	if item == nil {
		return nil
	}
	return item.ItemContent
}

func itemContentFromContent(content *struct {
	ItemContent *itemContent `json:"itemContent"`
}) *itemContent {
	if content == nil {
		return nil
	}
	return content.ItemContent
}

func isKnownNonTweetType(kind string) bool {
	switch kind {
	case "TimelineMessagePrompt", "TimelineLabel", "TimelineSpelling", "TimelineShowAlert", "TimelineUser":
		return true
	default:
		return false
	}
}

// validateTweetDetailModuleCursor recognizes the decorative ShowMore and
// ShowMoreThreads items X has nested beside tweets inside TweetDetail
// conversation modules. Cursor items are non-data: accept only the fully
// typed, non-empty observed shapes, and fail closed if one carries
// tweet_results or conflicts with a tweet discriminator.
func validateTweetDetailModuleCursor(item *itemContent) (bool, error) {
	if item == nil || (item.ItemType != "TimelineTimelineCursor" && item.TypeName != "TimelineTimelineCursor") {
		return false, nil
	}
	if item.typeShapeErr != "" {
		return true, &APIError{Message: "malformed TweetDetail module cursor discriminator: " + item.typeShapeErr}
	}
	kind, err := consistentDiscriminator(item.ItemType, item.TypeName, "TweetDetail module cursor")
	if err != nil {
		return true, err
	}
	if kind != "TimelineTimelineCursor" || item.ItemType == "" || item.TypeName == "" {
		return true, &APIError{Message: "malformed TweetDetail module cursor: both matching discriminators are required"}
	}
	if item.hasTweetResults {
		return true, &APIError{Message: "TweetDetail module cursor unexpectedly carries tweet_results"}
	}
	if item.CursorType != "ShowMore" && item.CursorType != "ShowMoreThreads" {
		return true, &APIError{Message: fmt.Sprintf("unsupported TweetDetail module cursor type %q", item.CursorType)}
	}
	if strings.TrimSpace(item.Value) == "" {
		return true, &APIError{Message: fmt.Sprintf("malformed TweetDetail %s cursor: empty value", item.CursorType)}
	}
	return true, nil
}

func consistentDiscriminator(primary, typeName, context string) (string, error) {
	if primary != "" && typeName != "" && primary != typeName {
		return "", &APIError{Message: fmt.Sprintf("conflicting %s discriminators %q and %q", context, primary, typeName)}
	}
	return firstNonEmpty(primary, typeName), nil
}

func isKnownNonTweetItemContent(item *itemContent) bool {
	return isKnownNonTweetType(firstNonEmpty(item.ItemType, item.TypeName))
}

func isKnownNonTweetEntryType(typeName string) bool {
	switch typeName {
	case "TimelineTimelineCursor", "TimelineMessagePrompt", "TimelineShowAlert":
		return true
	default:
		return false
	}
}

// tweetsFromInstructions maps every usable tweet out of a timeline's
// instructions, de-duplicated, preserving X's ordering.
func tweetsFromInstructions(instructions []instruction, allowTweetDetailCursors bool) ([]Tweet, error) {
	var tweets []Tweet
	seen := make(map[string]bool)
	for _, ins := range instructions {
		for _, e := range ins.Entries {
			nodes, err := collectFromEntry(e, allowTweetDetailCursors)
			if err != nil {
				return nil, err
			}
			for _, node := range nodes {
				t, ok := mapTweet(node)
				if !ok {
					if !isKnownNonTweetResult(node) {
						// One entry X served in a shape mapTweet cannot read
						// (no author, no text). Failing the whole page here
						// cost two full accounts per production multi-fetch
						// run (2026-09-06); the other entries are fine, so
						// skip this one and let the CLI say so.
						reportMalformedEntry(node.unwrap().RestID)
					}
					continue
				}
				if seen[t.ID] {
					continue
				}
				seen[t.ID] = true
				tweets = append(tweets, t)
			}
		}
	}
	return tweets, nil
}

// MalformedEntryHook, when set, is called with the rest_id of every timeline
// entry that carried a tweet-like result the parser could not read and
// skipped. The CLI installs a stderr warning. It is process-wide, so it cannot
// tell which call a skip belongs to: a library caller that needs that should
// use a per-call skipping read (UserTweetsPageAlignedSkipping), whose result
// carries its own skips. It must be safe to call from concurrent goroutines
// (multi-fetch runs pages in parallel in-process).
var MalformedEntryHook func(id string)

func reportMalformedEntry(id string) {
	if MalformedEntryHook != nil {
		MalformedEntryHook(id)
	}
}

func isKnownNonTweetResult(raw *tweetResult) bool {
	raw = raw.unwrap()
	if raw == nil {
		return true
	}
	switch raw.TypeName {
	case "TweetTombstone", "TweetUnavailable", "TimelineTweetTombstone", "TimelineTweetUnavailable":
		return true
	default:
		return false
	}
}

// bottomCursorFromInstructions mirrors bird's extractCursorFromInstructions:
// the first Bottom cursor with a non-empty value, scanning ONLY
// instruction.entries.
//
// That narrowness is deliberate, not an oversight to improve on. X moves the
// Bottom cursor into TimelineReplaceEntry.entry (singular) on later search
// pages, and bird never looks there — which is precisely why `bird search -n 50`
// stops at 40. A more thorough extractor would page further than bird and
// return a different result set.
func bottomCursorFromInstructions(instructions []instruction) string {
	for _, ins := range instructions {
		for _, e := range ins.Entries {
			if e.Content.CursorType == "Bottom" && e.Content.Value != "" {
				return e.Content.Value
			}
		}
	}
	return ""
}

// parseConversation maps every tweet in a TweetDetail response.
func parseConversation(body []byte) ([]Tweet, error) {
	var resp graphQLResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, &APIError{Message: "decoding response: " + err.Error()}
	}

	var instructions []instruction
	if resp.Data.Conversation != nil {
		instructions = resp.Data.Conversation.Instructions
	}

	// X often returns partial errors (a failed translation field, say) alongside
	// perfectly good tweet data. Only treat errors as fatal when nothing usable
	// came back.
	if len(instructions) == 0 && len(resp.Errors) > 0 {
		messages := make([]string, 0, len(resp.Errors))
		for _, e := range resp.Errors {
			messages = append(messages, e.Message)
		}
		return nil, &APIError{Message: strings.Join(messages, ", ")}
	}

	tweets, err := tweetsFromInstructions(instructions, true)
	if err != nil {
		return nil, err
	}
	if len(tweets) == 0 {
		return nil, &APIError{Message: "TweetDetail response contained no usable tweets"}
	}
	return tweets, nil
}

func parseMonitoringConversationTweet(body []byte, tweetID string) (*Tweet, error) {
	var resp graphQLResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, &APIError{Message: "decoding response: " + err.Error()}
	}

	var instructions []instruction
	if resp.Data.Conversation != nil {
		instructions = resp.Data.Conversation.Instructions
	}
	if len(instructions) == 0 && len(resp.Errors) > 0 {
		messages := make([]string, 0, len(resp.Errors))
		for _, e := range resp.Errors {
			messages = append(messages, e.Message)
		}
		return nil, &APIError{Message: strings.Join(messages, ", ")}
	}

	var found *Tweet
	for _, ins := range instructions {
		for _, entry := range ins.Entries {
			nodes, err := collectFromEntry(entry, true)
			if err != nil {
				return nil, err
			}
			for _, node := range nodes {
				if isKnownNonTweetResult(node) {
					continue
				}
				raw := node.unwrap()
				if raw == nil || raw.RestID != tweetID {
					continue
				}
				post, err := mapMonitoringTweet(node)
				if err != nil {
					return nil, err
				}
				if err := validateMonitoringTweetIDs(&post); err != nil {
					return nil, err
				}
				if post.ID == tweetID && found == nil {
					copy := post
					found = &copy
				}
			}
		}
	}
	if found == nil {
		return nil, &APIError{Message: fmt.Sprintf("tweet %s not found in the conversation response", tweetID)}
	}
	return found, nil
}

// --- Type helpers ------------------------------------------------------------

// IsVideo reports whether this attachment has playable video.
func (m Media) IsVideo() bool {
	return m.VideoURL != ""
}

// DownloadURL returns the URL holding the actual asset bytes. For videos this
// is the mp4, never the still thumbnail.
func (m Media) DownloadURL() string {
	if m.VideoURL != "" {
		return m.VideoURL
	}
	return m.URL
}

// IsReply reports whether this tweet sits below the root of a conversation.
func (t Tweet) IsReply() bool {
	if t.InReplyToStatusID != "" {
		return true
	}
	return t.ConversationID != "" && t.ConversationID != t.ID
}

// URL returns a canonical permalink for the tweet.
func (t Tweet) URL() string {
	if t.Author.Username != "" {
		return "https://x.com/" + t.Author.Username + "/status/" + t.ID
	}
	return "https://x.com/i/status/" + t.ID
}
