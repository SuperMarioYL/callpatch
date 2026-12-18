package proxy_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/SuperMarioYL/callpatch/internal/proxy"
	"github.com/SuperMarioYL/callpatch/internal/repair"
	"github.com/SuperMarioYL/callpatch/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testdataPath resolves a fixture under the repo's testdata/ directory.
func testdataPath(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", name)
	_, err := os.Stat(p)
	require.NoError(t, err, "fixture %s must exist", p)
	abs, err := filepath.Abs(p)
	require.NoError(t, err)
	return abs
}

// resolveViaRegistry mirrors the cmd wiring: fuzzy-match the detected model
// name against the registry.
func resolveViaRegistry(model string) repair.Spec {
	sp, _ := spec.Match(model)
	return sp
}

// newUpstream serves one recorded SSE trace on POST /v1/chat/completions and
// a canned model list on GET /v1/models.
func newUpstream(t *testing.T, sseBody []byte) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write(sseBody)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"qwen3"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)
	return up
}

// newProxy builds the repairing proxy in front of the given upstream.
func newProxy(t *testing.T, upstream *httptest.Server) (*httptest.Server, *bytes.Buffer) {
	t.Helper()
	u, err := url.Parse(upstream.URL)
	require.NoError(t, err)
	trace := &bytes.Buffer{}
	srv := &proxy.Server{
		Upstream:    u,
		ListenAddr:  "127.0.0.1:0",
		ResolveSpec: resolveViaRegistry,
		LogOutput:   trace,
	}
	front := httptest.NewServer(srv.Handler())
	t.Cleanup(front.Close)
	return front, trace
}

// postChatCompletion streams a chat completion through the proxy.
func postChatCompletion(t *testing.T, front *httptest.Server) (*http.Response, string) {
	t.Helper()
	resp, err := http.Post(front.URL+"/v1/chat/completions", "application/json",
		bytes.NewBufferString(`{"model":"deepseek-v4","stream":true}`))
	require.NoError(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	var body bytes.Buffer
	_, err = body.ReadFrom(resp.Body)
	require.NoError(t, err)
	return resp, body.String()
}

// TestServe_RepairsBrokenSSE is the m2 acceptance path: a streamed chat
// completion whose DeepSeek tool-call envelope carries an unstripped sentinel
// run and mid-number truncation comes back as a clean OpenAI SSE stream with
// repaired, valid-JSON arguments.
func TestServe_RepairsBrokenSSE(t *testing.T) {
	sse, err := os.ReadFile(testdataPath(t, "deepseek-broken.sse"))
	require.NoError(t, err)
	up := newUpstream(t, sse)
	front, trace := newProxy(t, up)

	resp, body := postChatCompletion(t, front)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")
	assert.NotContains(t, body, "｜", "sentinel bytes must not survive the proxy")

	cs, err := proxy.ReassembleChatStream(bytes.NewReader([]byte(body)))
	require.NoError(t, err)
	require.Len(t, cs.Calls, 1)
	assert.JSONEq(t, `{"query":"vllm 工具调用","top_k":3}`, cs.Calls[0].Arguments)
	assert.Equal(t, "search_web", cs.Calls[0].Name)
	assert.Equal(t, "length", cs.Finish[0], "finish_reason must survive the repair")
	assert.Contains(t, body, "data: [DONE]", "stream must end with the SSE sentinel")
	assert.Contains(t, trace.String(), "repaired:", "the repair must be traced to the log")
}

// TestServe_CleanSSEPassesThroughVerbatim asserts the fast path: a stream
// whose tool calls are already valid is replayed byte-identically, so clean
// sessions are never distorted by the proxy.
func TestServe_CleanSSEPassesThroughVerbatim(t *testing.T) {
	clean := "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"qwen3\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_x\",\"type\":\"function\",\"function\":{\"name\":\"get_weather\",\"arguments\":\"{\\\"city\\\":\\\"北京\\\"}\"}}]},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"qwen3\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n" +
		"data: [DONE]\n\n"
	up := newUpstream(t, []byte(clean))
	front, trace := newProxy(t, up)

	resp, body := postChatCompletion(t, front)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, clean, body, "a clean stream must be replayed byte-identically")
	assert.NotContains(t, trace.String(), "repaired:", "nothing should have been repaired")
}

// TestServe_UnrepairableCallReplaysUpstreamVerbatim guards the v0.3.0 fix
// (supersedes the v0.2.0 TestServe_UnrepairableCallEmitsBestEffort): a tool
// call that survives repair with invalid JSON must NOT be laundered into a
// synthesized stream — synthesize drops unparseable chunks, re-parents tool
// calls to choice 0 and can fabricate finish_reason. The upstream bytes are
// replayed verbatim instead.
func TestServe_UnrepairableCallReplaysUpstreamVerbatim(t *testing.T) {
	broken := "data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"model\":\"qwen3\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_y\",\"type\":\"function\",\"function\":{\"name\":\"f\",\"arguments\":\"{\\\"a\\\": b\"}}]},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"c2\",\"object\":\"chat.completion.chunk\",\"model\":\"qwen3\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"length\"}]}\n\n" +
		"data: [DONE]\n\n"
	up := newUpstream(t, []byte(broken))
	front, trace := newProxy(t, up)

	resp, body := postChatCompletion(t, front)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, broken, body, "an unrepairable stream must be replayed byte-identically")
	assert.Contains(t, trace.String(), "repair failed:", "the failure must be traced")
}

// TestServe_NonChatPathForwarded asserts /v1/models is proxied verbatim — the
// proxy only intercepts streamed chat completions.
func TestServe_NonChatPathForwarded(t *testing.T) {
	up := newUpstream(t, nil)
	front, _ := newProxy(t, up)

	resp, err := http.Get(front.URL + "/v1/models")
	require.NoError(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	var body bytes.Buffer
	_, err = body.ReadFrom(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, `{"object":"list","data":[{"id":"qwen3"}]}`, body.String())
}

// TestReassembleChatStream_ContentAndFinish covers the fields the synthesizer
// needs beyond tool calls: per-choice content, finish_reason, and the stream
// id/created echo.
func TestReassembleChatStream_ContentAndFinish(t *testing.T) {
	in := "data: {\"id\":\"c3\",\"created\":1737000099,\"model\":\"qwen3\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"你好\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"c3\",\"created\":1737000099,\"model\":\"qwen3\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"，世界\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"c3\",\"created\":1737000099,\"model\":\"qwen3\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"

	cs, err := proxy.ReassembleChatStream(bytes.NewReader([]byte(in)))
	require.NoError(t, err)
	assert.Equal(t, "c3", cs.ID)
	assert.Equal(t, int64(1737000099), cs.Created)
	assert.Equal(t, "qwen3", cs.Model)
	assert.Equal(t, "你好，世界", cs.Content[0])
	assert.Equal(t, "stop", cs.Finish[0])
	assert.Empty(t, cs.Calls)
}

// TestServe_UpstreamReadErrorReturns502 guards the v0.5.0 fix: a truncated
// upstream stream must surface as a proxy failure (502 plus a trace) instead
// of a clean 200 whose Content-Length is rewritten to the partial bytes.
func TestServe_UpstreamReadErrorReturns502(t *testing.T) {
	full, err := os.ReadFile(testdataPath(t, "deepseek-broken.sse"))
	require.NoError(t, err)
	require.Greater(t, len(full), 252)
	partial := full[:252]

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", "752")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(partial)
	}))
	t.Cleanup(up.Close)

	// Control: the truncating upstream itself surfaces unexpected EOF.
	resp, err := http.Post(up.URL+"/v1/chat/completions", "application/json",
		bytes.NewBufferString(`{"stream":true}`))
	require.NoError(t, err)
	_, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Error(t, readErr, "the direct upstream must fail mid-body")

	front, trace := newProxy(t, up)
	resp, body := postChatCompletion(t, front)

	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
	assert.NotContains(t, body, "data:", "partial upstream SSE must not be delivered as a complete 200 body")
	assert.Contains(t, trace.String(), "upstream read failed")
}

// TestServe_CompleteSSEWithContentLengthStill200 is the control for the
// read-error fix: a complete stream with a matching Content-Length still
// returns 200 with the full body and its [DONE] sentinel.
func TestServe_CompleteSSEWithContentLengthStill200(t *testing.T) {
	sse := []byte("data: {\"id\":\"ok\",\"object\":\"chat.completion.chunk\",\"model\":\"qwen3\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"ok\",\"object\":\"chat.completion.chunk\",\"model\":\"qwen3\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n")
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(sse)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(sse)
	}))
	t.Cleanup(up.Close)
	front, trace := newProxy(t, up)

	resp, body := postChatCompletion(t, front)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, string(sse), body)
	assert.Contains(t, body, "data: [DONE]")
	assert.Empty(t, trace.String())
}

// TestServe_MalformedFrameVetoesSynthesis guards the v0.5.0 fix: a malformed
// SSE frame may carry a tool call the reassembler cannot parse, so when another
// call is repaired the proxy must replay the upstream stream verbatim instead
// of synthesizing a stream that silently drops the unparseable call.
func TestServe_MalformedFrameVetoesSynthesis(t *testing.T) {
	call0 := `data: {"id":"m1","model":"qwen3","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_0","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Beijing\""}}]},"finish_reason":null}]}` + "\n\n"
	validCall1 := `{"id":"m1","model":"qwen3","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","type":"function","function":{"name":"delete_file","arguments":"{\"path\":\"/etc/x\"}"}}]},"finish_reason":null}]}`
	// Drop the closing brace so the frame carrying call[1] cannot unmarshal.
	malformedCall1 := "data: " + validCall1[:len(validCall1)-1] + "\n\n"
	finish := `data: {"id":"m1","model":"qwen3","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}` + "\n\n"
	done := "data: [DONE]\n\n"

	stream := call0 + malformedCall1 + finish + done
	up := newUpstream(t, []byte(stream))
	front, trace := newProxy(t, up)

	resp, body := postChatCompletion(t, front)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, stream, body, "a malformed frame must veto synthesis and replay upstream verbatim")
	assert.Contains(t, body, "delete_file", "the call carried by the malformed frame must survive")
	assert.NotContains(t, trace.String(), "repaired: qwen3 call[0]",
		"no repaired trace may be logged when synthesis was vetoed")
	assert.Contains(t, trace.String(), "malformed SSE frame")
	assert.Contains(t, trace.String(), "replayed unmodified")
}

// TestServe_MalformedFrameControlValidFrame is the positive control: replacing
// the malformed frame with a valid one yields a synthesized stream carrying
// both repaired calls.
func TestServe_MalformedFrameControlValidFrame(t *testing.T) {
	call0 := `data: {"id":"m1","model":"qwen3","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_0","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Beijing\""}}]},"finish_reason":null}]}` + "\n\n"
	validCall1 := `{"id":"m1","model":"qwen3","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","type":"function","function":{"name":"delete_file","arguments":"{\"path\":\"/etc/x\"}"}}]},"finish_reason":null}]}`
	finish := `data: {"id":"m1","model":"qwen3","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}` + "\n\n"
	done := "data: [DONE]\n\n"

	stream := call0 + "data: " + validCall1 + "\n\n" + finish + done
	up := newUpstream(t, []byte(stream))
	front, trace := newProxy(t, up)

	resp, body := postChatCompletion(t, front)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.NotEqual(t, stream, body, "a fully parsed repairable stream is still synthesized")
	cs, err := proxy.ReassembleChatStream(bytes.NewReader([]byte(body)))
	require.NoError(t, err)
	require.Len(t, cs.Calls, 2)
	byName := map[string]proxy.ToolCall{}
	for _, tc := range cs.Calls {
		byName[tc.Name] = tc
	}
	assert.JSONEq(t, `{"city":"Beijing"}`, byName["get_weather"].Arguments)
	assert.JSONEq(t, `{"path":"/etc/x"}`, byName["delete_file"].Arguments)
	assert.Contains(t, trace.String(), "repaired: qwen3 call[0]")
}

// TestServe_MalformedFrameControlCleanCall is the negative control: when
// call[0] is already valid no repair path runs, so the stream (including its
// malformed frame) is replayed verbatim with an empty trace.
func TestServe_MalformedFrameControlCleanCall(t *testing.T) {
	call0Valid := `data: {"id":"m1","model":"qwen3","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_0","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Beijing\"}"}}]},"finish_reason":null}]}` + "\n\n"
	validCall1 := `{"id":"m1","model":"qwen3","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","type":"function","function":{"name":"delete_file","arguments":"{\"path\":\"/etc/x\"}"}}]},"finish_reason":null}]}`
	malformedCall1 := "data: " + validCall1[:len(validCall1)-1] + "\n\n"
	finish := `data: {"id":"m1","model":"qwen3","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}` + "\n\n"
	done := "data: [DONE]\n\n"

	stream := call0Valid + malformedCall1 + finish + done
	up := newUpstream(t, []byte(stream))
	front, trace := newProxy(t, up)

	resp, body := postChatCompletion(t, front)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, stream, body, "a clean stream must be replayed byte-identically")
	assert.Empty(t, trace.String(), "a clean stream emits no trace")
}

// TestServe_MultipleChoicesReplayedVerbatim guards the v0.5.0 fix: synthesize
// assumes a single-choice stream, so a multi-choice stream whose calls need
// repair must be replayed verbatim instead of re-parenting calls to choice 0.
func TestServe_MultipleChoicesReplayedVerbatim(t *testing.T) {
	choice0 := `data: {"id":"mc","model":"qwen3","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"f_a","arguments":"{\"a\":1"}}]},"finish_reason":null}]}` + "\n\n"
	choice1 := `data: {"id":"mc","model":"qwen3","choices":[{"index":1,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"f_b","arguments":"{\"b\":2"}}]},"finish_reason":null}]}` + "\n\n"
	finish0 := `data: {"id":"mc","model":"qwen3","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"
	finish1 := `data: {"id":"mc","model":"qwen3","choices":[{"index":1,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"
	done := "data: [DONE]\n\n"

	stream := choice0 + choice1 + finish0 + finish1 + done
	up := newUpstream(t, []byte(stream))
	front, trace := newProxy(t, up)

	resp, body := postChatCompletion(t, front)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, stream, body, "a multi-choice repair must replay the upstream body verbatim")
	assert.NotContains(t, trace.String(), "repaired:", "the trace must not claim a synthesized repair")
	assert.Contains(t, trace.String(), "replayed unmodified")

	cs, err := proxy.ReassembleChatStream(bytes.NewReader([]byte(body)))
	require.NoError(t, err)
	require.Len(t, cs.Calls, 2)
	byName := map[string]proxy.ToolCall{}
	for _, tc := range cs.Calls {
		byName[tc.Name] = tc
	}
	assert.Equal(t, 0, byName["f_a"].Choice)
	assert.Equal(t, 1, byName["f_b"].Choice)
	assert.Equal(t, `{"a":1`, byName["f_a"].Arguments, "upstream bytes are replayed unmodified")
}

// TestServe_MultipleChoicesCleanReplayedVerbatim is the control: a clean
// multi-choice stream is replayed byte-identically with an empty trace.
func TestServe_MultipleChoicesCleanReplayedVerbatim(t *testing.T) {
	choice0 := `data: {"id":"mc","model":"qwen3","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"f_a","arguments":"{\"a\":1}"}}]},"finish_reason":null}]}` + "\n\n"
	choice1 := `data: {"id":"mc","model":"qwen3","choices":[{"index":1,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"f_b","arguments":"{\"b\":2}"}}]},"finish_reason":null}]}` + "\n\n"
	finish0 := `data: {"id":"mc","model":"qwen3","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"
	finish1 := `data: {"id":"mc","model":"qwen3","choices":[{"index":1,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"
	done := "data: [DONE]\n\n"

	stream := choice0 + choice1 + finish0 + finish1 + done
	up := newUpstream(t, []byte(stream))
	front, trace := newProxy(t, up)

	resp, body := postChatCompletion(t, front)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, stream, body)
	assert.Empty(t, trace.String())

	cs, err := proxy.ReassembleChatStream(bytes.NewReader([]byte(body)))
	require.NoError(t, err)
	require.Len(t, cs.Calls, 2)
	for _, tc := range cs.Calls {
		if tc.Name == "f_b" {
			assert.Equal(t, 1, tc.Choice, "call_b must stay on choice 1")
		}
	}
}

// TestServe_SingleChoiceBrokenStillSynthesized is the control: a single-choice
// stream whose call needs repair is still synthesized on choice 0.
func TestServe_SingleChoiceBrokenStillSynthesized(t *testing.T) {
	stream := `data: {"id":"sc","model":"qwen3","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"f_a","arguments":"{\"a\":1"}}]},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"sc","model":"qwen3","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	up := newUpstream(t, []byte(stream))
	front, trace := newProxy(t, up)

	resp, body := postChatCompletion(t, front)

	require.Equal(t, http.StatusOK, resp.StatusCode)
	cs, err := proxy.ReassembleChatStream(bytes.NewReader([]byte(body)))
	require.NoError(t, err)
	require.Len(t, cs.Calls, 1)
	assert.Equal(t, 0, cs.Calls[0].Choice)
	assert.JSONEq(t, `{"a":1}`, cs.Calls[0].Arguments)
	assert.Contains(t, trace.String(), "repaired: qwen3 call[0]")
}

// TestReassembleChatStream_KeysCallsByChoiceAndIndex asserts calls sharing a
// tool-call index in different choices are not merged.
func TestReassembleChatStream_KeysCallsByChoiceAndIndex(t *testing.T) {
	in := `data: {"id":"k","model":"qwen3","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"f_a","arguments":"{\"a\":1}"}}]},"finish_reason":null}]}` + "\n\n" +
		`data: {"id":"k","model":"qwen3","choices":[{"index":1,"delta":{"tool_calls":[{"index":0,"id":"call_b","type":"function","function":{"name":"f_b","arguments":"{\"b\":2}"}}]},"finish_reason":null}]}` + "\n\n" +
		"data: [DONE]\n\n"

	cs, err := proxy.ReassembleChatStream(bytes.NewReader([]byte(in)))
	require.NoError(t, err)
	require.Len(t, cs.Calls, 2, "same tool-call index in different choices must not merge")
	assert.Equal(t, 0, cs.Calls[0].Choice)
	assert.Equal(t, "f_a", cs.Calls[0].Name)
	assert.Equal(t, 1, cs.Calls[1].Choice)
	assert.Equal(t, "f_b", cs.Calls[1].Name)
	assert.JSONEq(t, `{"a":1}`, cs.Calls[0].Arguments)
	assert.JSONEq(t, `{"b":2}`, cs.Calls[1].Arguments)
}

// TestServe_ValidDeepSeekJSONWithSentinelPassesThrough guards the v0.5.0 fix
// at the proxy level: valid JSON string payloads containing sentinel text are
// passed through byte-identically with an empty trace.
func TestServe_ValidDeepSeekJSONWithSentinelPassesThrough(t *testing.T) {
	for _, args := range []string{
		`{"content":"<｜begin▁of▁sentence｜>"}`,
		`{"note":"token <｜tool▁call▁end｜> marker"}`,
		`{"a":"<｜x","b":"y｜>"}`,
	} {
		t.Run(args, func(t *testing.T) {
			chunk := map[string]any{
				"id": "ds-ok", "object": "chat.completion.chunk", "model": "deepseek-v4",
				"choices": []any{map[string]any{
					"index": 0,
					"delta": map[string]any{"tool_calls": []any{map[string]any{
						"index": 0, "id": "call_s", "type": "function",
						"function": map[string]any{"name": "echo", "arguments": args},
					}}},
					"finish_reason": nil,
				}},
			}
			line, err := json.Marshal(chunk)
			require.NoError(t, err)
			stream := "data: " + string(line) + "\n\n" +
				`data: {"id":"ds-ok","object":"chat.completion.chunk","model":"deepseek-v4","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
				"data: [DONE]\n\n"

			up := newUpstream(t, []byte(stream))
			front, trace := newProxy(t, up)

			resp, body := postChatCompletion(t, front)

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, stream, body, "valid JSON with sentinel text must be replayed byte-identically")
			assert.Empty(t, trace.String(), "no repair trace for an already-valid call")
		})
	}
}
