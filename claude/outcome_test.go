package claude

import (
	"reflect"
	"testing"
)

// The envelope allows no top-level key besides status, summary, data and
// error, so the CLI rejects a payload put beside data instead of inside it.
func TestOutcomeSchemaClosesTopLevel(t *testing.T) {
	data := map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}
	s := OutcomeSchema(data)
	if got, ok := s["additionalProperties"]; !ok || got != false {
		t.Errorf("additionalProperties = %v (set %v), want false", got, ok)
	}
	props := s["properties"].(map[string]any)
	var keys []string
	for k := range props {
		keys = append(keys, k)
	}
	for _, k := range []string{"status", "summary", "data", "error"} {
		if _, ok := props[k]; !ok {
			t.Errorf("properties lack %q: %v", k, keys)
		}
	}
	if len(props) != 4 {
		t.Errorf("properties = %v, want status, summary, data, error", keys)
	}
	// A failure Outcome has no data: only status and summary are required.
	if req := s["required"]; !reflect.DeepEqual(req, []string{"status", "summary"}) {
		t.Errorf("required = %v, want [status summary]", req)
	}
	// The data schema is passed through untouched.
	if _, ok := data["additionalProperties"]; ok || !reflect.DeepEqual(props["data"], data) {
		t.Errorf("data schema changed: %v", props["data"])
	}
	if _, ok := OutcomeSchema(nil)["additionalProperties"]; !ok {
		t.Error("OutcomeSchema(nil) lacks additionalProperties")
	}
}
