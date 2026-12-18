package spec

import (
	"encoding/json"

	"github.com/SuperMarioYL/callpatch/internal/repair"
)

// DeepSeek-V4 emits tool calls wrapped in <｜tool▁call▁arguments▁begin｜>…
// <｜tool▁call▁end｜> sentinel runs. The local server's OpenAI-compatible shim
// sometimes fails to strip them, so the reassembled arguments buffer carries
// the sentinels (invalid JSON) and is frequently truncated. The DeepSeek
// RepairSpec strips sentinel runs, then closes unbalanced braces.

// deepSeekSentinelOpen / Close are the DeepSeek tool-call control tokens that
// leak into the arguments buffer when the local shim under-strips them.
const (
	deepSeekSentinelOpen  = "<｜"
	deepSeekSentinelClose = "｜>"
)

func init() {
	Register(RepairSpec{
		Model:        "deepseek-v4",
		Envelope:     EnvelopeDeltaAssembled,
		FailureModes: []FailureMode{FailureTruncatedJSON, FailureUnbalancedBraces, FailureQuoteEscapeBreak},
		Strategies:   []RepairStrategy{StrategyStripSentinels, StrategyBraceBalance},
		// Sentinel text can appear inside a JSON string in an already-valid
		// document; only invalid buffers are candidates for repair. Valid JSON
		// always takes the pipeline's untouched passthrough path.
		Detect: func(buf []byte) bool {
			return !json.Valid(buf)
		},
		Repair: deepseekRepair,
	})
}

func deepseekRepair(buf []byte) ([]byte, int, error) {
	consumed := len(buf)
	buf, _ = repair.StripBetween(buf, deepSeekSentinelOpen, deepSeekSentinelClose)
	buf, _ = repair.BalanceBraces(buf)
	return buf, consumed, nil
}
