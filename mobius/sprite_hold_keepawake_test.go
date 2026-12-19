package mobius

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"
)

// keepAwakeSprite stands in for a Sprites 2 management socket: the Tasks API
// is gone (404) and the Sprite has one keep-awake lease that each POST
// replaces.
type keepAwakeSprite struct {
	mu       sync.Mutex
	untilMS  int64
	requests []string // "METHOD /path"
	posts    []int64  // duration_ms of each POST
}

func (s *keepAwakeSprite) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req.Method+" "+req.URL.Path)
	if req.URL.Path != "/v1/self/keep-awake" {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not_found"}`))
		return
	}
	switch req.Method {
	case http.MethodGet:
	case http.MethodPost:
		var body struct {
			DurationMS int64 `json:"duration_ms"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil ||
			body.DurationMS <= 0 || body.DurationMS > 3600000 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.posts = append(s.posts, body.DurationMS)
		s.untilMS = time.Now().UnixMilli() + body.DurationMS
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"auto_idle":           true,
		"idle_timeout_ms":     30000,
		"keep_awake_until_ms": s.untilMS,
		"max_keep_awake_ms":   3600000,
	})
}

func (s *keepAwakeSprite) postCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.posts)
}

func (s *keepAwakeSprite) sawMethod(method string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.requests {
		if len(r) > len(method) && r[:len(method)+1] == method+" " {
			return true
		}
	}
	return false
}

func newKeepAwakeHold(t *testing.T, s *keepAwakeSprite, window time.Duration) *spriteHold {
	t.Helper()
	sock := serveTaskSocket(t, s)
	h := newSpriteHoldWithPath(sock, slog.Default(), "mobius-worker-test", window)
	if h == nil {
		t.Fatal("expected a hold for a real socket, got nil")
	}
	return h
}

func TestSpriteHoldKeepAwakeOnSprites2(t *testing.T) {
	s := &keepAwakeSprite{}
	h := newKeepAwakeHold(t, s, 0)
	h.interval = 30 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = h.run(ctx, holdRunOptions{}) }()

	h.acquire()
	waitFor(t, func() bool { return s.postCount() >= 1 }, "keep-awake POST on acquire")
	s.mu.Lock()
	got := s.posts[0]
	s.mu.Unlock()
	if got != spriteKeepAwakeDuration.Milliseconds() {
		t.Fatalf("POST duration_ms = %d, want %d", got, spriteKeepAwakeDuration.Milliseconds())
	}
	waitFor(t, func() bool { return s.postCount() >= 2 }, "keep-awake refresh POST")

	// On-demand window: going idle must not release or shorten the lease.
	h.release()
	time.Sleep(50 * time.Millisecond)
	cancel()
	time.Sleep(20 * time.Millisecond)
	if s.sawMethod(http.MethodDelete) || s.sawMethod(http.MethodPut) {
		t.Fatalf("Sprites 2 hold sent a Tasks-API or release request: %v", s.requests)
	}
	if h.apiGen() != spriteAPIKeepAwake {
		t.Fatalf("api generation = %v, want keep-awake", h.apiGen())
	}
}

func TestSpriteHoldKeepAwakeNeverShortensLongerLease(t *testing.T) {
	// Someone else holds the Sprite awake for the next 50 minutes.
	other := time.Now().Add(50 * time.Minute).UnixMilli()
	s := &keepAwakeSprite{untilMS: other}
	h := newKeepAwakeHold(t, s, DefaultKeepWarmWindow)

	if !h.ensure(context.Background()) {
		t.Fatal("ensure reported no hold while a longer lease covers the Sprite")
	}
	if n := s.postCount(); n != 0 {
		t.Fatalf("POSTed %d times over a longer lease; that would shorten it", n)
	}
	s.mu.Lock()
	until := s.untilMS
	s.mu.Unlock()
	if until != other {
		t.Fatalf("lease changed from %d to %d", other, until)
	}

	// Once that lease is about to end, the worker extends it again.
	s.mu.Lock()
	s.untilMS = time.Now().Add(time.Minute).UnixMilli()
	s.mu.Unlock()
	if !h.ensure(context.Background()) {
		t.Fatal("ensure failed to extend a short lease")
	}
	if n := s.postCount(); n != 1 {
		t.Fatalf("POST count = %d, want 1", n)
	}
}

func TestSpriteHoldDetectsSprites1(t *testing.T) {
	// A Sprites 1 socket: the keep-awake path is unknown (404), tasks work.
	rec := &taskRecorder{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/self/keep-awake", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.Handle("/v1/tasks/", rec)
	sock := serveTaskSocket(t, mux)

	h := newSpriteHoldWithPath(sock, slog.Default(), "mobius-worker-test", 0)
	if h == nil {
		t.Fatal("expected a hold for a real socket, got nil")
	}
	h.interval = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = h.run(ctx, holdRunOptions{}) }()

	h.acquire()
	waitFor(t, func() bool {
		return rec.seenRequest(http.MethodPut, "/v1/tasks/mobius-worker-test")
	}, "task PUT on Sprites 1")
	h.release()
	waitFor(t, func() bool {
		return rec.seenRequest(http.MethodDelete, "/v1/tasks/mobius-worker-test")
	}, "task DELETE on Sprites 1")
	if h.apiGen() != spriteAPITasks {
		t.Fatalf("api generation = %v, want tasks", h.apiGen())
	}
}
