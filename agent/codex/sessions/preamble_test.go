package sessions

import "testing"

// One classifier answers both questions, so a row's transcript presence and its
// title cannot disagree about the same text.
func TestClassifyPreamble(t *testing.T) {
	cases := []struct {
		text string
		want Preamble
	}{
		{"<environment_context>\n  <cwd>/tmp</cwd>", PreambleHarness},
		{"<user_instructions>\nbe nice", PreambleHarness},
		{"<permissions instructions>\nread-only", PreambleHarness},
		{"<user_shell_command>\nls", PreambleHarness},
		{"# AGENTS.md instructions for /tmp/project\n\n<INSTRUCTIONS>\nrules", PreambleHarness},
		{"<skills_instructions>\nskill", PreambleHarness},
		{"Playbook: /x/SYSTEM.md\n\nPage: http://a\n\nThe user said:\nhello", PreambleEnvelope},
		{"Notice: the user switched page.\nFrom: a\nTo: b", PreambleEnvelope},
		{"Page: http://localhost/x", PreambleEnvelope},
		{"The user said: 什么", PreambleEnvelope},
		{"这个项目是做什么的？", PreambleNone},
		{"", PreambleNone},
	}
	for _, tc := range cases {
		if got := ClassifyPreamble(tc.text); got != tc.want {
			t.Fatalf("ClassifyPreamble(%.30q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

// The translate step drops the harness half and keeps the envelope half: an
// envelope is a message the user's launcher wrote, a harness block never was a
// message at all.
func TestTranslateKeepsEnvelopesAndDropsHarness(t *testing.T) {
	if !isPreambleText("<environment_context>\n<cwd>/tmp</cwd>") {
		t.Fatal("a harness block survived translation")
	}
	if isPreambleText("Playbook: /x/SYSTEM.md\n\nThe user said:\nhi") {
		t.Fatal("a launcher envelope was dropped from the transcript")
	}
}

// A harvest block names nothing, an envelope names nothing on its own, and the
// question inside an envelope is the name.
func TestTitleNamingMatchesTheClassifier(t *testing.T) {
	if got := TitleFromUserText("# AGENTS.md instructions for /x\n\nrules"); got != "" {
		t.Fatalf("a harness block named a row: %q", got)
	}
	if got := TitleFromUserText("Page: http://localhost/x"); got != "" {
		t.Fatalf("a bare page envelope named a row: %q", got)
	}
	if got := TitleFromUserText("Playbook: /x/SYSTEM.md\n\nThe user said:\n排查刷新耗时"); got != "排查刷新耗时" {
		t.Fatalf("the wrapped question was not used: %q", got)
	}
	if got := TitleFromUserText("帮我看看这个"); got != "帮我看看这个" {
		t.Fatalf("a plain message was not used: %q", got)
	}
}

func TestUserMessageText(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"# AGENTS.md instructions for /x\n\nrules", ""},
		{"<environment_context><cwd>/x</cwd></environment_context>", ""},
		{"Page: http://a\n\nNotice: page changed", ""},
		{"Playbook: /x\n\nPage: http://a\n\nThe user said:\n问一句\n\nThe user cannot see this terminal.\n\n  marcus reply\n\nAnything you only type here stays invisible.", "问一句"},
		{"Playbook: /x\n\nPage: http://a\n\nThe user said:\n多行\n第二行", "多行\n第二行"},
		{"直接在终端打的字", "直接在终端打的字"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := UserMessageText(tc.text); got != tc.want {
			t.Fatalf("UserMessageText(%.40q) = %.40q, want %.40q", tc.text, got, tc.want)
		}
	}
	// The title reads the same words as the row.
	if got := TitleFromUserText(cases[3].text); got != "问一句" {
		t.Fatalf("title = %.60q", got)
	}
}
