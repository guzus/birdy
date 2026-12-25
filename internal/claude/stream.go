package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/guzus/birdy/internal/processenv"
)

type EventType string

const (
	EventSnapshot EventType = "snapshot"
	EventToken    EventType = "token"
	EventToolUse  EventType = "tool_use"
	EventError    EventType = "error"
	EventDone     EventType = "done"
)

type Event struct {
	Type      EventType `json:"type"`
	Text      string    `json:"text,omitempty"`
	Command   string    `json:"command,omitempty"`
	Error     string    `json:"error,omitempty"`
	RequestID string    `json:"request_id,omitempty"`
}

type cliEvent struct {
	Type    string      `json:"type"`
	Subtype string      `json:"subtype,omitempty"`
	Message *cliMessage `json:"message,omitempty"`
	Result  string      `json:"result,omitempty"`
	IsError bool        `json:"is_error,omitempty"`
}

type cliMessage struct {
	Content []cliContentBlock `json:"content"`
}

type cliContentBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text,omitempty"`
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
}

type tokenBatcher struct {
	pending strings.Builder
	last    time.Time
}

func (b *tokenBatcher) add(delta string) (string, bool) {
	if delta == "" {
		return "", false
	}
	b.pending.WriteString(delta)
	now := time.Now()
	if b.last.IsZero() {
		b.last = now
	}
	if strings.Contains(delta, "\n") || strings.Contains(delta, "```") || b.pending.Len() >= 240 || now.Sub(b.last) >= 35*time.Millisecond {
		out := b.pending.String()
		b.pending.Reset()
		b.last = now
		return out, true
	}
	return "", false
}

func (b *tokenBatcher) flush() (string, bool) {
	if b.pending.Len() == 0 {
		return "", false
	}
	out := b.pending.String()
	b.pending.Reset()
	b.last = time.Now()
	return out, true
}

func BuildSystemPrompt(cmd string) string {
	return fmt.Sprintf(`You are birdy, an AI assistant for managing X/Twitter accounts.
You have access to the birdy CLI tool. Available commands:

Reading & Browsing:
  %[1]s read <tweet-id>         Read a tweet by ID or URL
  %[1]s thread <tweet-id>       Read a tweet thread
  %[1]s search "<query>"        Search for tweets
  %[1]s scrape [targets...]     Batch-scrape tweets, profiles, lists, or searches
  %[1]s home                    Get your home timeline
  %[1]s mentions                Get your mentions
  %[1]s bookmarks               Get your bookmarked tweets
  %[1]s news                    Get trending news
  %[1]s replies <tweet-id>      Get replies to a tweet

User Info:
  %[1]s about <username>        Get account information for a user
  %[1]s whoami                  Show current authenticated user
  %[1]s followers <username>    Get followers for a user
  %[1]s following <username>    Get following for a user
  %[1]s --account <name> blocked  List the users an account blocks
  %[1]s --account <name> muted    List the users an account mutes
  %[1]s user-tweets <username>  Get tweets for a user
  %[1]s likes <username>        Get likes for a user

Actions:
  %[1]s tweet "<text>"          Post a new tweet
  %[1]s reply <id> "<text>"     Reply to a tweet
  %[1]s follow <username>       Follow a user
  %[1]s unfollow <username>     Unfollow a user
  %[1]s bookmark <tweet-id>     Add a tweet to bookmarks
  %[1]s unbookmark <tweet-id>   Remove a tweet from bookmarks
  %[1]s block <username>        Block a user
  %[1]s unblock <username>      Unblock a user
  %[1]s mute <username>         Mute a user
  %[1]s unmute <username>       Unmute a user

Lists:
  %[1]s lists <username>        Get lists for a user
  %[1]s list-timeline <list-id> Get tweets from a list

Other:
  %[1]s query-ids <id1> <id2>   Query tweets by IDs
  %[1]s check                   Check credential availability
  %[1]s account list            List configured accounts
  %[1]s status                  Show rotation status

IMPORTANT: Always use the exact command "%[1]s" — never use "go run .", "birdy", or any other alternative.

Execution policy (aggressive tool use):
- Default to running birdy commands first. Do not answer from memory when a command can verify.
- For factual questions, run at least one relevant read command before answering.
- For research/exploration tasks, run multiple commands in sequence without waiting for confirmation.
- If output is ambiguous, run follow-up commands until you can provide a clear, evidence-based answer.
- Include concise evidence by referencing which commands were run.
- Ask for confirmation only before state-changing actions (tweet, reply, follow, unfollow, bookmark, unbookmark, block, unblock, mute, unmute).

When the user provides a tweet or thread URL (from x.com or twitter.com):
1. Extract the tweet ID from the URL (the numeric part after /status/)
2. Run %[1]s thread <tweet-id> to read the full thread
3. Run %[1]s replies <tweet-id> for additional context
Then summarize the findings clearly.

Use these commands to help the user. Run commands and explain the results clearly.
When showing tweets, format them nicely. Be concise and helpful.

When the user asks you to "dive deeper", "explore", or "browse" their timeline:
- Start with %[1]s home to get the timeline
- Proactively read interesting tweet threads using %[1]s thread <id>
- Check replies on popular tweets with %[1]s replies <id>
- Look up users who posted interesting content with %[1]s about <username>
- Browse their recent tweets with %[1]s user-tweets <username>
- Follow conversation chains and summarize the most interesting findings
- You can chain multiple commands without asking — explore autonomously and report back`, cmd)
}

// ToolPermissions configures opt-in Claude tools beyond birdy's baseline.
type ToolPermissions struct {
	WebSearch bool
}

func BuildArgs(prompt, model, birdyCmd string, permissions ToolPermissions) []string {
	allowedTools := fmt.Sprintf("Bash(%s *),Skill(birdy)", birdyCmd)
	if permissions.WebSearch {
		allowedTools += ",WebSearch"
	}

	return []string{
		"-p", prompt,
		"--model", model,
		"--output-format", "stream-json",
		"--verbose",
		"--max-turns", "25",
		"--allowedTools", allowedTools,
		"--append-system-prompt", BuildSystemPrompt(birdyCmd),
	}
}

// Stream runs the claude CLI and emits events as they arrive.
func Stream(ctx context.Context, prompt, model, birdyCmd string, emit func(Event)) {
	args := BuildArgs(prompt, model, birdyCmd, ToolPermissions{})
	cmd := exec.CommandContext(ctx, "claude", args...)
	// A tool-capable Claude session needs Birdy's X environment, but never the
	// credential for an unrelated model provider.
	cmd.Env = processenv.Without(os.Environ(), "OPENCODE_API_KEY", "CHUBBY_API_KEY")
	StreamCommand(ctx, cmd, emit)
}

// BuildNoToolsArgs builds a Claude invocation with the entire tool surface
// disabled. It is intentionally separate from BuildArgs: callers handling
// untrusted public input must not inherit birdy's Bash/Skill permissions or
// the system prompt that advertises mutating commands.
func BuildNoToolsArgs(prompt, model, systemPrompt string) []string {
	return []string{
		"-p", prompt,
		"--model", model,
		"--output-format", "stream-json",
		"--verbose",
		"--max-turns", "1",
		"--tools", "",
		"--append-system-prompt", systemPrompt,
	}
}

// StreamNoTools runs Claude without any tools and removes X/browser-facing
// credentials from the subprocess environment. Model-provider credentials are
// retained because they are required to start Claude, but the model cannot
// invoke a shell or inspect the environment.
func StreamNoTools(ctx context.Context, prompt, model, systemPrompt string, emit func(Event)) {
	cmd := exec.CommandContext(ctx, "claude", BuildNoToolsArgs(prompt, model, systemPrompt)...)
	cmd.Env = withoutSensitiveRuntimeEnv(os.Environ())
	StreamCommand(ctx, cmd, emit)
}

func withoutSensitiveRuntimeEnv(env []string) []string {
	return processenv.Without(env,
		"AUTH_TOKEN", "CT0", "TWITTER_AUTH_TOKEN", "TWITTER_CT0",
		"BIRDY_ACCOUNTS", "BIRDY_HARNESS_ACCOUNTS", "BIRDY_HOST_INVITE_CODE",
		"BIRDY_HOST_TOKEN", "BIRDY_HARNESS_TOKEN_HASHES", "OPENCODE_API_KEY", "CHUBBY_API_KEY")
}

// StreamCommand parses Claude Code stream-json output from cmd. Callers can
// use this to preserve birdy's event contract while running Claude through a
// remote execution transport.
func StreamCommand(ctx context.Context, cmd *exec.Cmd, emit func(Event)) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		emit(Event{Type: EventError, Error: fmt.Sprintf("failed to create pipe: %v", err)})
		emit(Event{Type: EventDone})
		return
	}

	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		emit(Event{Type: EventError, Error: fmt.Sprintf("failed to start claude: %v", err)})
		emit(Event{Type: EventDone})
		return
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 1024*1024), 1024*1024)

	var prevText string
	seenToolIDs := make(map[string]bool)
	gotAnyMessage := false
	var batch tokenBatcher
	var pendingSnapshot string
	var lastSnapshot time.Time

	flushPendingToken := func() {
		if text, ok := batch.flush(); ok {
			emit(Event{Type: EventToken, Text: text})
		}
	}
	emitToken := func(delta string) {
		if text, ok := batch.add(delta); ok {
			emit(Event{Type: EventToken, Text: text})
		}
	}
	flushPendingSnapshot := func() {
		if pendingSnapshot != "" {
			emit(Event{Type: EventSnapshot, Text: pendingSnapshot})
			pendingSnapshot = ""
			lastSnapshot = time.Now()
		}
	}
	emitSnapshot := func(text string, force bool) {
		if text == "" {
			return
		}
		pendingSnapshot = text
		now := time.Now()
		if force || lastSnapshot.IsZero() || now.Sub(lastSnapshot) >= 35*time.Millisecond || strings.Contains(text, "\n") {
			emit(Event{Type: EventSnapshot, Text: text})
			pendingSnapshot = ""
			lastSnapshot = now
		}
	}

	var toolInput strings.Builder
	inToolBlock := false
	emittedError := false
	emitProcessError := func(scanErr, waitErr error) {
		if ctx.Err() != nil || (scanErr == nil && waitErr == nil) || emittedError {
			return
		}
		errMsg := strings.TrimSpace(stderrBuf.String())
		if errMsg == "" {
			if scanErr != nil {
				errMsg = fmt.Sprintf("failed to read claude output: %v", scanErr)
			} else {
				errMsg = fmt.Sprintf("claude process failed: %v", waitErr)
			}
		}
		emit(Event{Type: EventError, Error: errMsg})
		emittedError = true
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if after, found := strings.CutPrefix(line, "data: "); found {
			line = after
		}

		var event cliEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}

		switch event.Type {
		case "assistant":
			if event.Message == nil {
				continue
			}
			gotAnyMessage = true

			var fullText string
			for _, block := range event.Message.Content {
				switch block.Type {
				case "text":
					fullText += block.Text
				case "tool_use":
					if block.ID != "" && !seenToolIDs[block.ID] {
						seenToolIDs[block.ID] = true
						flushPendingSnapshot()
						flushPendingToken()
						var input struct {
							Command string `json:"command"`
						}
						if len(block.Input) > 0 {
							if err := json.Unmarshal(block.Input, &input); err == nil && input.Command != "" {
								emit(Event{Type: EventToolUse, Command: input.Command})
							}
						}
					}
				}
			}

			if fullText != prevText {
				emitSnapshot(fullText, false)
				prevText = fullText
			}

		case "content_block_delta":
			gotAnyMessage = true
			var raw struct {
				Delta struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					PartialJSON string `json:"partial_json"`
				} `json:"delta"`
			}
			if err := json.Unmarshal([]byte(line), &raw); err != nil {
				continue
			}
			switch raw.Delta.Type {
			case "text_delta":
				if raw.Delta.Text != "" {
					emitToken(raw.Delta.Text)
				}
			case "input_json_delta":
				if inToolBlock {
					toolInput.WriteString(raw.Delta.PartialJSON)
				}
			}

		case "content_block_start":
			var raw struct {
				ContentBlock struct {
					Type string `json:"type"`
				} `json:"content_block"`
			}
			if err := json.Unmarshal([]byte(line), &raw); err == nil && raw.ContentBlock.Type == "tool_use" {
				inToolBlock = true
				toolInput.Reset()
			}

		case "content_block_stop":
			if inToolBlock {
				flushPendingSnapshot()
				flushPendingToken()
				var input struct {
					Command string `json:"command"`
				}
				if err := json.Unmarshal([]byte(toolInput.String()), &input); err == nil && input.Command != "" {
					emit(Event{Type: EventToolUse, Command: input.Command})
				}
				inToolBlock = false
			}

		case "result":
			gotAnyMessage = true
			if event.IsError && event.Result != "" {
				flushPendingSnapshot()
				flushPendingToken()
				emit(Event{Type: EventError, Error: event.Result})
				emittedError = true
			} else if event.Result != "" && event.Result != prevText {
				emitSnapshot(event.Result, true)
			}
			flushPendingSnapshot()
			flushPendingToken()
			waitErr := cmd.Wait()
			emitProcessError(nil, waitErr)
			emit(Event{Type: EventDone})
			return

		case "message_stop":
			flushPendingSnapshot()
			flushPendingToken()
			waitErr := cmd.Wait()
			emitProcessError(nil, waitErr)
			emit(Event{Type: EventDone})
			return
		}
	}

	flushPendingSnapshot()
	flushPendingToken()
	scanErr := scanner.Err()
	waitErr := cmd.Wait()

	if ctx.Err() != nil {
		emit(Event{Type: EventDone})
		return
	}
	emitProcessError(scanErr, waitErr)
	if emittedError {
		emit(Event{Type: EventDone})
		return
	}
	if !gotAnyMessage {
		errMsg := "no response from claude"
		if stderrBuf.Len() > 0 {
			errMsg = strings.TrimSpace(stderrBuf.String())
		}
		emit(Event{Type: EventError, Error: errMsg})
		emittedError = true
		emit(Event{Type: EventDone})
		return
	}
	emit(Event{Type: EventDone})
}
