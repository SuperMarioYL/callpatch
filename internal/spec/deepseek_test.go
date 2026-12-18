package spec_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/SuperMarioYL/callpatch/internal/proxy"
	"github.com/SuperMarioYL/callpatch/internal/repair"
	"github.com/SuperMarioYL/callpatch/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeepSeekPipeline_ValidJSONWithSentinelTextPassthrough pins the v0.5.0
// fix: sentinel text inside an already-valid JSON string is payload data, not
// a leaked envelope. Detect must not fire and the bytes must pass through
// untouched with Repaired=false.
func TestDeepSeekPipeline_ValidJSONWithSentinelTextPassthrough(t *testing.T) {
	sp, ok := spec.Match("deepseek-v4")
	require.True(t, ok)
	pipe := repair.NewPipeline(sp)

	cases := []struct {
		name string
		in   string
	}{
		{"single sentinel run", `{"content":"<｜begin▁of▁sentence｜>"}`},
		{"embedded close sentinel", `{"note":"token <｜tool▁call▁end｜> marker"}`},
		{"sentinel across members", `{"a":"<｜x","b":"y｜>"}`},
		{"escaped unicode form", `{"content":"\u003c\uff5cbegin\u2581of\u2581sentence\uff5c\u003e"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clean, rpt := pipe.Repair([]byte(tc.in))
			require.NoError(t, rpt.Err)
			assert.False(t, rpt.Repaired, "already-valid JSON must not be claimed as repaired")
			assert.Equal(t, tc.in, string(clean), "valid JSON must pass through byte-identical")
		})
	}
}

// TestDeepSeekPipeline_GenuinelyInvalidSentinelLeakRepairs is the regression
// guard: an invalid buffer carrying a leaked sentinel envelope still repairs
// to the same JSON with Repaired=true and no sentinel bytes.
func TestDeepSeekPipeline_GenuinelyInvalidSentinelLeakRepairs(t *testing.T) {
	sp, ok := spec.Match("deepseek-v4")
	require.True(t, ok)
	pipe := repair.NewPipeline(sp)

	in := `<｜tool▁call▁arguments▁begin｜>{"query":"vllm 工具调用","top_k":3`
	clean, rpt := pipe.Repair([]byte(in))
	require.NoError(t, rpt.Err)
	assert.True(t, rpt.Repaired)
	assert.True(t, json.Valid(clean), "repaired output must be valid JSON: %s", clean)
	assert.NotContains(t, string(clean), "｜")
	assert.JSONEq(t, `{"query":"vllm 工具调用","top_k":3}`, string(clean))
}

// TestDeepSeekPipeline_FixtureStillRepairs replays the recorded DeepSeek
// failure trace through the full reassemble -> pipeline path after the Detect
// change.
func TestDeepSeekPipeline_FixtureStillRepairs(t *testing.T) {
	sp, ok := spec.Match("deepseek-v4")
	require.True(t, ok)
	pipe := repair.NewPipeline(sp)

	f, err := os.Open(filepath.Join("..", "..", "testdata", "deepseek-broken.sse"))
	require.NoError(t, err)
	defer f.Close()
	_, calls, err := proxy.Reassemble(f)
	require.NoError(t, err)
	require.Len(t, calls, 1)

	clean, rpt := pipe.Repair([]byte(calls[0].Arguments))
	require.NoError(t, rpt.Err)
	assert.True(t, rpt.Repaired)
	assert.NotContains(t, string(clean), "｜")
	assert.JSONEq(t, `{"query":"vllm 工具调用","top_k":3}`, string(clean))
}
