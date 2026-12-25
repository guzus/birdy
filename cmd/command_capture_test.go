package cmd

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/guzus/birdy/internal/store"
)

func TestNativeInvocation(t *testing.T) {
	setupMultiFetchTest(t, "alpha")
	for _, tc := range []struct{ argv, want []string }{
		{[]string{"--plain", "check"}, []string{"check", "--plain"}},
		{[]string{"--no-color", "123456789", "--json"}, []string{"read", "--no-color", "123456789", "--json"}},
		{[]string{"trending", "--sports", "--json"}, []string{"news", "--sports", "--json"}},
		{[]string{"trending", "--with-tweets"}, nil},
		{[]string{"home", "--json=false"}, nil},
		{[]string{"following", "--user"}, nil},
	} {
		before := slices.Clone(tc.argv)
		if got := nativeInvocation(tc.argv); !slices.Equal(got, tc.want) || !slices.Equal(tc.argv, before) {
			t.Errorf("selection for %q: got %q, want %q; original argv now %q", before, got, tc.want, tc.argv)
		}
	}
}

func TestCaptureRejectsSurplusWriteOperandsBeforeExecution(t *testing.T) {
	setupMultiFetchTest(t, "alpha")
	t.Setenv("BIRDY_BIRD_PATH", filepath.Join(t.TempDir(), "missing"))
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	http.DefaultTransport = commandRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("surplus operands reached the network")
		return nil, nil
	})
	for _, argv := range [][]string{{"tweet", "", "another"}, {"follow", "-", "another"}, {"reply", "12345678", "text", "another"}} {
		res, _, stderr, err := runCommandCapture(t.Context(), &store.Account{AuthToken: "t", CT0: "c"}, argv)
		if err != nil || res.ExitCode == 0 || !strings.Contains(stderr, "too many arguments") {
			t.Fatalf("%v: exit %d, stderr %q, err %v", argv, res.ExitCode, stderr, err)
		}
	}
	parsed := parseNativeArgs([]string{"--", "--help"})
	if parsed.positional != "--help" || helpRequested([]string{"--", "--help"}) {
		t.Fatal("literal operand after -- changed")
	}
}

func TestCaptureHonorsCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, _, err := runCommandCapture(ctx, &store.Account{AuthToken: "t", CT0: "c"}, []string{"check"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("capture returned %v", err)
	}
}

type commandRoundTripFunc func(*http.Request) (*http.Response, error)

func (f commandRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// bookmark, block and unblock exist only in birdy. When the native path
// declines one, handing it to bird would only produce bird's "unknown
// command", so birdy names the reason instead and never starts bird.
func TestBirdyOnlyCommandsDoNotFallBackToBird(t *testing.T) {
	setupMultiFetchTest(t, "alpha")
	t.Setenv("BIRDY_BIRD_PATH", filepath.Join(t.TempDir(), "missing"))
	account := &store.Account{AuthToken: "t", CT0: "c"}

	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"block", "@spammer", "--json"}, "block: --json is not supported, and bird has no block command"},
		{[]string{"--plain", "unblock", "@spammer", "--media", "x.png"}, "unblock: --media is not supported, and bird has no unblock command"},
		{[]string{"muted", "--user", "1"}, "muted: --user is not supported, and bird has no muted command"},
		{[]string{"bookmark", "1900000000000000001", "-n", "5"}, "bookmark: -n is not supported, and bird has no bookmark command"},
	} {
		res, _, stderr, err := runCommandCapture(t.Context(), account, tc.argv)
		if err != nil || res.ExitCode == 0 || stderr != tc.want {
			t.Errorf("%v: exit %d, stderr %q, err %v; want stderr %q", tc.argv, res.ExitCode, stderr, err, tc.want)
		}
	}

	t.Setenv("BIRDY_USE_BIRD", "1")
	res, _, stderr, err := runCommandCapture(t.Context(), account, []string{"block", "@spammer"})
	if err != nil || res.ExitCode == 0 || !strings.Contains(stderr, "bird has no block command, so it cannot run with --bird") {
		t.Errorf("BIRDY_USE_BIRD: exit %d, stderr %q, err %v", res.ExitCode, stderr, err)
	}
}

func TestBirdyOnlyFallbackErrorIgnoresOtherCommands(t *testing.T) {
	t.Setenv("BIRDY_USE_BIRD", "1")
	for _, argv := range [][]string{{"follow", "@x", "--json"}, {"unbookmark", "1"}, {"home"}, nil} {
		if err := birdyOnlyFallbackError(argv); err != nil {
			t.Errorf("%v: got %v, want nil", argv, err)
		}
	}
	t.Setenv("BIRDY_USE_BIRD", "")
	if err := birdyOnlyFallbackError([]string{"block", "@x"}); err != nil {
		t.Errorf("a native-served block must not be refused: %v", err)
	}
}
