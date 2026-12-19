package mobius

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

const (
	// spriteAPISocketPath is the Sprites.dev management socket, present only
	// inside a Sprite microVM. Its existence is how the worker detects that it
	// is running inside a Sprite.
	spriteAPISocketPath = "/.sprite/api.sock"
	// spriteTaskPrefix prefixes the Tasks-API hold each worker maintains. The
	// full task name is "mobius-worker-<worker_instance_id>": task names are
	// global to the Sprite, so scoping them per instance keeps two workers on
	// one Sprite (a pool, or two processes) from releasing each other's hold.
	spriteTaskPrefix = "mobius-worker"
	// spriteTaskExpire is the task's lifetime; refreshed on spriteHeartbeat-
	// Interval. Short enough that a crashed worker's hold releases on its own
	// (the Sprite then pauses), long enough to cover a missed refresh or two.
	spriteTaskExpire        = "5m"
	spriteHeartbeatInterval = 60 * time.Second
	spriteRequestTimeout    = 10 * time.Second
	// spriteRequiredRetryDelay separates the in-process attempts a required
	// hold makes before giving up. A single transient Tasks-API blip must not
	// bounce the whole worker through its Sprite Service supervisor.
	spriteRequiredRetryDelay    = 1 * time.Second
	spriteRequiredRetryAttempts = 3
	// spriteKeepAwakeURL is the Sprites 2 replacement for the Tasks API. A
	// Sprite has one keep-awake lease and each POST replaces it, so the worker
	// only ever extends it and never releases it; an idle lease lapses.
	spriteKeepAwakeURL = "http://sprite/v1/self/keep-awake"
	// spriteKeepAwakeDuration matches spriteTaskExpire: it outlives a missed
	// refresh or two, and a crashed or idle worker's lease lapses on its own.
	spriteKeepAwakeDuration = 5 * time.Minute
)

// spriteAPI is the Sprites management API generation the socket speaks.
type spriteAPI int

const (
	spriteAPIUnknown   spriteAPI = iota // not yet detected
	spriteAPITasks                      // Sprites 1: PUT/DELETE /v1/tasks/<name>
	spriteAPIKeepAwake                  // Sprites 2: GET/POST /v1/self/keep-awake
)

// spriteKeepAwakeState is the body of GET and POST /v1/self/keep-awake.
type spriteKeepAwakeState struct {
	KeepAwakeUntilMS int64 `json:"keep_awake_until_ms"`
	MaxKeepAwakeMS   int64 `json:"max_keep_awake_ms"`
}

var _ hold = (*spriteHold)(nil)

// spriteHold is the [hold] implementation for a Sprites.dev microVM.
//
// A Sprite pauses when idle. That freezes any long-running outbound operation a
// job is performing — a `git clone` is the canonical victim: compute stops
// mid-flight (the process's own clock included), the idle TCP/TLS connection to
// the remote eventually drops, and the clone fails ~3 minutes later with a
// misleading transport error ("the TLS connection was non-properly terminated").
//
// The Sprites Tasks API exposes a "task": a hold that keeps the VM running while
// it is live, reachable only from inside the VM over the management socket.
// While at least one job runs we maintain such a task with a short expiry,
// refreshed on an interval; once the worker has been idle for the configured
// keep-warm window we release it so the Sprite is free to pause again (and stop
// billing). The window is the single dial between the keep-warm modes: 0
// releases the instant the last job finishes (on-demand), a positive window
// bridges an agent's inter-tool-call think-gaps (recent-work), and the worker
// pins a baseline acquire for its whole lifetime in forever mode.
//
// Sprites 2 removed the Tasks API. There the hold is the Sprite's one
// keep-awake lease (POST /v1/self/keep-awake), which the worker only extends
// and never releases, so going idle lets the lease lapse rather than ending it.
type spriteHold struct {
	client       *http.Client
	taskName     string
	logger       *slog.Logger
	interval     time.Duration
	releaseGrace time.Duration
	// retryDelay separates required-mode establish/refresh retries; a field so
	// tests can shrink it.
	retryDelay time.Duration

	mu       sync.Mutex
	count    int
	degraded bool          // last refresh failed; tracked to log transitions once
	api      spriteAPI     // detected management API generation; set once
	refresh  bool          // poke(): re-establish immediately (environment may have resumed from a pause)
	wake     chan struct{} // coalesced signal that count changed
}

// newSpriteHold returns a [spriteHold] when the process is running inside a
// Sprite, or nil otherwise (the management socket is absent). The nil result is
// what [detectHold] uses to fall back to a no-op hold.
func newSpriteHold(logger *slog.Logger, taskName string, window time.Duration) *spriteHold {
	return newSpriteHoldWithPath(spriteAPISocketPath, logger, taskName, window)
}

func newSpriteHoldWithPath(socketPath string, logger *slog.Logger, taskName string, window time.Duration) *spriteHold {
	if !isSpriteSocket(socketPath) {
		return nil // not inside a Sprite
	}
	if logger == nil {
		logger = slog.Default()
	}
	if taskName == "" {
		taskName = spriteTaskPrefix
	}
	if window < 0 {
		window = 0
	}
	logger.Info("sprite keep-warm enabled", "socket", socketPath, "task", taskName, "window", window.String())
	return &spriteHold{
		client: &http.Client{
			Timeout: spriteRequestTimeout,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
				},
			},
		},
		taskName:     taskName,
		logger:       logger,
		interval:     spriteHeartbeatInterval,
		releaseGrace: window,
		retryDelay:   spriteRequiredRetryDelay,
		wake:         make(chan struct{}, 1),
	}
}

// isSpriteSocket reports whether path is a Unix domain socket. A plain stat
// "exists" check is not enough — only a socket is the Sprites management API.
func isSpriteSocket(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeSocket != 0
}

// acquire records one more in-flight job and nudges the maintainer to ensure the
// hold is established.
func (h *spriteHold) acquire() {
	h.mu.Lock()
	h.count++
	h.mu.Unlock()
	h.signal()
}

// release records one fewer in-flight job and nudges the maintainer to release
// the hold once the worker is idle.
func (h *spriteHold) release() {
	h.mu.Lock()
	if h.count > 0 {
		h.count--
	}
	h.mu.Unlock()
	h.signal()
}

func (h *spriteHold) active() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.count > 0
}

func (h *spriteHold) signal() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// poke flags that the environment may have just resumed from a pause. A task
// created before the pause may have expired while the VM was suspended (its
// expiry kept running on the host), so the maintainer must re-PUT it now
// rather than waiting for the next scheduled refresh.
func (h *spriteHold) poke() {
	h.mu.Lock()
	h.refresh = true
	h.mu.Unlock()
	h.signal()
}

func (h *spriteHold) pins() bool { return true }

// takeRefresh consumes the poke flag.
func (h *spriteHold) takeRefresh() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.refresh
	h.refresh = false
	return r
}

// run maintains the Sprite task for the worker's lifetime. A single goroutine
// owns all task I/O, so there is no create/delete race between concurrent jobs:
// it creates the task when work first appears, refreshes it on h.interval, and
// releases it once the worker has been idle for the keep-warm window (so it
// bridges the inter-tool-call think-gap) or when ctx is cancelled. If
// opts.Required is set, a failed create/refresh (after in-process retries) is
// fatal so the worker exits under its Sprite Service supervisor instead of
// silently letting the Sprite pause.
func (h *spriteHold) run(ctx context.Context, opts holdRunOptions) error {
	t := time.NewTicker(h.interval)
	defer t.Stop()
	var grace *time.Timer
	var graceC <-chan time.Time
	stopGrace := func() {
		if grace != nil {
			grace.Stop()
			grace = nil
			graceC = nil
		}
	}
	held := false
	// A wanted hold that failed to establish is retried on retryC. A hold is
	// wanted while a job is in flight or until resumeUntil after an idle
	// resume, so a Tasks-API blip never leaves the Sprite free to pause under
	// a job or before the worker claims the job that woke it.
	var resumeUntil time.Time
	var retry *time.Timer
	var retryC <-chan time.Time
	stopRetry := func() {
		if retry != nil {
			retry.Stop()
			retry = nil
			retryC = nil
		}
	}
	wantHold := func() bool {
		return h.active() || time.Now().Before(resumeUntil)
	}
	armRetry := func() {
		stopRetry()
		if !held && wantHold() {
			retry = time.NewTimer(h.retryDelay)
			retryC = retry.C
		}
	}
	tryHold := func() {
		stopRetry()
		held = h.putTask(ctx)
		armRetry()
	}
	releaseOnExit := true
	defer func() {
		stopGrace()
		stopRetry()
		if held && releaseOnExit {
			h.deleteTask()
		}
	}()
	for {
		if h.takeRefresh() {
			switch {
			case held:
				// The environment resumed from a pause: the task may have
				// expired mid-suspend. Re-establish it before anything else.
				if ok := h.putTaskRetrying(ctx, opts); !ok && opts.Required {
					releaseOnExit = false
					return fmt.Errorf("mobius: required Sprite keep-warm hold could not be re-established after resume for task %q", h.taskName)
				}
			case h.releaseGrace > 0:
				// Resumed while idle and unheld. Something woke this Sprite,
				// almost always the server about to hand the worker a job.
				// Without a hold the Sprite pauses again as soon as the waking
				// exec ends, before the worker reconnects and claims, and the
				// job is failed as worker-unavailable. Hold for the keep-warm
				// window; the idle branch below arms its release.
				resumeUntil = time.Now().Add(h.releaseGrace)
				tryHold()
			}
		}
		switch active := h.active(); {
		case active && !held:
			stopGrace()
			stopRetry()
			held = h.putTaskRetrying(ctx, opts)
			if !held && opts.Required {
				releaseOnExit = false
				return fmt.Errorf("mobius: required Sprite keep-warm hold could not be established for task %q", h.taskName)
			}
			// Best-effort mode: keep trying while the job runs rather than
			// leaving it unheld until the next acquire.
			armRetry()
		case active && held:
			// Work resumed (or never stopped) within the grace window — keep the
			// hold and cancel any pending release.
			stopGrace()
		case !active && held && grace == nil:
			if h.releaseGrace <= 0 {
				// On-demand mode: no window; drop the hold the moment the worker
				// goes idle so the Sprite is free to pause.
				h.deleteTask()
				held = false
				continue
			}
			// Idle: arm the release grace instead of dropping the hold now, so a
			// next-tool-call job arriving in the think-gap still finds it warm.
			grace = time.NewTimer(h.releaseGrace)
			graceC = grace.C
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-h.wake:
		case <-retryC:
			retry, retryC = nil, nil
			// While a job is active the switch above retries on the next pass;
			// only an idle resume window needs the PUT here.
			if !held && !h.active() && wantHold() {
				tryHold()
			}
		case <-t.C:
			if held {
				if ok := h.putTaskRetrying(ctx, opts); !ok && opts.Required {
					// A failed refresh does not prove the already-created task is
					// gone. Leave any remaining expiry in place while the Sprite
					// Service restarts the worker and reacquires the hold.
					releaseOnExit = false
					return fmt.Errorf("mobius: required Sprite keep-warm hold refresh failed for task %q", h.taskName)
				}
			}
		case <-graceC:
			stopGrace()
			if !h.active() && held {
				h.deleteTask()
				held = false
			}
		}
	}
}

// ensure synchronously establishes the hold now and reports whether it is held.
// The caller (worker startup, for a lifetime-pinned hold) has already recorded
// its job via acquire; this lands the Tasks-API PUT before the worker begins
// claiming work, rather than waiting for the maintainer goroutine's first
// asynchronous pass. Best-effort: a failure is surfaced by putTask and retried
// on the interval.
func (h *spriteHold) ensure(ctx context.Context) bool {
	return h.putTask(ctx)
}

// putTaskRetrying is putTask plus, in required mode, a couple of quick
// in-process retries. Fail-closed is right for a required hold, but a single
// transient Tasks-API blip should not bounce the worker through its
// supervisor restart loop.
func (h *spriteHold) putTaskRetrying(ctx context.Context, opts holdRunOptions) bool {
	attempts := 1
	if opts.Required {
		attempts = spriteRequiredRetryAttempts
	}
	for i := 0; ; i++ {
		if h.putTask(ctx) {
			return true
		}
		if i >= attempts-1 || ctx.Err() != nil {
			return false
		}
		if err := sleepContext(ctx, h.retryDelay); err != nil {
			return false
		}
	}
}

// putTask creates or refreshes the hold and records whether it succeeded so the
// degraded↔healthy transition is logged once (not on every interval). A failure
// means the Sprite can pause mid-work, so it is surfaced at Warn — but never to
// job execution. The job keeps running; the hold is retried on the next tick.
func (h *spriteHold) putTask(ctx context.Context) bool {
	ok := h.doHold(ctx)
	h.mu.Lock()
	switch {
	case !ok && !h.degraded:
		h.degraded = true
		h.logger.Warn("sprite keep-warm: hold refresh failing; the environment may pause mid-work", "task", h.taskName)
	case ok && h.degraded:
		h.degraded = false
		h.logger.Info("sprite keep-warm: hold refresh recovered", "task", h.taskName)
	}
	h.mu.Unlock()
	return ok
}

func (h *spriteHold) apiGen() spriteAPI {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.api
}

func (h *spriteHold) setAPIGen(api spriteAPI) {
	h.mu.Lock()
	h.api = api
	h.mu.Unlock()
	h.logger.Info("sprite keep-warm: detected management API", "keep_awake", api == spriteAPIKeepAwake)
}

// doHold establishes or refreshes the hold through whichever management API
// this Sprite speaks. The generation is detected once, by probing GET
// /v1/self/keep-awake: a keep-awake state means Sprites 2, a 404 means Sprites
// 1 and its Tasks API. The probe goes first, rather than trying the task PUT,
// because on Sprites 2 a filter in front of the socket may refuse the PUT with
// something other than 404. Any other probe outcome leaves the generation
// undetected and falls back to the task PUT for this attempt.
func (h *spriteHold) doHold(ctx context.Context) bool {
	switch h.apiGen() {
	case spriteAPITasks:
		return h.doPutTask(ctx)
	case spriteAPIKeepAwake:
		return h.doKeepAwake(ctx)
	}
	state, status, err := h.getKeepAwake(ctx)
	switch {
	case err == nil:
		h.setAPIGen(spriteAPIKeepAwake)
		return h.extendKeepAwake(ctx, state)
	case status == http.StatusNotFound:
		h.setAPIGen(spriteAPITasks)
	}
	return h.doPutTask(ctx)
}

// doKeepAwake reads the Sprite's one keep-awake lease and extends it.
func (h *spriteHold) doKeepAwake(ctx context.Context) bool {
	state, _, err := h.getKeepAwake(ctx)
	if err != nil {
		h.logger.Debug("sprite keep-warm: keep-awake GET failed", "error", err)
		return false
	}
	return h.extendKeepAwake(ctx, state)
}

// extendKeepAwake POSTs a new lease only when it ends later than the current
// one. Each POST replaces the Sprite's single lease, so a shorter POST would
// cut short a longer lease that someone else took.
func (h *spriteHold) extendKeepAwake(ctx context.Context, cur spriteKeepAwakeState) bool {
	d := spriteKeepAwakeDuration
	if limit := time.Duration(cur.MaxKeepAwakeMS) * time.Millisecond; limit > 0 && d > limit {
		d = limit
	}
	want := time.Now().Add(d)
	if cur.KeepAwakeUntilMS >= want.UnixMilli() {
		return true // a longer lease already covers us
	}
	body := fmt.Sprintf(`{"duration_ms":%d}`, d.Milliseconds())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		spriteKeepAwakeURL, bytes.NewReader([]byte(body)))
	if err != nil {
		h.logger.Debug("sprite keep-warm: build keep-awake POST failed", "error", err)
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		h.logger.Debug("sprite keep-warm: keep-awake POST failed", "error", err)
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		h.logger.Debug("sprite keep-warm: keep-awake POST unexpected status", "status", resp.StatusCode)
		return false
	}
	return true
}

// getKeepAwake reads the Sprite's keep-awake lease. It returns an error unless
// the response is a 200 with a keep-awake state, and the HTTP status when one
// was received.
func (h *spriteHold) getKeepAwake(ctx context.Context) (spriteKeepAwakeState, int, error) {
	var state spriteKeepAwakeState
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spriteKeepAwakeURL, nil)
	if err != nil {
		return state, 0, err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return state, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return state, resp.StatusCode, fmt.Errorf("keep-awake GET status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&state); err != nil {
		return state, resp.StatusCode, fmt.Errorf("decode keep-awake state: %w", err)
	}
	if state.MaxKeepAwakeMS <= 0 {
		return state, resp.StatusCode, fmt.Errorf("keep-awake GET returned no max_keep_awake_ms")
	}
	return state, resp.StatusCode, nil
}

func (h *spriteHold) taskURL() string {
	return "http://sprite/v1/tasks/" + url.PathEscape(h.taskName)
}

func (h *spriteHold) doPutTask(ctx context.Context) bool {
	body := fmt.Sprintf(`{"expire":%q}`, spriteTaskExpire)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		h.taskURL(), bytes.NewReader([]byte(body)))
	if err != nil {
		h.logger.Debug("sprite keep-warm: build PUT failed", "error", err)
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		h.logger.Debug("sprite keep-warm: PUT failed", "error", err)
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		h.logger.Debug("sprite keep-warm: PUT unexpected status", "status", resp.StatusCode)
		return false
	}
	return true
}

// deleteTask releases the hold. It uses a fresh context so teardown still runs
// when the worker's context has already been cancelled. A 404 (already gone) is
// fine; all outcomes are best-effort. On Sprites 2 it does nothing: the
// keep-awake lease is shared by the whole Sprite, so the worker lets it lapse.
func (h *spriteHold) deleteTask() {
	if h.apiGen() == spriteAPIKeepAwake {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), spriteRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete,
		h.taskURL(), nil)
	if err != nil {
		h.logger.Debug("sprite keep-warm: build DELETE failed", "error", err)
		return
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.logger.Debug("sprite keep-warm: DELETE failed", "error", err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
}
