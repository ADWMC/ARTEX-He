package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/llmpolicy"
	"github.com/Autumn-27/norma/transcript"
)

func TestSiblingWorkersShareParentTaskCacheAffinity(t *testing.T) {
	var seenHeaders []string
	var seenKeys []string
	rt := &affinityTransport{
		base: affinityRT(func(req *http.Request) (*http.Response, error) {
			seenHeaders = append(seenHeaders, req.Header.Get("X-Session-Id"))
			data, _ := io.ReadAll(req.Body)
			var body map[string]any
			_ = json.Unmarshal(data, &body)
			if k, ok := body["prompt_cache_key"].(string); ok {
				seenKeys = append(seenKeys, k)
			}
			return affinityResponse(200, `{}`), nil
		}),
		format:  "openai",
		header:  "X-Session-Id",
		options: llmpolicy.Options{SessionHeaderMode: llmpolicy.Custom, PromptCacheKeyMode: llmpolicy.Session},
		routes:  map[string]routeBinding{},
	}

	makeReq := func(sid, taskKey string) *http.Request {
		ctx := transcript.WithSessionID(context.Background(), sid)
		ctx = WithCacheAffinityKey(ctx, taskKey)
		payload := `{"model":"deepseek","messages":[{"role":"user","content":"hi"}]}`
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.com/v1/chat/completions", strings.NewReader(payload))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(payload)), nil }
		return req
	}

	if _, err := rt.RoundTrip(makeReq("worker-1", "task:42")); err != nil {
		t.Fatalf("worker-1: %v", err)
	}
	if _, err := rt.RoundTrip(makeReq("worker-2", "task:42")); err != nil {
		t.Fatalf("worker-2: %v", err)
	}

	sum := sha256.Sum256([]byte("task:42"))
	wantKey := hex.EncodeToString(sum[:])
	if len(seenHeaders) != 2 || seenHeaders[0] != "task:42" || seenHeaders[1] != "task:42" {
		t.Fatalf("expected both workers to share X-Session-Id=task:42, got %v", seenHeaders)
	}
	if len(seenKeys) != 2 || seenKeys[0] != wantKey || seenKeys[1] != wantKey {
		t.Fatalf("expected both workers to share hashed prompt_cache_key=%s, got %v", wantKey, seenKeys)
	}
}
