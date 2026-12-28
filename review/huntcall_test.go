package review

import (
	"context"
	"slices"
	"testing"
	"time"
)

// huntSchemaArg is the hunt call's --json-schema.
const huntSchemaArg = `{"additionalProperties":false,"properties":{"data":{"properties":{"candidates":{"items":{"properties":{"claim":{"type":"string"},"id":{"minLength":1,"type":"string"},"kind":{"enum":["bug","checklist","spec"],"type":"string"},"line":{"type":"integer"},"path":{"type":"string"},"places":{"items":{"properties":{"line":{"type":"integer"},"path":{"type":"string"}},"required":["path","line"],"type":"object"},"type":"array"},"severity":{"enum":["P0","P1","P2"],"type":"string"},"title":{"type":"string"}},"required":["id","severity","kind","title","path","line","claim","places"],"type":"object"},"type":"array"},"diagram":{"type":"string"},"language":{"type":"string"},"pre_existing":{"items":{"properties":{"line":{"type":"integer"},"note":{"type":"string"},"path":{"type":"string"},"title":{"type":"string"}},"required":["title","path","line","note"],"type":"object"},"type":"array"},"summary":{"type":"string"}},"required":["language","summary","diagram","candidates","pre_existing"],"type":"object"},"error":{"properties":{"code":{"type":"string"},"message":{"type":"string"},"retryable":{"type":"boolean"}},"required":["code","message","retryable"],"type":"object"},"status":{"enum":["success","failure"],"type":"string"},"summary":{"type":"string"}},"required":["status","summary"],"type":"object"}`

// huntCallArgs is the hunt call's whole command line for prompt, with the
// system prompt sys.
func huntCallArgs(prompt, sys string) []string {
	return []string{
		"-p", prompt,
		"--output-format", "stream-json", "--verbose",
		"--setting-sources", "project",
		"--strict-mcp-config",
		"--tools", "Read,Grep,Glob",
		"--allowedTools", "Read,Grep,Glob",
		"--permission-mode", "dontAsk",
		"--json-schema", huntSchemaArg,
		"--max-turns", "200",
		"--max-budget-usd", "10.00",
		"--model", "claude-opus-5-6",
		"--restricted",
		"--append-system-prompt", sys,
	}
}

func huntArgs(t *testing.T, promptsDir string) (got []string, e replayEnv) {
	t.Helper()
	e = newReplayEnv(t)
	e.cfg.PromptsDir = promptsDir
	setStages(t, huntOutcome())
	if _, err := Replay(context.Background(), e.cfg, e.target); err != nil {
		t.Fatalf("Replay: %v", err)
	}
	return readCalls(t, e.record)[0].Args, e
}

func TestHuntCallArguments(t *testing.T) {
	got, e := huntArgs(t, "")
	want := huntCallArgs(e.target.String(), builtinPrompt(t, "SKILL.md")+"\n\n"+builtinPrompt(t, "lessons.md"))
	if !slices.Equal(got, want) {
		t.Errorf("arguments = %q\nwant %q", got, want)
	}
	if HuntTimeout != 30*time.Minute || HuntMaxTurns != 200 || HuntMaxBudgetUSD != 10 {
		t.Errorf("HuntTimeout, HuntMaxTurns, HuntMaxBudgetUSD = %s, %d, %v", HuntTimeout, HuntMaxTurns, HuntMaxBudgetUSD)
	}
}

// A prompts folder changes the text of the calls, never their tools, answer
// shape or limits, whatever its frontmatter says.
func TestPromptsFolderIsProseOnly(t *testing.T) {
	for name, head := range map[string]string{
		"no budget, Bash": "allowed-tools: Read, Bash\n",
		"every setting":   "allowed-tools: [Bash]\ntimeout: 1ms\nmax-budget: 500\noutput-schema: {type: array}\n",
		"not YAML":        "allowed-tools: [\n",
	} {
		dir := copyPrompts(t, "lessons.md")
		writeFixtureFile(t, dir, "SKILL.md", "---\n"+head+"---\n\nMy hunt.\n")
		if got, e := huntArgs(t, dir); !slices.Equal(got, huntCallArgs(e.target.String(), "My hunt.\n")) {
			t.Errorf("%s: arguments = %q", name, got)
		}
	}
}
