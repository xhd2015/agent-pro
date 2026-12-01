package agentrunapi

import (
	"os"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/pkgs/agentdriver"
)

// workshopFollowUpOpts mirrors what the ai-workshop page agent sends on a
// follow-up: an absolute driver path, a session id, --dir, a pinned model, a
// runner binary and the terminal-lifecycle wrapper. That fixed part is ~640
// bytes, so the prompt body has very little room before write text corrupts.
func workshopFollowUpOpts(prompt, spillDir string) FollowUpOpts {
	return FollowUpOpts{
		Driver:                        agentdriver.Driver{Binary: "/Users/dongbei.li/go/bin/marcus", Args: []string{"agent-run"}},
		SessionID:                     "ai-workshop-2cdd95fb-c582-4979-b164-3629e7b4416a",
		Prompt:                        prompt,
		AgentRunner:                   "codex-tty",
		WorkspaceDir:                  "/Users/dongbei.li/seatalk-local-bot",
		AllowRelocateResumeSessionDir: true,
		Open:                          true,
		Color:                         true,
		ExitOnIdle:                    true,
		Model:                         "gpt-6.1-sol",
		ModelReasoningEffort:          "high",
		ExtraArgs:                     []string{"--agent-runner-binary=/Users/dongbei.li/.local/bin/codex"},
		PromptSpillDir:                spillDir,
	}
}

// The reported bug: a follow-up whose prompt is only ~431 runes is delivered
// inline at 1079 bytes and arrives corrupted, so zsh prints "quote>" and
// "parse error near '; then ”" instead of running the command.
func TestFollowUpSpillsPromptWhenCommandExceedsWriteTextLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	prompt := "Page: http://localhost:8421/ai-workshop/projects/387/services/17/apis/602?env=live&region=id\n\n" +
		"The user said:\n先不要改，先分析下为什么刚刚分析的时候完全没有考虑到路由策略相关的内容，例如2W是否可用，Xtra升级流程？目前你分析的代码commitid和提交时间是什么\n\n" +
		"The user cannot see this terminal.\nThe user sees a reply only when you run:\n\n" +
		"  marcus ai-workshop page-agent reply --session-id ai-workshop-2cdd95fb-c582-4979-b164-3629e7b4416a --message '<text>'\n\n" +
		"Anything you only type here stays invisible.\n"

	opts := workshopFollowUpOpts(prompt, dir)
	if ShouldSpillPrompt(prompt) {
		t.Fatal("precondition: prompt is under the rune threshold, so the rune gate alone does not spill")
	}

	line, err := BuildFollowUpCommand(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(line) > WriteTextSafeMaxBytes {
		t.Fatalf("delivered command is %d bytes, over write text safe max %d", len(line), WriteTextSafeMaxBytes)
	}
	if !strings.Contains(line, "--prompt-file=") {
		t.Fatalf("overflowing command must spill the prompt; got %s", line)
	}
	if strings.Contains(line, "先不要改") {
		t.Fatal("prompt body must not be inline once spilled")
	}
	if strings.Contains(line, "\n") {
		t.Fatal("delivered command must be a single line")
	}

	path := line[strings.Index(line, "--prompt-file=")+len("--prompt-file="):]
	path = strings.Fields(strings.Trim(path, "'"))[0]
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "先不要改") {
		t.Fatalf("spilled file must carry the prompt; got %q", string(body))
	}
}

// A short prompt and a short --dir stay inline: spilling every message would
// pay a temp file for nothing.
func TestFollowUpShortPromptStaysInline(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	line, err := BuildFollowUpCommand(FollowUpOpts{
		Driver:         agentdriver.Driver{Binary: "marcus", Args: []string{"agent-run"}},
		SessionID:      "s1",
		Prompt:         "hi",
		Open:           true,
		PromptSpillDir: dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(line, "--prompt-file=") {
		t.Fatalf("short command should stay inline; got %s", line)
	}
	if !strings.HasSuffix(strings.TrimSpace(line), "'hi'") && !strings.HasSuffix(strings.TrimSpace(line), " hi") {
		t.Fatalf("prompt missing from inline command: %s", line)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("no spill file expected; got %v", ents)
	}
}

// The boundary is inclusive-safe: exactly at the safe max is fine, one byte
// over must spill.
func TestFollowUpWriteTextSpillBoundary(t *testing.T) {
	t.Parallel()
	base := FollowUpOpts{
		Driver:    agentdriver.Driver{Binary: "marcus", Args: []string{"agent-run"}},
		SessionID: "boundary",
		Open:      true,
	}
	// Pad with a 3-byte CJK rune so the command can reach the byte limit while
	// staying far below the 600-rune gate: this isolates the size rule.
	const pad = "字"
	probe, err := BuildFollowUpCommand(base)
	if err != nil {
		t.Fatal(err)
	}
	remaining := WriteTextSafeMaxBytes - len(probe)
	if remaining < 3 {
		t.Fatalf("probe command already too long (%d bytes); test setup invalid", len(probe))
	}
	filler := strings.Repeat(pad, remaining/3)
	prompt := filler
	got, err := BuildFollowUpCommand(withPrompt(base, prompt))
	if err != nil {
		t.Fatal(err)
	}
	if ShouldSpillPrompt(prompt) {
		t.Fatalf("setup: %d runes must stay under the rune gate", len(prompt))
	}
	if len(got) != WriteTextSafeMaxBytes {
		// A non-multiple remainder lands under the limit; only assert the rule when exact.
		if remaining%3 != 0 {
			t.Skipf("fixed cost %d is not 3-byte aligned", remaining)
		}
		t.Fatalf("setup: got %d bytes, want %d", len(got), WriteTextSafeMaxBytes)
	}
	if strings.Contains(got, "--prompt-file=") {
		t.Fatal("exactly at the safe max must stay inline")
	}

	over, err := BuildFollowUpCommand(withPrompt(base, prompt+"b"))
	if err != nil {
		t.Fatal(err)
	}
	if len(over) > WriteTextSafeMaxBytes || !strings.Contains(over, "--prompt-file=") {
		t.Fatalf("one byte over must spill and fit; len=%d has_prompt_file=%v",
			len(over), strings.Contains(over, "--prompt-file="))
	}
}

func withPrompt(o FollowUpOpts, prompt string) FollowUpOpts {
	o.Prompt = prompt
	o.PromptSpillDir = os.TempDir()
	return o
}

// The same page renders a shorter first prompt and a longer follow-up; both
// must fit, which is the asymmetry the user saw (first worked, follow-up broke).
func TestFollowUpFirstAndFollowPromptBothFit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := "Page: http://localhost:8421/ai-workshop/projects/387/services/17/apis/602?env=live&region=id\n\nThe user said:\n生成这个服务的时序图\n"
	follow := "Page: http://localhost:8421/ai-workshop/projects/387/services/17/apis/602?env=live&region=id\n\nThe user said:\n" +
		"先不要改，先分析下为什么刚刚分析的时候完全没有考虑到路由策略相关的内容，例如2W是否可用，Xtra升级流程？目前你分析的代码commitid和提交时间是什么\n"

	for name, prompt := range map[string]string{"first": first, "follow": follow} {
		line, err := BuildFollowUpCommand(workshopFollowUpOpts(prompt, dir))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(line) > WriteTextSafeMaxBytes {
			t.Fatalf("%s: %d bytes exceeds safe max %d", name, len(line), WriteTextSafeMaxBytes)
		}
	}
}
