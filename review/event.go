package review

import "encoding/json"

// streamEvent is a line of Claude Code's stream-json output, as far as the
// package reads it. decodeEvent is the only reader of that format.
type streamEvent struct {
	Type   string // "assistant", "user", "system", "result"…
	Blocks []contentBlock
}

// contentBlock is a piece of a message: a tool call when Type is "tool_use",
// its answer when it is "tool_result", or text.
type contentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
}

// decodeEvent reads line. What does not have the form it looks for is left
// empty, so that an odd value hides nothing else. It is a single decode into
// typed fields, so it sees every tool that a straight typed decode of the line
// sees: decoding a part of the line on its own would see fewer when a key comes
// twice.
func decodeEvent(line json.RawMessage) streamEvent {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Content []contentBlock `json:"content"` // a plain string holds no block
		} `json:"message"`
	}
	_ = json.Unmarshal(line, &ev)
	return streamEvent{Type: ev.Type, Blocks: ev.Message.Content}
}

// toolCalls are the tools the model calls in the event.
func (e streamEvent) toolCalls() []contentBlock {
	var out []contentBlock
	for _, b := range e.Blocks {
		if e.Type == "assistant" && b.Type == "tool_use" && b.Name != "" {
			out = append(out, b)
		}
	}
	return out
}

// toolUses returns the tool names called in an assistant event, whether the
// main agent or a subagent made the call.
func toolUses(line json.RawMessage) []string {
	var names []string
	for _, c := range decodeEvent(line).toolCalls() {
		names = append(names, c.Name)
	}
	return names
}
