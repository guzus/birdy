package cmd

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/guzus/birdy/internal/xapi"
	"github.com/guzus/birdy/pkg/tweet"
)

// The mutating commands.
//
// Read-only enforcement is not repeated here on purpose: passthrough.go calls
// ensureBirdCommandAllowed and filterWritableAccounts before dispatching to
// either engine, so BIRDY_READ_ONLY and per-account read_only already cover the
// native path. TestReadOnlyGateCoversNativeWrites pins that, because the gate
// living in the caller is exactly the kind of thing a later refactor drops.
//
// None of these retry. A timed-out CreateTweet may have posted, and a duplicate
// post is worse than a reported failure.

var onlyDigits = regexp.MustCompile(`^\d+$`)

func nativeTweet(ctx context.Context, c *xapi.Client, args nativeArgs, out io.Writer) error {
	text := args.positional
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("tweet: missing text")
	}

	id, err := c.CreateTweet(ctx, text, "")
	if err != nil {
		return fmt.Errorf("failed to post tweet: %w", err)
	}

	fmt.Fprintf(out, "%s Tweet posted successfully!\n", status("ok", "✅", "OK:", args))
	fmt.Fprintf(out, "%s %s\n", label("url", "🔗", "URL:", args), postedTweetURL(id))
	return nil
}

func nativeReply(ctx context.Context, c *xapi.Client, args nativeArgs, out io.Writer) error {
	if len(args.positionals) < 2 {
		return fmt.Errorf("reply: expected a tweet id or url and the reply text")
	}
	target, err := tweet.ExtractTweetID(args.positionals[0])
	if err != nil {
		return err
	}
	text := args.positionals[1]
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("reply: missing text")
	}

	id, err := c.CreateTweet(ctx, text, target)
	if err != nil {
		return fmt.Errorf("failed to post reply: %w", err)
	}

	fmt.Fprintf(out, "%s Reply posted successfully!\n", status("ok", "✅", "OK:", args))
	fmt.Fprintf(out, "%s %s\n", label("url", "🔗", "URL:", args), postedTweetURL(id))
	return nil
}

// postedTweetURL is the /i/status/ form bird prints after a write. It differs
// from Tweet.URL(), which uses the author's handle — not known here without an
// extra lookup bird does not perform either.
func postedTweetURL(id string) string {
	return "https://x.com/i/status/" + id
}

func nativeFollow(ctx context.Context, c *xapi.Client, args nativeArgs, out io.Writer) error {
	return runFriendship(ctx, c, args, out, "follow", "Now following", c.Follow)
}

func nativeUnfollow(ctx context.Context, c *xapi.Client, args nativeArgs, out io.Writer) error {
	return runFriendship(ctx, c, args, out, "unfollow", "Unfollowed", c.Unfollow)
}

func nativeBlock(ctx context.Context, c *xapi.Client, args nativeArgs, out io.Writer) error {
	return runFriendship(ctx, c, args, out, "block", "Blocked", c.Block)
}

func nativeUnblock(ctx context.Context, c *xapi.Client, args nativeArgs, out io.Writer) error {
	return runFriendship(ctx, c, args, out, "unblock", "Unblocked", c.Unblock)
}

func nativeMute(ctx context.Context, c *xapi.Client, args nativeArgs, out io.Writer) error {
	return runFriendship(ctx, c, args, out, "mute", "Muted", c.Mute)
}

func nativeUnmute(ctx context.Context, c *xapi.Client, args nativeArgs, out io.Writer) error {
	return runFriendship(ctx, c, args, out, "unmute", "Unmuted", c.Unmute)
}

// runFriendship resolves a handle or id and applies one user-to-user action.
// action names it in the failure ("failed to follow @x"); verb is the success
// line ("Now following @x"), matching bird's wording for follow/unfollow.
func runFriendship(
	ctx context.Context,
	c *xapi.Client,
	args nativeArgs,
	out io.Writer,
	action, verb string,
	act func(context.Context, string) (string, error),
) error {
	userID, display, err := resolveFollowTarget(ctx, c, args.positional)
	if err != nil {
		return err
	}

	canonical, err := act(ctx, userID)
	if err != nil {
		return fmt.Errorf("failed to %s %s: %w", action, display, err)
	}
	if canonical != "" {
		display = "@" + canonical
	}

	fmt.Fprintf(out, "%s %s %s\n", status("ok", "✅", "OK:", args), verb, display)
	return nil
}

// resolveFollowTarget accepts a handle or a numeric id, mirroring bird: a
// handle is looked up, and an all-digits argument that fails lookup is treated
// as an id rather than an error. Digits too long to be a handle skip the lookup.
func resolveFollowTarget(ctx context.Context, c *xapi.Client, raw string) (userID, display string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fmt.Errorf("missing username or user id")
	}

	numeric := onlyDigits.MatchString(raw)
	// X handles are at most 15 characters, so longer digits can only be an id.
	if numeric && len(raw) > 15 {
		return raw, raw, nil
	}
	if handle := xapi.NormalizeHandle(raw); handle != "" {
		user, lookupErr := c.UserByScreenName(ctx, handle)
		if lookupErr == nil {
			return user.ID, "@" + user.Username, nil
		}
		if !numeric {
			return "", "", fmt.Errorf("failed to find user @%s: %w", handle, lookupErr)
		}
	}
	if numeric {
		return raw, raw, nil
	}
	return "", "", fmt.Errorf("invalid username: %s", raw)
}

// nativeBookmark adds one or more bookmarks. It takes a variadic list like
// unbookmark and reports each id the same way.
func nativeBookmark(ctx context.Context, c *xapi.Client, args nativeArgs, out io.Writer) error {
	return runBookmarks(ctx, args, out, "bookmark", "Bookmarked", "add bookmark", c.CreateBookmark)
}

// nativeUnbookmark removes one or more bookmarks. bird takes a variadic list
// and reports each separately, continuing past a failure so one bad id does not
// abandon the rest.
func nativeUnbookmark(ctx context.Context, c *xapi.Client, args nativeArgs, out io.Writer) error {
	return runBookmarks(ctx, args, out, "unbookmark", "Removed bookmark for", "remove bookmark", c.DeleteBookmark)
}

func runBookmarks(
	ctx context.Context,
	args nativeArgs,
	out io.Writer,
	command, done, failed string,
	act func(context.Context, string) error,
) error {
	if len(args.positionals) == 0 {
		return fmt.Errorf("%s: missing tweet id or url", command)
	}

	failures := bookmarkFailures{action: failed}
	for _, ref := range args.positionals {
		id, err := tweet.ExtractTweetID(ref)
		if err != nil {
			failures.messages = append(failures.messages, fmt.Sprintf("%s: %v", ref, err))
			continue
		}
		if err := act(ctx, id); err != nil {
			failures.messages = append(failures.messages, fmt.Sprintf("%s: %v", id, err))
			if xapi.IsRateLimited(err) {
				failures.rateLimit = err
			}
			continue
		}
		fmt.Fprintf(out, "%s %s %s\n", status("ok", "✅", "OK:", args), done, id)
	}

	if len(failures.messages) > 0 {
		return &failures
	}
	return nil
}

// Keep each item's diagnostic while exposing a rate limit on any item to account rotation.
type bookmarkFailures struct {
	action    string
	messages  []string
	rateLimit error
}

func (e *bookmarkFailures) Error() string {
	return "failed to " + e.action + " for " + strings.Join(e.messages, "; ")
}
func (e *bookmarkFailures) Unwrap() error { return e.rateLimit }
