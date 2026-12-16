package adapters

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/kshitijskumar/dom/internal/provider"
)

func drainAll(t *testing.T, p provider.OutputParser, lines ...string) []provider.Activity {
	t.Helper()
	src, ok := p.(provider.ActivitySource)
	if !ok {
		t.Fatalf("%T does not implement ActivitySource", p)
	}
	for _, l := range lines {
		p.Feed([]byte(l))
	}
	out := src.DrainActivity()
	if again := src.DrainActivity(); len(again) != 0 {
		t.Fatalf("DrainActivity did not empty the buffer: %+v", again)
	}
	return out
}

func claudeUse(id, name, input string) string {
	return `{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"tool_use","id":"` + id + `","name":"` + name + `","input":` + input + `}]}}`
}

func claudeResult(id string, isErr bool) string {
	e := ""
	if isErr {
		e = `,"is_error":true`
	}
	return `{"type":"user","parent_tool_use_id":null,"message":{"content":[{"tool_use_id":"` + id + `","type":"tool_result","content":"SECRET OUTPUT"` + e + `}]}}`
}

func TestClaudeActivity(t *testing.T) {
	got := drainAll(t, NewClaude().NewParser(),
		claudeUse("a", "Read", `{"file_path":"/w/a.go"}`),
		claudeResult("a", false),
		claudeUse("b", "Edit", `{"file_path":"/w/b.go","old_string":"x","new_string":"y"}`),
		claudeResult("b", true),
		claudeUse("c", "Bash", `{"command":"go test ./...","description":"d"}`),
		claudeResult("c", true),
		claudeUse("d", "Grep", `{"pattern":"x","path":"/w"}`),
		claudeResult("d", false),
		claudeUse("e", "NotebookEdit", `{"notebook_path":"/w/n.ipynb"}`),
		claudeResult("e", false),
		claudeUse("f", "WebSearch", `{"query":"secret"}`),
		claudeResult("f", false),
		claudeUse("g", "Bash", `{"command":"sleep 100","run_in_background":true}`),
		claudeResult("g", false),
	)
	want := []provider.Activity{
		{Kind: provider.ActivityRead, Tool: "Read", Target: "/w/a.go"},
		{Kind: provider.ActivityEdit, Tool: "Edit", Target: "/w/b.go", Failed: true},
		{Kind: provider.ActivityCommand, Tool: "Bash", Target: "go test ./...", Failed: true},
		{Kind: provider.ActivitySearch, Tool: "Grep", Target: "/w"},
		{Kind: provider.ActivityEdit, Tool: "NotebookEdit", Target: "/w/n.ipynb"},
		{Kind: provider.ActivityTool, Tool: "WebSearch"},
		{Kind: provider.ActivityTool, Tool: "Bash"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity = %+v\nwant %+v", got, want)
	}
}

func TestClaudeActivitySubagents(t *testing.T) {
	got := drainAll(t, NewClaude().NewParser(),
		claudeUse("a", "Agent", `{"description":"Review code","prompt":"p"}`),
		// Nested events inside the subagent are ignored.
		`{"type":"assistant","parent_tool_use_id":"a","message":{"content":[{"type":"tool_use","id":"n","name":"Read","input":{"file_path":"/x"}}]}}`,
		`{"type":"user","parent_tool_use_id":"a","message":{"content":[{"tool_use_id":"n","type":"tool_result","content":"x"}]}}`,
		claudeResult("a", false),
		claudeUse("b", "Task", `{"description":"Fails"}`),
		claudeResult("b", true),
		claudeUse("c", "Agent", `{"description":"Later","run_in_background":true}`),
		claudeResult("c", false),
	)
	want := []provider.Activity{
		{Kind: provider.ActivitySubagent, Tool: "Agent", Target: "Review code"},
		{Kind: provider.ActivitySubagent, Tool: "Agent", Target: "Review code", End: true},
		{Kind: provider.ActivitySubagent, Tool: "Task", Target: "Fails"},
		{Kind: provider.ActivitySubagent, Tool: "Task", Target: "Fails", Failed: true, End: true},
		{Kind: provider.ActivitySubagent, Tool: "Agent", Target: "Later"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity = %+v\nwant %+v", got, want)
	}
}

func TestClaudeActivityEdgeCases(t *testing.T) {
	p := NewClaude().NewParser()
	got := drainAll(t, p,
		// A string user content (a prompt) must not break parsing.
		`{"type":"user","parent_tool_use_id":null,"message":{"content":"hello"}}`,
		// A result with no matching use emits nothing.
		claudeResult("zzz", false),
		// A wrongly typed input field degrades to an empty target.
		claudeUse("a", "Read", `{"file_path":5}`),
		claudeResult("a", false),
		// Assistant text still feeds progress and the final message.
		`{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}`,
		`{"type":"result","subtype":"success","result":"done","session_id":"s1"}`,
	)
	want := []provider.Activity{
		{Kind: provider.ActivityRead, Tool: "Read"},
		{Kind: provider.ActivityMessage, Target: "working"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity = %+v\nwant %+v", got, want)
	}
	if p.Progress() != "working" || p.Result().FinalMessage != "done" || p.Result().ProviderSessionID != "s1" {
		t.Fatalf("progress/result changed: %q %+v", p.Progress(), p.Result())
	}
}

func agyStep(typ, tool, state string, idx int, extra string) string {
	return `{"event":"step_update","step_update":{"conversation_id":"c","step_index":` + strconv.Itoa(idx) +
		`,"state":"` + state + `","step_type":"` + typ + `","tool_name":"` + tool + `"` + extra + `}}`
}

func TestAgyActivity(t *testing.T) {
	got := drainAll(t, NewAgy().NewParser(),
		agyStep("tool", "read_file", "ACTIVE", 1, `,"tool_info":{"name":"read_file","parameters":{"Path":"/w/a.go"}}`),
		agyStep("tool", "read_file", "DONE", 1, `,"tool_info":{"name":"read_file","parameters":{"Path":"/w/a.go"},"output":"29 lines"}`),
		agyStep("tool", "edit_file", "ERROR", 2, `,"tool_info":{"name":"edit_file","parameters":{"Path":"/w/b.go"},"error":{"type":"TOOL_ERROR","message":"nope"}}`),
		agyStep("tool", "run_command", "DONE", 3, `,"tool_info":{"name":"run_command","parameters":{"CommandLine":"go build ./..."},"output":"Command exited with code 0.\n\nCommand output:\nok"}`),
		agyStep("tool", "run_command", "DONE", 4, `,"tool_info":{"name":"run_command","parameters":{"CommandLine":"go test ./..."},"output":"Command exited with code 2.\n\nCommand output:\nFAIL"}`),
		// A truncated preview still carries the exit code near the top.
		agyStep("tool", "run_command", "DONE", 5, `,"tool_info":{"name":"run_command","parameters":{"CommandLine":"make"},"output":"Command exited with code 1.\n\nCommand output:\nxxxx...[truncated]"}`),
		agyStep("tool", "grep_search", "DONE", 6, `,"tool_info":{"name":"grep_search","parameters":{"SearchPath":"/w/internal"}}`),
		agyStep("tool", "search_web", "DONE", 7, `,"tool_info":{"name":"search_web","parameters":{"query":"secret"}}`),
		agyStep("tool", "list_dir", "DONE", 8, `,"tool_info":{"name":"list_dir"}`),
	)
	want := []provider.Activity{
		{Kind: provider.ActivityRead, Tool: "read_file", Target: "/w/a.go"},
		{Kind: provider.ActivityEdit, Tool: "edit_file", Target: "/w/b.go", Failed: true},
		{Kind: provider.ActivityCommand, Tool: "run_command", Target: "go build ./..."},
		{Kind: provider.ActivityCommand, Tool: "run_command", Target: "go test ./...", Failed: true},
		{Kind: provider.ActivityCommand, Tool: "run_command", Target: "make", Failed: true},
		{Kind: provider.ActivitySearch, Tool: "grep_search", Target: "/w/internal"},
		{Kind: provider.ActivityTool, Tool: "search_web"},
		{Kind: provider.ActivitySearch, Tool: "list_dir"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity = %+v\nwant %+v", got, want)
	}
}

func TestAgyActivitySubagents(t *testing.T) {
	info := `,"subagent_info":{"subagents":[{"type_name":"self","role":"A","initial_prompt":"secret"},{"type_name":"self","role":"B"}]}`
	got := drainAll(t, NewAgy().NewParser(),
		agyStep("subagent", "invoke_subagent", "ACTIVE", 9, info),
		agyStep("subagent", "invoke_subagent", "ACTIVE", 9, info),
		agyStep("subagent", "invoke_subagent", "DONE", 9, info),
	)
	want := []provider.Activity{
		{Kind: provider.ActivitySubagent, Tool: "invoke_subagent", Target: "A"},
		{Kind: provider.ActivitySubagent, Tool: "invoke_subagent", Target: "B"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity = %+v\nwant %+v", got, want)
	}
}

func TestCodexActivity(t *testing.T) {
	item := func(typ, body string) string {
		return `{"type":"item.completed","item":{"type":"` + typ + `"` + body + `}}`
	}
	got := drainAll(t, NewCodex().NewParser(),
		item("command_execution", `,"command":"bash -lc 'go test ./...'","aggregated_output":"SECRET","exit_code":0,"status":"completed"`),
		item("command_execution", `,"command":"ls","exit_code":2,"status":"completed"`),
		item("command_execution", `,"command":"make","status":"failed"`),
		item("command_execution", `,"command":"sh -c \"make test\"","exit_code":0`),
		item("command_execution", `,"command":"/bin/bash -lc 'go vet ./...'","exit_code":0`),
		item("command_execution", `,"command":"/usr/bin/zsh -c ls","exit_code":0`),
		item("file_change", `,"changes":[{"path":"/w/a.go","kind":"update"},{"path":"/w/b.go","kind":"add"}],"status":"completed"`),
		item("file_change", `,"changes":[{"path":"/w/c.go"}],"status":"failed"`),
		item("web_search", `,"query":"secret"`),
		item("web_search", `,"status":"failed"`),
		item("mcp_tool_call", `,"server":"dom","tool":"start_session","status":"failed"`),
		item("reasoning", `,"text":"x"`),
		`{"type":"item.updated","item":{"type":"command_execution","command":"ls","exit_code":1}}`,
	)
	want := []provider.Activity{
		{Kind: provider.ActivityCommand, Tool: "command_execution", Target: "go test ./..."},
		{Kind: provider.ActivityCommand, Tool: "command_execution", Target: "ls", Failed: true},
		{Kind: provider.ActivityCommand, Tool: "command_execution", Target: "make", Failed: true},
		{Kind: provider.ActivityCommand, Tool: "command_execution", Target: "make test"},
		{Kind: provider.ActivityCommand, Tool: "command_execution", Target: "go vet ./..."},
		{Kind: provider.ActivityCommand, Tool: "command_execution", Target: "ls"},
		{Kind: provider.ActivityEdit, Tool: "file_change", Target: "/w/a.go"},
		{Kind: provider.ActivityEdit, Tool: "file_change", Target: "/w/b.go"},
		{Kind: provider.ActivityEdit, Tool: "file_change", Target: "/w/c.go", Failed: true},
		{Kind: provider.ActivityTool, Tool: "web_search"},
		{Kind: provider.ActivityTool, Tool: "web_search", Failed: true},
		{Kind: provider.ActivityTool, Tool: "dom/start_session", Failed: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity = %+v\nwant %+v", got, want)
	}
}

func TestClaudeActivityMessages(t *testing.T) {
	got := drainAll(t, NewClaude().NewParser(),
		// Top-level assistant with omitted parent_tool_use_id and multiple text blocks.
		`{"type":"assistant","message":{"content":[{"type":"text","text":"First part. "},{"type":"text","text":"Second part."}]}}`,
		// Top-level assistant with explicit null parent_tool_use_id, text + Agent tool_use: message precedes subagent.
		`{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"text","text":"Launching reviewer."},{"type":"tool_use","id":"ag1","name":"Agent","input":{"description":"Review"}}]}}`,
		// Subagent-nested assistant text must be ignored.
		`{"type":"assistant","parent_tool_use_id":"ag1","message":{"content":[{"type":"text","text":"Nested chatter"}]}}`,
		// Whitespace-only text block must be ignored.
		`{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"text","text":"   \n\t  "}]}}`,
	)
	want := []provider.Activity{
		{Kind: provider.ActivityMessage, Target: "First part. Second part."},
		{Kind: provider.ActivityMessage, Target: "Launching reviewer."},
		{Kind: provider.ActivitySubagent, Tool: "Agent", Target: "Review"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity = %+v\nwant %+v", got, want)
	}
}

func TestAgyActivityMessages(t *testing.T) {
	p := NewAgy().NewParser()
	// ACTIVE deltas do not emit before DONE.
	p.Feed([]byte(agyStep("agent_response", "", "ACTIVE", 1, `,"text_delta":"Checking "`)))
	p.Feed([]byte(agyStep("agent_response", "", "ACTIVE", 1, `,"text_delta":"ans"`)))
	if got := p.(provider.ActivitySource).DrainActivity(); len(got) != 0 {
		t.Fatalf("emitted mid-stream: %+v", got)
	}
	// DONE with trailing text_delta flushes full concatenated message once; duplicate DONE is ignored.
	p.Feed([]byte(agyStep("agent_response", "", "DONE", 1, `,"text_delta":"wers.\n"`)))
	p.Feed([]byte(agyStep("agent_response", "", "DONE", 1, "")))
	// Text-free DONE step emits nothing.
	p.Feed([]byte(agyStep("agent_response", "", "DONE", 2, "")))
	// Step without explicit DONE flushes on transition to system_message.
	p.Feed([]byte(agyStep("agent_response", "", "ACTIVE", 3, `,"text_delta":"Waiting on subagent"`)))
	p.Feed([]byte(agyStep("system_message", "", "DONE", 4, "")))
	// Whitespace-only step emits nothing.
	p.Feed([]byte(agyStep("agent_response", "", "DONE", 5, `,"text_delta":"  \n "`)))
	// Errored step is discarded.
	p.Feed([]byte(agyStep("agent_response", "", "ACTIVE", 6, `,"text_delta":"broken"`)))
	p.Feed([]byte(agyStep("agent_response", "", "ERROR", 6, "")))
	// Step flushed on non-error result without explicit DONE.
	p.Feed([]byte(agyStep("agent_response", "", "ACTIVE", 7, `,"text_delta":"All done."`)))
	p.Feed([]byte(`{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"concat"}}`))

	got := p.(provider.ActivitySource).DrainActivity()
	want := []provider.Activity{
		{Kind: provider.ActivityMessage, Target: "Checking answers.\n"},
		{Kind: provider.ActivityMessage, Target: "Waiting on subagent"},
		{Kind: provider.ActivityMessage, Target: "All done."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity = %+v\nwant %+v", got, want)
	}

	// result with status == ERROR discards pending text.
	pErr := NewAgy().NewParser()
	pErr.Feed([]byte(agyStep("agent_response", "", "ACTIVE", 1, `,"text_delta":"partial"`)))
	pErr.Feed([]byte(`{"event":"result","result":{"conversation_id":"c","status":"ERROR","error":"boom"}}`))
	if got := pErr.(provider.ActivitySource).DrainActivity(); len(got) != 0 {
		t.Fatalf("error result emitted activity: %+v", got)
	}
}

func TestCodexActivityMessages(t *testing.T) {
	got := drainAll(t, NewCodex().NewParser(),
		`{"type":"item.updated","item":{"type":"agent_message","text":"partial delta"}}`,
		`{"type":"item.completed","item":{"type":"reasoning","text":"internal thought"}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"   \n  "}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"First update"}}`,
		`{"type":"item.completed","item":{"type":"message","content":[{"type":"output_text","text":"Second "},{"type":"output_text","text":"update"}]}}`,
	)
	want := []provider.Activity{
		{Kind: provider.ActivityMessage, Target: "First update"},
		{Kind: provider.ActivityMessage, Target: "Second update"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("activity = %+v\nwant %+v", got, want)
	}
}
