package chat

import (
	"strings"
	"testing"

	"github.com/juev/gamma/internal/agent"
)

func TestStreamDoesNotCommitPartialOrConflictingCalls(t *testing.T) {
	const call = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"git_status","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n"
	const done = "data: [DONE]\n\n"
	for _, tc := range []struct {
		name, stream string
		tools        bool
	}{
		{"truncated", call, true},
		{"invalid args", strings.Replace(call, `"{}"`, `"null"`, 1) + done, true},
		{"finish conflict", strings.Replace(call, `"finish_reason":"tool_calls"`, `"finish_reason":"stop"`, 1) + done, true},
		{"text-only", call + done, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := readStream(strings.NewReader(tc.stream), tc.tools, func(e agent.Event) error {
				t.Errorf("unexpected event: %s", e.Type)
				return nil
			}); err == nil {
				t.Fatal("expected an invalid stream error")
			}
		})
	}
}
