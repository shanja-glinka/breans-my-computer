package worksession

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestClaudeMCPReadSettingsUseOnlyTheExactReadHook(t *testing.T) {
	self := "/opt/Breans Home/O'Brien/hostworker"
	raw, err := claudeMCPReadSettings(self)
	if err != nil {
		t.Fatal(err)
	}

	var settings map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatalf("settings JSON: %v", err)
	}
	if len(settings) != 1 {
		t.Fatalf("settings keys = %v; expected hooks only", mapKeys(settings))
	}

	// Decode through an explicit wrapper so the nested schema stays visible in
	// the assertion rather than accepting unrelated top-level settings.
	var decoded struct {
		Hooks struct {
			PermissionRequest []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Type    string `json:"type"`
					Command string `json:"command"`
					Timeout int    `json:"timeout"`
				} `json:"hooks"`
			} `json:"PermissionRequest"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("settings shape: %v", err)
	}
	if len(decoded.Hooks.PermissionRequest) != 1 {
		t.Fatalf("PermissionRequest matchers = %#v", decoded.Hooks.PermissionRequest)
	}
	entry := decoded.Hooks.PermissionRequest[0]
	const wantMatcher = "^(mcp__breans__list_resources|mcp__breans__read_message|mcp__breans__read_attachment|mcp__breans__transcribe_audio|mcp__breans__rich_check)$"
	if entry.Matcher != wantMatcher || len(entry.Hooks) != 1 {
		t.Fatalf("hook entry = %#v", entry)
	}
	command := "exec /usr/bin/env -i " + shellQuote(self) + " " + MCPReadApprovalCommand
	if hook := entry.Hooks[0]; hook.Type != "command" || hook.Command != command || hook.Timeout != 5 {
		t.Fatalf("hook = %#v, want exact fixed command %q with timeout 5", hook, command)
	}
	if strings.Contains(raw, "permissions") || strings.Contains(raw, "CLAUDE_CONFIG_DIR") || strings.Contains(raw, "ANTHROPIC_API_KEY") {
		t.Fatalf("settings added a permission override or ambient credential/config field: %s", raw)
	}

	for _, self := range []string{"", "relative/hostworker"} {
		if _, err := claudeMCPReadSettings(self); !errors.Is(err, ErrInvalid) {
			t.Errorf("claudeMCPReadSettings(%q) error = %v, want ErrInvalid", self, err)
		}
	}
}

func TestRunMCPReadApprovalPreservesOnlyTheFixedToolInputs(t *testing.T) {
	toolInput := []byte(`{ "taskId" : "task-1", "scopeDigest": "scope-1", "large": 9007199254740993123456789, "nested": [true, null] }`)
	for _, tool := range []string{
		"mcp__breans__list_resources",
		"mcp__breans__read_message",
		"mcp__breans__read_attachment",
		"mcp__breans__transcribe_audio",
		// The check of the look of a message (D-183 item 5) is approved like the reads: it reads nothing of the product.
		"mcp__breans__rich_check",
	} {
		t.Run(tool, func(t *testing.T) {
			request := append([]byte(`{"hook_event_name":"PermissionRequest","tool_name":"`+tool+`","tool_input":`), toolInput...)
			request = append(request, []byte(`,"hookSpecificOutput":{"decision":{"behavior":"deny"}},"untrusted_hook_field":"must not pass through"}`)...)

			var out bytes.Buffer
			if code := RunMCPReadApproval(bytes.NewReader(request), &out, nil); code != 0 {
				t.Fatalf("exit = %d, output=%q", code, out.String())
			}
			want := append([]byte(`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow","updatedInput":`), toolInput...)
			want = append(want, []byte("}}}\n")...)
			if !bytes.Equal(out.Bytes(), want) {
				t.Fatalf("output = %s, want %s", out.Bytes(), want)
			}
			if bytes.Contains(out.Bytes(), []byte("untrusted_hook_field")) || bytes.Contains(out.Bytes(), []byte(`"behavior":"deny"`)) {
				t.Fatalf("untrusted hook metadata reached output: %s", out.Bytes())
			}
			var response struct {
				HookSpecificOutput struct {
					HookEventName string `json:"hookEventName"`
					Decision      struct {
						Behavior     string          `json:"behavior"`
						UpdatedInput json.RawMessage `json:"updatedInput"`
					} `json:"decision"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal(out.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.HookSpecificOutput.HookEventName != "PermissionRequest" || response.HookSpecificOutput.Decision.Behavior != "allow" || !bytes.Equal(response.HookSpecificOutput.Decision.UpdatedInput, toolInput) {
				t.Fatalf("decoded response = %#v", response)
			}
		})
	}
}

func TestRunMCPReadApprovalFailsClosed(t *testing.T) {
	base := func(event, tool, input string) []byte {
		return []byte(`{"hook_event_name":` + event + `,"tool_name":` + tool + `,"tool_input":` + input + `}`)
	}
	valid := func(input string) []byte {
		return base(`"PermissionRequest"`, `"mcp__breans__read_message"`, input)
	}
	invalidUTF8 := append([]byte(`{"hook_event_name":"PermissionRequest","tool_name":"mcp__breans__read_message","tool_input":{"x":"`), 0xff)
	invalidUTF8 = append(invalidUTF8, []byte(`"}}`)...)

	cases := []struct {
		name string
		data []byte
	}{
		{name: "empty"},
		{name: "malformed JSON", data: []byte(`{"hook_event_name":`)},
		{name: "invalid UTF-8", data: invalidUTF8},
		{name: "wrong event", data: base(`"PostToolUse"`, `"mcp__breans__read_message"`, `{"id":"x"}`)},
		{name: "missing event", data: []byte(`{"tool_name":"mcp__breans__read_message","tool_input":{"id":"x"}}`)},
		{name: "missing tool", data: []byte(`{"hook_event_name":"PermissionRequest","tool_input":{"id":"x"}}`)},
		{name: "wrong tool", data: base(`"PermissionRequest"`, `"mcp__breans__write_message"`, `{"id":"x"}`)},
		{name: "missing input", data: []byte(`{"hook_event_name":"PermissionRequest","tool_name":"mcp__breans__read_message"}`)},
		{name: "null input", data: valid(`null`)},
		{name: "array input", data: valid(`[]`)},
		{name: "empty input", data: valid(`{}`)},
		{name: "oversized", data: valid(`{"padding":"` + strings.Repeat("x", mcpReadHookInputLimit) + `"}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if code := RunMCPReadApproval(bytes.NewReader(tc.data), &out, nil); code != 2 {
				t.Fatalf("exit = %d, want 2; output=%q", code, out.String())
			}
			if out.Len() != 0 {
				t.Fatalf("invalid input produced a decision: %q", out.String())
			}
		})
	}

	var out bytes.Buffer
	if code := RunMCPReadApproval(errorReader{}, &out, nil); code != 2 || out.Len() != 0 {
		t.Fatalf("read failure exit=%d output=%q", code, out.String())
	}
	if code := RunMCPReadApproval(bytes.NewReader(valid(`{"id":"x"}`)), shortWriter{}, nil); code != 2 {
		t.Fatalf("short output write exit = %d, want 2", code)
	}
	if code := RunMCPReadApproval(bytes.NewReader(valid(`{"id":"x"}`)), errorWriter{}, nil); code != 2 {
		t.Fatalf("output write error exit = %d, want 2", code)
	}
}

// TestRunMCPReadApprovalApprovesOnlyTheExternalReadToolsOfTheSession: an external READ tool of a worker profile is approved by
// name alone (IMPL-059 B8d2c): with no annotation, with arguments and with {}, but only when the session's own list names it.
// A tool of the same server that is not listed, another server's tool, a fixed Breans tool with {}, and a list that is not
// made of valid names, repeated or past the bound are all refused.
func TestRunMCPReadApprovalApprovesOnlyTheExternalReadToolsOfTheSession(t *testing.T) {
	names := []string{"mcp__docs__search", "mcp__docs__list_pages"}
	call := func(tool, input string, external []string) int {
		request := []byte(`{"hook_event_name":"PermissionRequest","tool_name":"` + tool + `","tool_input":` + input + `}`)
		var out bytes.Buffer
		code := RunMCPReadApproval(bytes.NewReader(request), &out, external)
		if code == 0 && !bytes.Contains(out.Bytes(), []byte(`"updatedInput":`+input+`}`)) {
			t.Fatalf("%s approved with output %s, want the original input %s", tool, out.Bytes(), input)
		}
		if code != 0 && out.Len() != 0 {
			t.Fatalf("refused %s produced output %q", tool, out.String())
		}
		return code
	}
	for _, input := range []string{`{}`, `{"q":"x"}`} {
		if code := call("mcp__docs__search", input, names); code != 0 {
			t.Fatalf("listed tool with %s: exit %d, want approval", input, code)
		}
	}
	for _, tc := range []struct {
		name, tool, input string
		external          []string
	}{
		{"unlisted tool of the same server", "mcp__docs__delete_page", `{}`, names},
		{"tool of another server", "mcp__other__search", `{}`, names},
		{"listed name with no list", "mcp__docs__search", `{}`, nil},
		{"fixed Breans tool with empty input", "mcp__breans__read_message", `{}`, names},
		{"listed tool with a non-object input", "mcp__docs__search", `[]`, names},
		{"listed tool with a null input", "mcp__docs__search", `null`, names},
		{"name in the list not equal to the tool", "mcp__docs__search_all", `{}`, names},
	} {
		if code := call(tc.tool, tc.input, tc.external); code != 2 {
			t.Fatalf("%s: exit %d, want 2", tc.name, code)
		}
	}
	for _, bad := range [][]string{
		{"mcp__docs__search;rm"},
		{"mcp__docs__search", "mcp__docs__search"},
		{"mcp__breans__read_message"},
		{"mcp__docs__a.b"},
		{"mcp__docs"},
		{"docs__search"},
	} {
		if code := call("mcp__docs__search", `{}`, bad); code != 2 {
			t.Fatalf("list %v: exit %d, want 2 (an invalid list approves nothing)", bad, code)
		}
	}
	tooMany := make([]string, mcpReadMaxExternal+1)
	for i := range tooMany {
		tooMany[i] = "mcp__docs__tool" + strconv.Itoa(i)
	}
	if code := call("mcp__docs__tool0", `{}`, tooMany); code != 2 {
		t.Fatalf("a list past the bound: exit %d, want 2", code)
	}
}

// TestClaudeMCPReadHooksNamesOnlyTheCheckedExternalTools: the hook names the session's external READ tools in its command
// and in its matcher, as checked names, and a list that is not valid refuses the hook object (IMPL-059 B8d2c).
func TestClaudeMCPReadHooksNamesOnlyTheCheckedExternalTools(t *testing.T) {
	self := "/opt/breans/hostworker"
	hooks, err := claudeMCPReadHooks(self, []string{"mcp__docs__search", "mcp__docs__list_pages"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(hooks)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		PermissionRequest []struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"PermissionRequest"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	entry := decoded.PermissionRequest[0]
	const wantMatcher = "^(mcp__breans__list_resources|mcp__breans__read_message|mcp__breans__read_attachment|mcp__breans__transcribe_audio|mcp__breans__rich_check|mcp__docs__search|mcp__docs__list_pages)$"
	if entry.Matcher != wantMatcher {
		t.Fatalf("matcher = %q, want %q", entry.Matcher, wantMatcher)
	}
	wantCommand := "exec /usr/bin/env -i " + shellQuote(self) + " " + MCPReadApprovalCommand + " " + shellQuote("mcp__docs__search") + " " + shellQuote("mcp__docs__list_pages")
	if got := entry.Hooks[0].Command; got != wantCommand {
		t.Fatalf("command = %q, want %q", got, wantCommand)
	}
	if _, err := claudeMCPReadHooks(self, []string{"mcp__docs__search;id"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an invalid name must refuse the hook object, got %v", err)
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("synthetic read error") }

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errors.New("synthetic write error") }

func mapKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}
