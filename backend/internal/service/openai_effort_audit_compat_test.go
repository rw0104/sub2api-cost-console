package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestedEffortPreservesUltraAlongsidePersistent(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"top", `{"model":"gpt-6.1-sol","reasoning":{"effort":"ultra"}}`, "ultra"},
		{"output", `{"model":"gpt-6.1-sol","output_config":{"effort":"ultra"}}`, "ultra"},
		{"turn", `{"model":"gpt-6.1-sol","reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"ultra"}}]}`, "ultra"},
		{"persistent", `{"model":"gpt-6.3-astra","reasoning":{"effort":"disabled"}}`, ReasoningEffortPersistent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			var parsed map[string]any
			require.NoError(t, json.Unmarshal(raw, &parsed))
			model, ok := parsed["model"].(string)
			require.True(t, ok)
			effort, pending := InspectRequestedReasoningEffort(raw, model)
			require.False(t, pending)
			require.Equal(t, &tc.want, effort)
			require.Equal(t, &tc.want, CanonicalRequestedReasoningEffort(raw, model))
			require.Equal(t, &tc.want, CanonicalRequestedReasoningEffortFromReqBody(parsed, model))
			require.Equal(t, &tc.want, ResolveRequestedReasoningEffort(raw, model, model))
		})
	}
}
