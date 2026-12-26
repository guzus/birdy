package xapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestBlockAndMuteDefaultEndpoints(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, method, path string
		call               func(*Client) error
	}{
		{"blocked", "GET", "blocks/list", func(c *Client) error { _, err := c.Blocked(ctx, 5, "7"); return err }},
		{"muted", "GET", "mutes/users/list", func(c *Client) error { _, err := c.Muted(ctx, 5, "7"); return err }},
		{"mute", "POST", "mutes/users/create", func(c *Client) error { _, err := c.Mute(ctx, "42"); return err }},
		{"unmute", "POST", "mutes/users/destroy", func(c *Client) error { _, err := c.Unmute(ctx, "42"); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewClient(Credentials{AuthToken: "a", CT0: "b"})
			if err != nil {
				t.Fatal(err)
			}
			var tried []string
			c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				q := r.URL.Query()
				if r.Method == "GET" && (q.Get("count") != "5" || q.Get("cursor") != "7" || q.Has("user_id")) {
					t.Errorf("query = %s", r.URL.RawQuery)
				}
				r.URL.RawQuery = ""
				tried = append(tried, r.Method+" "+r.URL.String())
				return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("down")), Header: http.Header{}}, nil
			})
			if err := tc.call(c); err == nil {
				t.Fatal("expected an error")
			}
			want := tc.method + " https://x.com/i/api/1.1/" + tc.path + ".json"
			if tc.method == http.MethodGet {
				want += " GET https://api.twitter.com/1.1/" + tc.path + ".json"
			}
			if got := strings.Join(tried, " "); got != want {
				t.Errorf("tried %s, want %s", got, want)
			}
		})
	}
}

func TestMuteDoesNotReplayOrReportUnconfirmedWrites(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", 307, ""},
		{"challenge", 200, "<html>Sign in</html>"},
		{"empty object", 200, "{}"},
		{"unrelated code", 403, `{"errors":[{"code":160,"message":"denied"}]}`},
		{"rate limited", 429, "slow down"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewClient(Credentials{AuthToken: "a", CT0: "b"})
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			c.httpClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: http.Header{"Location": {"/again"}}}, nil
			})
			_, err = c.Mute(t.Context(), "42")
			if err == nil || calls != 1 || (tc.status == 429 && !IsRateLimited(err)) {
				t.Fatalf("got %v after %d calls, want an error after one POST", err, calls)
			}
		})
	}
}

func TestBlockedKeepsTheAccountLock(t *testing.T) {
	c, err := NewClient(Credentials{AuthToken: "a", CT0: "b"})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	c.httpClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		status, body := 403, `{"errors":[{"code":326,"message":"To protect our users, this account is temporarily locked."}]}`
		if calls > 1 {
			status, body = 401, "unauthorized"
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})
	if _, err := c.Blocked(context.Background(), 5, ""); !IsAccountLocked(err) || calls != 1 {
		t.Fatalf("err = %v after %d requests, want the lock after one", err, calls)
	}
}
