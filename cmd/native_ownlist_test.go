package cmd

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/guzus/birdy/internal/runner"
	"github.com/guzus/birdy/internal/store"
	"github.com/guzus/birdy/internal/xapi"
)

func TestOwnListsPageWithoutLookingUpTheViewer(t *testing.T) {
	for _, command := range []string{"blocked", "muted"} {
		for _, tc := range []struct {
			name  string
			argv  []string
			count string
			calls int
			want  string
		}{
			{"one page", []string{"--json"}, "20", 1, `"id": "1"`},
			{"all", []string{"--all", "--json"}, "200", 2, `"nextCursor": null`},
			{"all with a page size", []string{"--all", "-n", "5", "--json"}, "5", 2, `"id": "2"`},
			{"max pages", []string{"--all", "--max-pages", "1", "--json"}, "200", 1, `"nextCursor": "next"`},
		} {
			t.Run(command+"/"+tc.name, func(t *testing.T) {
				if !nativeAcceptsFlags(command, tc.argv) {
					t.Fatalf("%s rejects %v", command, tc.argv)
				}
				calls := 0
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					q := r.URL.Query()
					if r.URL.Path != "/list" || q.Get("count") != tc.count || q.Has("user_id") {
						t.Errorf("request %s, want count %s and no user_id", r.URL, tc.count)
					}
					id, next := "1", "next"
					if q.Get("cursor") == "next" {
						id, next = "2", "0"
					}
					fmt.Fprintf(w, `{"users":[{"id_str":%q,"screen_name":"u%s","name":"U"}],"next_cursor_str":%q}`, id, id, next)
				}))
				defer srv.Close()
				c, err := xapi.NewClient(xapi.Credentials{AuthToken: "a", CT0: "b"})
				if err != nil {
					t.Fatal(err)
				}
				c.SetUserListRESTPaths([]string{srv.URL + "/list"})
				c.SetViewerEndpoints([]string{srv.URL + "/viewer"})

				var out bytes.Buffer
				if err := nativeCommands[command](t.Context(), c, parseNativeArgs(tc.argv), &out); err != nil {
					t.Fatal(err)
				}
				if calls != tc.calls || !strings.Contains(out.String(), tc.want) {
					t.Errorf("%d requests, output %s; want %d and %s", calls, out.String(), tc.calls, tc.want)
				}
			})
		}
	}
}

func TestOwnListsRequireAnAccountWhenSeveralAreEnabled(t *testing.T) {
	two := []store.Account{{Name: "a"}, {Name: "b"}, {Name: "off", Disabled: true}}
	for _, argv := range [][]string{{"blocked"}, {"muted", "--json"}, {"--plain", "muted"}} {
		err := requireAccountForOwnList(argv, two)
		if err == nil || !strings.HasSuffix(err.Error(), "choose one with --account (a, b)") {
			t.Errorf("%v: got %v", argv, err)
		}
		if err := requireAccountForOwnList(argv, two[1:]); err != nil {
			t.Errorf("%v with one enabled account: %v", argv, err)
		}
	}
	for _, argv := range [][]string{{"home"}, {"block", "@x"}, {"search", "muted"}, nil} {
		if err := requireAccountForOwnList(argv, two); err != nil {
			t.Errorf("%v: %v", argv, err)
		}
	}
}

func TestRunPassthroughEnforcesTheAccountChoice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeAccountFixtureFile(t, home, []map[string]any{
		{"name": "alpha", "auth_token": "token-a", "ct0": "ct0-a"},
		{"name": "beta", "auth_token": "token-b", "ct0": "ct0-b"},
	})
	t.Setenv("BIRDY_BIRD_PATH", filepath.Join(t.TempDir(), "missing"))
	prevStrategy, prevAccount, prevBird := strategyFlag, accountFlag, birdFlag
	strategyFlag, accountFlag, birdFlag = "round-robin", "", true
	defer func() { strategyFlag, accountFlag, birdFlag = prevStrategy, prevAccount, prevBird }()

	if err := runPassthrough(rootCmd, []string{"muted"}); err == nil || !strings.Contains(err.Error(), "--account (alpha, beta)") {
		t.Fatalf("got %v, want the account choice", err)
	}
	accountFlag = "alpha"
	if err := runPassthrough(rootCmd, []string{"muted"}); err == nil || !strings.Contains(err.Error(), "bird has no muted command") {
		t.Fatalf("got %v, want to get past the account choice", err)
	}
}

// A rate-limited op is retried on another account, which for these commands
// would save a different account's list under the op's name.
func TestMultiFetchRequiresAnAccountForOwnLists(t *testing.T) {
	setupMultiFetchTest(t, "alpha", "beta")
	var ran []string
	multiFetchRun = func(_ context.Context, account *store.Account, _ []string) (runner.Result, string, string, error) {
		ran = append(ran, account.Name)
		return rateLimitedResult()
	}
	manifest := writeMultiFetchManifest(t, MultiFetchOperation{ID: "mine", Args: []string{"muted", "--json"}})

	_, _, err := runMultiFetchCmd(t, "--manifest", manifest, "--output-dir", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), `op "mine": muted: each account has its own list`) || len(ran) != 0 {
		t.Fatalf("err = %v after running on %v, want a refusal before any run", err, ran)
	}

	accountFlag = "beta"
	_, _, _ = runMultiFetchCmd(t, "--manifest", manifest, "--output-dir", t.TempDir())
	if len(ran) != 1 || ran[0] != "beta" {
		t.Fatalf("pinned run used %v, want only beta", ran)
	}
}

func TestOwnListsWalkPastEmptyPages(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pages map[string]string
		want  string
	}{
		{"empty page", map[string]string{"": "1:c1", "c1": ":c2", "c2": "2:0"}, ""},
		{"looping cursor", map[string]string{"": "1:c1", "c1": ":c2", "c2": ":c1"}, "list is incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				id, next, _ := strings.Cut(tc.pages[r.URL.Query().Get("cursor")], ":")
				users := ""
				if id != "" {
					users = fmt.Sprintf(`{"id_str":%q,"screen_name":"u","name":"U"}`, id)
				}
				fmt.Fprintf(w, `{"users":[%s],"next_cursor_str":%q}`, users, next)
			}))
			defer srv.Close()
			c, err := xapi.NewClient(xapi.Credentials{AuthToken: "a", CT0: "b"})
			if err != nil {
				t.Fatal(err)
			}
			c.SetUserListRESTPaths([]string{srv.URL})
			var out bytes.Buffer
			err = nativeBlocked(t.Context(), c, parseNativeArgs([]string{"--all", "--json"}), &out)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil || !strings.Contains(out.String(), `"id": "2"`) {
				t.Fatalf("err = %v, output %s; want the user after the empty page", err, out.String())
			}
		})
	}
}
