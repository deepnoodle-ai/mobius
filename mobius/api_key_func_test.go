package mobius

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/websocket"
)

// WithAPIKeyFunc is asked for the key before every request and every worker
// socket dial, so a key renewed while the client runs is the one sent.
func TestWithAPIKeyFuncSuppliesTheKeyForEachRequest(t *testing.T) {
	auth := make(chan string, 8)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth <- r.Header.Get("Authorization")
		if websocket.IsWebSocketUpgrade(r) {
			if conn, err := upgrader.Upgrade(w, r, nil); err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	keys := []string{"mbat_first", "mbat_second", "mbat_third"}
	calls := 0
	c, err := NewClient(WithBaseURL(srv.URL), WithAPIKeyFunc(func(context.Context) (string, error) {
		k := keys[calls]
		calls++
		return k, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// A generated-client call, a hand-written request, and a socket dial.
	if _, err := c.ac.GetOrgContextWithResponse(ctx, "current"); err != nil {
		t.Fatal(err)
	}
	if err := c.doWithHeaders(ctx, c.httpClient, http.MethodGet, "/v1/x", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	socket, _, err := c.dialWorkerSocket(ctx, "v1")
	if err != nil {
		t.Fatal(err)
	}
	_ = socket.conn.Close()

	for _, want := range keys {
		if got := <-auth; got != "Bearer "+want {
			t.Fatalf("Authorization = %q, want %q", got, "Bearer "+want)
		}
	}
}

// When the key function fails, nothing is sent and the caller gets its error.
func TestWithAPIKeyFuncErrorStopsTheRequest(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	errNoKey := errors.New("token file missing")
	c, err := NewClient(WithBaseURL(srv.URL), WithAPIKeyFunc(func(context.Context) (string, error) {
		return "", errNoKey
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := c.ac.GetOrgContextWithResponse(ctx, "current"); !errors.Is(err, errNoKey) {
		t.Fatalf("generated call error = %v, want %v", err, errNoKey)
	}
	if err := c.doWithHeaders(ctx, c.httpClient, http.MethodGet, "/v1/x", "", nil, nil, nil); !errors.Is(err, errNoKey) {
		t.Fatalf("request error = %v, want %v", err, errNoKey)
	}
	if _, _, err := c.dialWorkerSocket(ctx, "v1"); !errors.Is(err, errNoKey) {
		t.Fatalf("dial error = %v, want %v", err, errNoKey)
	}
	if hits != 0 {
		t.Fatalf("server got %d requests, want none", hits)
	}
}

// The last of WithAPIKey and WithAPIKeyFunc decides the key.
func TestAPIKeyOptionsLastOneWins(t *testing.T) {
	fn := WithAPIKeyFunc(func(context.Context) (string, error) { return "from_func", nil })
	for _, tc := range []struct {
		name string
		opts []Option
		want string
	}{
		{name: "func after key", opts: []Option{WithAPIKey("from_key"), fn}, want: "Bearer from_func"},
		{name: "key after func", opts: []Option{fn, WithAPIKey("from_key")}, want: "Bearer from_key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewClient(tc.opts...)
			if err != nil {
				t.Fatal(err)
			}
			h := http.Header{}
			if err := c.setRequestHeaders(context.Background(), h); err != nil {
				t.Fatal(err)
			}
			if got := h.Get("Authorization"); got != tc.want {
				t.Fatalf("Authorization = %q, want %q", got, tc.want)
			}
		})
	}
}
