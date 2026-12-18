package spec_test

import (
	"encoding/json"
	"testing"

	"github.com/SuperMarioYL/callpatch/internal/repair"
	"github.com/SuperMarioYL/callpatch/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestQwen3Pipeline_PreservesTrailingFenceInOpenString pins the v0.5.0 fix at
// the pipeline level: truncation inside an open string that ends with markdown
// backticks must close the string and object without deleting content.
func TestQwen3Pipeline_PreservesTrailingFenceInOpenString(t *testing.T) {
	sp, ok := spec.Match("qwen3")
	require.True(t, ok)
	pipe := repair.NewPipeline(sp)

	readme := `{"path":"README.md","content":"# Hi` + "\n\n```bash\nnpm test\n``` "
	cases := []struct {
		name    string
		in      string
		content string
	}{
		{"short", `{"path":"a.md","content":"` + "```", "```"},
		{"readme", readme, "# Hi\n\n```bash\nnpm test\n``` "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clean, rpt := pipe.Repair([]byte(tc.in))
			require.NoError(t, rpt.Err)
			assert.True(t, rpt.Repaired)
			assert.True(t, json.Valid(clean), "repaired output must be valid JSON: %s", clean)
			var got struct {
				Content string `json:"content"`
			}
			require.NoError(t, json.Unmarshal(clean, &got))
			assert.Equal(t, tc.content, got.Content)
		})
	}
}

// TestQwen3Pipeline_FenceBehaviorRegressions keeps the closed-value
// passthrough and the documented closing-fence envelope unchanged after the
// string-state fix.
func TestQwen3Pipeline_FenceBehaviorRegressions(t *testing.T) {
	sp, ok := spec.Match("qwen3")
	require.True(t, ok)
	pipe := repair.NewPipeline(sp)

	closed := []byte(`{"path":"a.md","content":"` + "```" + `"}`)
	clean, rpt := pipe.Repair(closed)
	require.NoError(t, rpt.Err)
	assert.False(t, rpt.Repaired)
	assert.Equal(t, closed, clean)

	clean, rpt = pipe.Repair([]byte(`{"a":1}` + "\n" + "```"))
	require.NoError(t, rpt.Err)
	assert.True(t, rpt.Repaired)
	assert.JSONEq(t, `{"a":1}`, string(clean))

	clean, rpt = pipe.Repair([]byte("```json\n{\"a\":1}"))
	require.NoError(t, rpt.Err)
	assert.True(t, rpt.Repaired)
	assert.JSONEq(t, `{"a":1}`, string(clean))
}
