package xapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func mutateClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	c, err := NewClient(Credentials{AuthToken: "a", CT0: "b"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c.SetBaseURL(srv.URL)
	return c
}

// A 404 on the per-operation URL means the hash rotated. X still accepts the
// same payload at the bare GraphQL root, where the query id in the body routes
// it — so the fallback must be tried before giving up.
func TestGraphQLMutateFallsBackToTheRoot(t *testing.T) {
	var paths []string
	c := mutateClient(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		// Anything with an operation segment 404s; the bare root succeeds.
		if strings.Contains(r.URL.Path, "CreateTweet") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"data":{"create_tweet":{"tweet_results":{"result":{"rest_id":"7"}}}}}`))
	})

	id, err := c.CreateTweet(context.Background(), "hi", "")
	if err != nil {
		t.Fatalf("CreateTweet: %v", err)
	}
	if id != "7" {
		t.Errorf("id = %q, want 7", id)
	}
	if len(paths) < 2 {
		t.Fatalf("expected a fallback request, got paths %v", paths)
	}
}

// A non-404 failure is a real error. Retrying it risks a duplicate post, so it
// must surface after exactly one attempt.
func TestGraphQLMutateDoesNotRetryNon404(t *testing.T) {
	var hits atomic.Int32
	c := mutateClient(t, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"errors":[{"message":"nope"}]}`))
	})

	if _, err := c.CreateTweet(context.Background(), "hi", ""); err == nil {
		t.Fatal("expected an error")
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("made %d requests; a write must be attempted once", got)
	}
}

func TestCreateTweetRejectsEmptyText(t *testing.T) {
	var hits atomic.Int32
	c := mutateClient(t, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{}`))
	})

	if _, err := c.CreateTweet(context.Background(), "   ", ""); err == nil {
		t.Fatal("expected an error for whitespace-only text")
	}
	if hits.Load() != 0 {
		t.Error("empty text must not reach X")
	}
}

func TestParseCreatedTweetIDSurfacesErrorCodes(t *testing.T) {
	_, err := parseCreatedTweetID([]byte(`{"errors":[{"message":"duplicate","code":187}]}`))
	if err == nil {
		t.Fatal("expected an error")
	}
	// bird formats a coded error as "message (code)"; the code is the part that
	// tells a caller a duplicate from a rate limit.
	if !strings.Contains(err.Error(), "duplicate (187)") {
		t.Errorf("got %v, want the code included", err)
	}
}

// Code 160 means the requested end state already holds. For an idempotent verb
// that is success, not failure — following someone already followed is a no-op.
func TestFollowTreatsAlreadyFollowingAsSuccess(t *testing.T) {
	c := mutateClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"errors":[{"code":160,"message":"You've already requested to follow"}]}`))
	})
	c.SetFriendshipEndpoints([]string{c.baseURL + "/friendships/create.json"})

	if _, err := c.Follow(context.Background(), "123"); err != nil {
		t.Errorf("code 160 should be success, got %v", err)
	}
}

// A definite answer must not fall through to the GraphQL retry, which would
// report the same thing less clearly and spend another request.
func TestFollowStopsOnTerminalErrors(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"blocked", `{"errors":[{"code":162,"message":"blocked"}]}`, "blocked from following"},
		{"not found", `{"errors":[{"code":108,"message":"no such user"}]}`, "User not found"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			c := mutateClient(t, func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(tc.body))
			})
			c.SetFriendshipEndpoints([]string{c.baseURL + "/friendships/create.json"})

			_, err := c.Follow(context.Background(), "123")
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want it to mention %q", err, tc.want)
			}
			if got := hits.Load(); got != 1 {
				t.Errorf("a terminal answer must not retry; got %d requests", got)
			}
		})
	}
}

func TestFollowReturnsCanonicalScreenName(t *testing.T) {
	c := mutateClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"id_str":"123","screen_name":"Guzus"}`))
	})
	c.SetFriendshipEndpoints([]string{c.baseURL + "/friendships/create.json"})

	name, err := c.Follow(context.Background(), "123")
	if err != nil {
		t.Fatalf("Follow: %v", err)
	}
	if name != "Guzus" {
		t.Errorf("screen name = %q, want the canonical casing X returned", name)
	}
}

// An errors array alongside a 200 is still a failure.
func TestDeleteBookmarkSurfaces200Errors(t *testing.T) {
	c := mutateClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"errors":[{"message":"not bookmarked"}]}`))
	})
	if err := c.DeleteBookmark(context.Background(), "1900000000000000001"); err == nil {
		t.Fatal("expected an error reported alongside HTTP 200")
	}
}

func TestCreateBookmarkSendsTheTweetID(t *testing.T) {
	var path, body string
	c := mutateClient(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Write([]byte(`{"data":{"tweet_bookmark_put":"Done"}}`))
	})
	if err := c.CreateBookmark(context.Background(), "1900000000000000001"); err != nil {
		t.Fatalf("CreateBookmark: %v", err)
	}
	if !strings.HasSuffix(path, "/CreateBookmark") {
		t.Errorf("path = %q, want the CreateBookmark operation", path)
	}
	if !strings.Contains(body, `"tweet_id":"1900000000000000001"`) || !strings.Contains(body, `"queryId":"`) {
		t.Errorf("body = %s, want tweet_id and queryId", body)
	}
}

func TestCreateBookmarkSurfaces200Errors(t *testing.T) {
	c := mutateClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"errors":[{"message":"nope"}]}`))
	})
	if err := c.CreateBookmark(context.Background(), "1900000000000000001"); err == nil {
		t.Fatal("expected an error reported alongside HTTP 200")
	}
}

func TestBlockAndMutePostTheUserID(t *testing.T) {
	cases := []struct {
		name string
		act  func(*Client) (string, error)
		path string
	}{
		{"block", func(c *Client) (string, error) { return c.Block(context.Background(), "42") }, "/blocks/create.json"},
		{"unblock", func(c *Client) (string, error) { return c.Unblock(context.Background(), "42") }, "/blocks/destroy.json"},
		{"mute", func(c *Client) (string, error) { return c.Mute(context.Background(), "42") }, "/mutes/users/create.json"},
		{"unmute", func(c *Client) (string, error) { return c.Unmute(context.Background(), "42") }, "/mutes/users/destroy.json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath, form, method, csrf string
			c := mutateClient(t, func(w http.ResponseWriter, r *http.Request) {
				gotPath, method, csrf = r.URL.Path, r.Method, r.Header.Get("x-csrf-token")
				b, _ := io.ReadAll(r.Body)
				form = string(b)
				w.Write([]byte(`{"id_str":"42","screen_name":"Spammer"}`))
			})
			c.SetBlockEndpoints([]string{c.baseURL + tc.path})
			c.SetMuteEndpoints([]string{c.baseURL + tc.path})

			name, err := tc.act(c)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if name != "Spammer" {
				t.Errorf("screen name = %q, want Spammer", name)
			}
			if method != http.MethodPost || gotPath != tc.path || csrf != "b" {
				t.Errorf("request = %s %s csrf %q", method, gotPath, csrf)
			}
			if form != "skip_status=true&user_id=42" {
				t.Errorf("form = %q", form)
			}
		})
	}
}

func TestBlockDefaultsToTheV11Endpoints(t *testing.T) {
	c, err := NewClient(Credentials{AuthToken: "a", CT0: "b"})
	if err != nil {
		t.Fatal(err)
	}
	// A stub transport records the URLs tried; no request leaves the process.
	var tried []string
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		tried = append(tried, r.URL.String())
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("down")), Header: http.Header{}}, nil
	})
	if _, err := c.Block(context.Background(), "42"); err == nil {
		t.Fatal("expected an error")
	}
	want := []string{"https://x.com/i/api/1.1/blocks/create.json", "https://api.twitter.com/1.1/blocks/create.json"}
	if strings.Join(tried, " ") != strings.Join(want, " ") {
		t.Errorf("tried %v, want %v (and no GraphQL fallback)", tried, want)
	}
}

// A missing account is a final answer; trying the next endpoint would spend a
// request to learn the same thing.
func TestBlockStopsOnUserNotFound(t *testing.T) {
	for _, code := range []string{"50", "108"} {
		t.Run(code, func(t *testing.T) {
			var hits atomic.Int32
			c := mutateClient(t, func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"errors":[{"code":` + code + `,"message":"gone"}]}`))
			})
			c.SetBlockEndpoints([]string{c.baseURL + "/blocks/create.json", c.baseURL + "/blocks/create.json"})

			_, err := c.Block(context.Background(), "42")
			if err == nil || !strings.Contains(err.Error(), "User not found") {
				t.Fatalf("err = %v, want User not found", err)
			}
			if got := hits.Load(); got != 1 {
				t.Errorf("a terminal answer must not retry; got %d requests", got)
			}
		})
	}
}

func TestBlockReportsOtherCodes(t *testing.T) {
	c := mutateClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"errors":[{"code":64,"message":"Your account is suspended"}]}`))
	})
	c.SetBlockEndpoints([]string{c.baseURL + "/blocks/create.json"})

	_, err := c.Block(context.Background(), "42")
	if err == nil || !strings.Contains(err.Error(), "Your account is suspended (code 64)") {
		t.Fatalf("err = %v, want X's message and code", err)
	}
}

// A 429 decoded from X's envelope must still read as a rate limit, or account
// rotation keeps choosing the exhausted account.
func TestBlockKeepsTheRateLimit(t *testing.T) {
	c := mutateClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"errors":[{"code":88,"message":"Rate limit exceeded"}]}`))
	})
	c.SetBlockEndpoints([]string{c.baseURL + "/blocks/create.json"})

	_, err := c.Block(context.Background(), "42")
	if !IsRateLimited(err) {
		t.Fatalf("err = %v, want a rate limit", err)
	}
	if !strings.Contains(err.Error(), "Rate limit exceeded (code 88)") {
		t.Errorf("err = %v, want X's message and code", err)
	}
}

func TestClassifiersKeepTransportFacts(t *testing.T) {
	classifiers := map[string]func(*APIError) *APIError{
		"friendship": classifyFriendshipError,
		"block":      classifyBlockError,
	}
	for name, classify := range classifiers {
		t.Run(name, func(t *testing.T) {
			limited := classify(&APIError{
				StatusCode:  http.StatusTooManyRequests,
				RateLimited: true,
				Message:     `{"errors":[{"code":88,"message":"Rate limit exceeded"}]}`,
			})
			if limited == nil || !IsRateLimited(limited) || limited.StatusCode != http.StatusTooManyRequests || limited.Code != 88 {
				t.Errorf("429 decoded as %+v, want RateLimited with status 429 and code 88", limited)
			}

			locked := classify(&APIError{
				StatusCode:    http.StatusForbidden,
				AccountLocked: true,
				Message:       `{"errors":[{"code":326,"message":"this account is temporarily locked"}]}`,
			})
			if locked == nil || !IsAccountLocked(locked) {
				t.Errorf("locked session decoded as %+v, want AccountLocked", locked)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
