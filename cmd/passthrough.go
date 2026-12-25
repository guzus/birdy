package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/guzus/birdy/internal/birdtool"
	"github.com/guzus/birdy/internal/rotation"
	"github.com/guzus/birdy/internal/runner"
	"github.com/guzus/birdy/internal/state"
	"github.com/guzus/birdy/internal/store"
	"github.com/guzus/birdy/internal/vpn"
	"github.com/guzus/birdy/internal/xapi"
	"github.com/spf13/cobra"
	"net"
)

func runPassthrough(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return cmd.Help()
	}
	errOut := cmd.ErrOrStderr()

	st, err := store.Open()
	if err != nil {
		return fmt.Errorf("opening account store: %w", err)
	}
	printStoreWarning(errOut, st)

	if st.Len() == 0 {
		return fmt.Errorf("no accounts configured\nRun: birdy account add <name>")
	}

	var account *store.Account
	var rs *state.State

	if accountFlag != "" {
		account, err = st.Get(accountFlag)
		if err != nil {
			return err
		}
	} else {
		if err := requireAccountForOwnList(args, st.List()); err != nil {
			return err
		}
		strat, err := rotation.ParseStrategy(strategyFlag)
		if err != nil {
			return err
		}

		rs, err = state.Load()
		if err != nil {
			return fmt.Errorf("loading rotation state: %w", err)
		}
		printStateWarning(errOut, rs)

		accounts := st.List()
		if blocked, name := isMutatingBirdCommand(args); blocked {
			accounts = filterWritableAccounts(accounts)
			if len(accounts) == 0 {
				return fmt.Errorf("no writable accounts configured for %q", name)
			}
		}

		account, err = rotation.Pick(accounts, strat, rs.LastUsedName)
		if err != nil {
			return err
		}

	}

	if err := ensureBirdCommandAllowed(account, args); err != nil {
		return err
	}

	if verboseFlag {
		fmt.Fprintf(errOut, "[birdy] using account: %s\n", account.Name)
	}

	// Serve the command in-process when birdy implements it. Falling through to
	// bird keeps commands that have not been ported working, and --bird forces
	// the bird path for anything.
	if native := nativeInvocation(args); native != nil {
		if verboseFlag {
			fmt.Fprintf(errOut, "[birdy] engine: native (go)\n")
		}
		ctx := cmd.Context()
		if ctx == nil {
			// cobra leaves Context nil unless the caller used ExecuteContext.
			ctx = context.Background()
		}
		route, closeRoute, err := newCommandCapture(errOut, false)
		if err != nil {
			return err
		}
		defer closeRoute()
		err = route.runNative(ctx, account, native, cmd.OutOrStdout(), errOut)
		rateLimited := xapi.IsRateLimited(err)
		if rateLimited && verboseFlag {
			fmt.Fprintf(errOut, "[birdy] %s hit a rate limit (HTTP 429)\n", account.Name)
		}
		recordNativeUsage(errOut, st, rs, account, err)
		return err
	}
	if err := birdyOnlyFallbackError(args); err != nil {
		return err
	}
	if verboseFlag {
		fmt.Fprintf(errOut, "[birdy] engine: bird (node)\n")
	}

	// Spin up a per-invocation SOCKS5 bridge when --vpn is set, so this
	// bird call goes out through a NordVPN exit IP. Bridge dies with
	// defer; per-invocation control means each birdy call can pick a
	// different exit by passing --vpn-server NAME or by random rotation
	// from the configured pool.
	runOpts := runner.Options{}
	var bridge *vpn.Bridge
	if vpnFlag || vpnServerFlag != "" {
		b, env, err := startVPN(errOut)
		if err != nil {
			return err
		}
		bridge = b
		runOpts.ExtraEnv = env
		defer bridge.Stop()
	}

	res, err := runner.RunWith(account, args, runOpts)
	if err != nil {
		return err
	}

	if err := st.RecordUsage(account.Name); err != nil {
		return err
	}
	if res.RateLimited {
		if err := st.RecordRateLimit(account.Name); err != nil {
			return err
		}
		if verboseFlag {
			fmt.Fprintf(errOut, "[birdy] %s hit a rate limit (HTTP 429)\n", account.Name)
		}
	}
	if err := st.Save(); err != nil {
		return fmt.Errorf("saving account store: %w", err)
	}
	if rs != nil {
		rs.LastUsedName = account.Name
		if err := rs.Save(); err != nil {
			return fmt.Errorf("saving rotation state: %w", err)
		}
	}

	if res.ExitCode != 0 {
		// Stop the bridge explicitly before os.Exit, since os.Exit skips
		// deferred cleanup. The OS would reclaim the listener socket on
		// process exit anyway, but this is the tidy form.
		if bridge != nil {
			bridge.Stop()
		}
		os.Exit(res.ExitCode)
	}
	return nil
}

// ownListCommands answer from a list that differs per account, so letting
// rotation choose would return somebody else's answer without saying so, and a
// --cursor from one account means nothing to the next. Every caller that picks
// an account by rotation checks this first.
var ownListCommands = map[string]bool{"blocked": true, "muted": true}

func requireAccountForOwnList(args []string, accounts []store.Account) error {
	command := firstBirdCommand(args)
	if !ownListCommands[command] || helpRequested(args) {
		return nil
	}
	var names []string
	for _, account := range accounts {
		if !account.Disabled {
			names = append(names, account.Name)
		}
	}
	if len(names) < 2 {
		return nil
	}
	return fmt.Errorf("%s: each account has its own list; choose one with --account (%s)", command, strings.Join(names, ", "))
}

// vpnDialer resolves the configured SOCKS5 exit into a Go dialer.
//
// The native engine needs no HTTP CONNECT bridge and no undici: Go's transport
// takes a dialer directly. startVPN below still exists for the --bird path,
// which runs Node and does need the bridge.
func vpnDialer(errOut io.Writer) (func(ctx context.Context, network, addr string) (net.Conn, error), error) {
	cfg, err := vpn.Load()
	if err != nil {
		return nil, fmt.Errorf("loading vpn config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	server, err := cfg.PickServer(vpnServerFlag)
	if err != nil {
		return nil, err
	}

	dial, err := vpn.DialContext(server, cfg.Port, cfg.User, cfg.Password)
	if err != nil {
		return nil, err
	}
	if verboseFlag {
		fmt.Fprintf(errOut, "[birdy] vpn: routing through %s:%d\n", server, cfg.Port)
	}
	return dial, nil
}

// startVPN loads the VPN config, picks a server, starts the local
// CONNECT→SOCKS5 bridge, and returns the env vars to pass through to bird:
//
//	HTTPS_PROXY=http://127.0.0.1:<bridge-port>
//	NODE_OPTIONS=--require=<path-to-bootstrap.js>
//
// The bootstrap.js calls undici.setGlobalDispatcher so bird's fetch()
// routes through the bridge (Node fetch does NOT honor HTTPS_PROXY
// natively as of Node 26).
func startVPN(errOut io.Writer) (*vpn.Bridge, []string, error) {
	cfg, err := vpn.Load()
	if err != nil {
		return nil, nil, fmt.Errorf("loading vpn config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	server, err := cfg.PickServer(vpnServerFlag)
	if err != nil {
		return nil, nil, err
	}
	if !vpn.UndiciInstalled() {
		return nil, nil, fmt.Errorf(
			"VPN bootstrap requires undici; run: birdy vpn install-deps",
		)
	}
	bridge, err := vpn.Start(server, cfg.Port, cfg.User, cfg.Password)
	if err != nil {
		return nil, nil, fmt.Errorf("starting vpn bridge: %w", err)
	}
	bootstrap, err := vpn.BootstrapPath()
	if err != nil {
		bridge.Stop()
		return nil, nil, fmt.Errorf("writing vpn bootstrap: %w", err)
	}
	undiciDir, err := vpn.UndiciDir()
	if err != nil {
		bridge.Stop()
		return nil, nil, fmt.Errorf("resolving undici path: %w", err)
	}
	if verboseFlag {
		fmt.Fprintf(errOut, "[birdy] vpn: routing through %s:%d\n", server, cfg.Port)
	}
	return bridge, []string{
		"HTTPS_PROXY=http://" + bridge.Addr(),
		"NODE_OPTIONS=--require=" + bootstrap,
		"BIRDY_UNDICI_PATH=" + undiciDir,
	}, nil
}

func readOnlyModeEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BIRDY_READ_ONLY"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func firstBirdCommand(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		a := strings.TrimSpace(strings.ToLower(arg))
		if a == "" {
			continue
		}
		if a == "--" {
			for j := i + 1; j < len(args); j++ {
				next := strings.TrimSpace(strings.ToLower(args[j]))
				if next != "" {
					return next
				}
			}
			return ""
		}
		if strings.HasPrefix(a, "--") {
			if strings.Contains(a, "=") {
				continue
			}
			if shouldSkipFlagValue(args, i) {
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			if len(a) == 2 && shouldSkipFlagValue(args, i) {
				i++
			}
			continue
		}
		return a
	}
	return ""
}

func shouldSkipFlagValue(args []string, flagIdx int) bool {
	idx := flagIdx + 1
	if flagIdx < 0 || idx < 0 || idx >= len(args) {
		return false
	}
	name := strings.TrimPrefix(args[flagIdx], "--")
	if slices.Contains(birdBoolProgramFlags, name) {
		return false
	}
	if slices.Contains(birdValueProgramFlags, name) || slices.Contains(birdRepeatProgramFlags, name) {
		return true
	}
	value := strings.TrimSpace(strings.ToLower(args[idx]))
	return value != "" && value != "--" && !strings.HasPrefix(value, "-") && !isKnownBirdCommand(value)
}

func isKnownBirdCommand(arg string) bool {
	if arg == "" || strings.HasPrefix(arg, "-") {
		return false
	}
	if nativeSupports(nativeCommandName(arg)) || birdtool.APIAllowed(arg) {
		return true
	}
	if _, ok := readOnlyBlockedBirdCommands[arg]; ok {
		return true
	}
	return false
}
