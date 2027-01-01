package mobius

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deepnoodle-ai/mobius/mobius/api"
)

// Mobius can hold an invocation for longer than an ordinary request may take.
// The client waits for it, sends it once, and keeps the ordinary timeout for
// everything else.
func TestInvokeActionOutlastsTheOrdinaryTimeout(t *testing.T) {
	var invokes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/actions/clay.run_lookup/invoke" {
			invokes.Add(1)
		}
		select {
		case <-time.After(400 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"completed","job_id":"job_1"}`))
	}))
	defer srv.Close()
	short := func(c *Client) { c.httpClient.Timeout = 100 * time.Millisecond }
	c, err := NewClient(WithBaseURL(srv.URL), WithAPIKey("mbx_test"), WithRetry(0), short)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.RawClient().InvokeActionWithResponse(context.Background(), "clay.run_lookup", api.InvokeActionJSONRequestBody{})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if resp.StatusCode() != http.StatusOK || invokes.Load() != 1 {
		t.Fatalf("status = %d after %d requests, want 200 after 1", resp.StatusCode(), invokes.Load())
	}
	if _, err := c.RawClient().GetActionInvocationWithResponse(context.Background(), "org_1", "job_1"); err == nil {
		t.Fatal("an ordinary request should keep the ordinary timeout")
	}
}
