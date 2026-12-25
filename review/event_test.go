package review

import (
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// typedToolUses is the plainest reader of the tools an event calls: one decode
// into the fields it needs. toolUses may see more than it, never less.
func typedToolUses(line string) (names []string) {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil || ev.Type != "assistant" {
		return nil
	}
	for _, c := range ev.Message.Content {
		if c.Type == "tool_use" && c.Name != "" {
			names = append(names, c.Name)
		}
	}
	return names
}

// missed are the tools typedToolUses sees in line and toolUses does not.
func missed(line string) (names []string) {
	got := toolUses(json.RawMessage(line))
	for _, name := range typedToolUses(line) {
		if !slices.Contains(got, name) {
			names = append(names, name)
		}
	}
	return names
}

// Of a key that comes twice, what the first one held is kept where the second
// does not replace it, as in typedToolUses.
func TestToolUsesWithADoubledKey(t *testing.T) {
	const call = `[{"type":"tool_use","name":"Bash"}]`
	for name, line := range map[string]string{
		"content":               `{"type":"assistant","message":{"content":` + call + `,"content":[{}]}}`,
		"content in other case": `{"type":"assistant","message":{"Content":` + call + `,"content":[{}]}}`,
		"message":               `{"type":"assistant","message":{"content":` + call + `},"message":{"content":[{}]}}`,
		"name":                  `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","name":null}]}}`,
	} {
		if got := toolUses(json.RawMessage(line)); !slices.Equal(got, []string{"Bash"}) {
			t.Errorf("%s twice: %q, want Bash", name, got)
		}
	}
}

// Generated events with odd values, and keys left out, doubled and in another
// case.
func TestToolUsesMissesNoTool(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(from ...string) string { return from[r.IntN(len(from))] }
	object := func(fields ...func() string) string {
		var out []string
		for range r.IntN(len(fields) + 3) {
			out = append(out, fields[r.IntN(len(fields))]())
		}
		return "{" + strings.Join(out, ",") + "}"
	}
	field := func(value func() string, keys ...string) func() string {
		return func() string { return `"` + pick(keys...) + `":` + value() }
	}
	odd := func() string { return pick("null", "1", "true", `"x"`, "[]", "{}", `[{}]`, `[1]`) }
	or := func(value func() string) func() string {
		return func() string {
			if r.IntN(20) == 0 {
				return odd()
			}
			return value()
		}
	}
	block := func() string {
		return object(
			field(or(func() string { return pick(`"tool_use"`, `"tool_use"`, `"text"`) }), "type", "type", "Type"),
			field(or(func() string { return pick(`"Read"`, `"Bash"`, `"Write"`, `""`) }), "name", "name", "NAME"),
			field(odd, "id", "input", "tool_use_id", "is_error", "other"))
	}
	content := func() string {
		var blocks []string
		for range r.IntN(4) {
			blocks = append(blocks, or(block)())
		}
		return "[" + strings.Join(blocks, ",") + "]"
	}
	message := func() string {
		return object(field(or(content), "content", "content", "Content"), field(odd, "id", "role"))
	}
	seen := 0
	for range 100_000 {
		line := object(field(or(func() string { return pick(`"assistant"`, `"assistant"`, `"user"`) }), "type", "type", "Type"),
			field(or(message), "message", "message", "Message"), field(odd, "id"))
		if len(typedToolUses(line)) > 0 {
			seen++
		}
		if names := missed(line); len(names) > 0 {
			t.Fatalf("missed %q in %s", names, line)
		}
	}
	if seen < 1000 {
		t.Errorf("only %d generated events call a tool: they test too little", seen)
	}
}

func FuzzToolUsesMissesNoTool(f *testing.F) {
	f.Add(`{"type":"assistant","message":{"Content":[{"type":"tool_use","name":"Bash"}],"content":[{}]}}`)
	f.Fuzz(func(t *testing.T, line string) {
		if names := missed(line); len(names) > 0 {
			t.Fatalf("missed %q", names)
		}
	})
}
