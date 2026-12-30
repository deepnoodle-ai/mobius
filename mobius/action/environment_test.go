package action

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/deepnoodle-ai/mobius/mobius"
)

type testActionContext struct {
	context.Context
}

type testLeasedActionContext struct{ testActionContext }

func (testLeasedActionContext) LeaseToken() string { return "lease_active" }

// The job's lease stays out of the command's environment, where any process
// in the computer could read it. The worker's sockets find the job from the
// caller's parent processes instead.
func TestEnvironmentBashKeepsTheLeaseOutOfTheCommand(t *testing.T) {
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", realPath(t, t.TempDir()))
	out, err := NewEnvironmentBashAction().Execute(testLeasedActionContext{testActionContext{Context: context.Background()}}, map[string]any{
		"command": "printf '%s' \"${MOBIUS_JOB_LEASE_TOKEN:-none}\"",
	})
	if err != nil {
		t.Fatal(err)
	}
	result, ok := out.(map[string]any)
	if !ok || result["stdout"] != "none" {
		t.Fatalf("bash lease = %#v, want none in the environment", out)
	}
}

// While a bash command runs, its process is registered as the root of the
// job's process tree with the job's lease; when it ends, it is not.
func TestEnvironmentBashRegistersItsProcessForTheJob(t *testing.T) {
	dir := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", dir)
	pidFile, goFile := filepath.Join(dir, "pid"), filepath.Join(dir, "go")
	// Cancel the command and wait for it on every exit, so a failed check
	// does not leave the shell running until the command timeout.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		defer close(done)
		if _, err := NewEnvironmentBashAction().Execute(testLeasedActionContext{testActionContext{Context: ctx}}, map[string]any{
			"command": "echo $$ > pid; while [ ! -f go ]; do sleep 0.02; done",
		}); err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	}()
	// Poll for the registration, not only the pid file: the command can
	// write the file before the worker registers its process.
	var pid int
	var lease string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if pid == 0 {
			if raw, err := os.ReadFile(pidFile); err == nil {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			}
		}
		if pid != 0 {
			if got, ok := JobProcesses.Lease(pid); ok {
				lease = got
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("the command did not start")
	}
	if lease != "lease_active" {
		t.Fatalf("while running, pid %d lease = %q; want lease_active", pid, lease)
	}
	if err := os.WriteFile(goFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-done
	if _, ok := JobProcesses.Lease(pid); ok {
		t.Fatalf("pid %d is still registered after the command ended", pid)
	}
}

type testClientLeasedActionContext struct {
	testLeasedActionContext
	client *mobius.Client
}

func (c testClientLeasedActionContext) EnvironmentID() string        { return "env_test" }
func (c testClientLeasedActionContext) MobiusClient() *mobius.Client { return c.client }

// A session workspace download reads the person's file on the job lease; the
// worker's own credential cannot see a person's private uploads (#1866).
func TestEnvironmentArtifactDownloadSendsJobLease(t *testing.T) {
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", realPath(t, t.TempDir()))
	var lease string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/artifacts/art_upload/content" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		lease = r.Header.Get("X-Mobius-Lease-Token")
		_, _ = w.Write([]byte("upload bytes"))
	}))
	t.Cleanup(srv.Close)
	client, err := mobius.NewClient(mobius.WithBaseURL(srv.URL), mobius.WithAPIKey("mbx_worker"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testClientLeasedActionContext{testLeasedActionContext{testActionContext{Context: context.Background()}}, client}
	if _, err := NewEnvironmentArtifactDownloadAction().Execute(ctx, map[string]any{"artifact_id": "art_upload", "dest": "upload.docx"}); err != nil {
		t.Fatal(err)
	}
	if lease != "lease_active" {
		t.Fatalf("download lease header = %q, want the active job lease", lease)
	}
}

// Publishing needs the job lease. The worker key alone cannot create
// artifacts, so there is no lease-free upload to fall back to.
func TestEnvironmentArtifactPublishRequiresJobLease(t *testing.T) {
	workspace := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", workspace)
	writeFile(t, workspace, "report.txt", "hello")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	client, err := mobius.NewClient(mobius.WithBaseURL(srv.URL), mobius.WithAPIKey("mbx_worker"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testClientActionContext{testActionContext{Context: context.Background()}, client}
	_, err = NewEnvironmentArtifactPublishAction().Execute(ctx, map[string]any{"path": "report.txt"})
	if err == nil || !strings.Contains(err.Error(), "job lease") {
		t.Fatalf("publish without a lease: err = %v, want a job lease error", err)
	}
}

type testClientActionContext struct {
	testActionContext
	client *mobius.Client
}

func (c testClientActionContext) EnvironmentID() string        { return "env_test" }
func (c testClientActionContext) MobiusClient() *mobius.Client { return c.client }

func (testActionContext) Logger() *slog.Logger                               { return slog.Default() }
func (testActionContext) RunID() string                                      { return "run_test" }
func (testActionContext) JobID() string                                      { return "job_test" }
func (testActionContext) WorkflowName() string                               { return "" }
func (testActionContext) StepName() string                                   { return "step_test" }
func (testActionContext) Attempt() int                                       { return 1 }
func (testActionContext) Queue() string                                      { return "default" }
func (testActionContext) EmitEvent(eventType string, payload map[string]any) {}

// Bash: head+tail truncation with a prepended, self-describing notice and no
// parallel structured truncation fields (the agent is the only consumer).
func TestEnvironmentBashActionHeadTailTruncatesOutput(t *testing.T) {
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", realPath(t, t.TempDir()))
	out := executeEnvironmentAction(t, NewEnvironmentBashAction(), map[string]any{
		"command":          "printf 'abcdefghijklmnopqrstuvwxyz'",
		"max_output_bytes": 10,
	})

	stdout, _ := out["stdout"].(string)
	if !strings.HasPrefix(stdout, "[stdout truncated:") {
		t.Fatalf("stdout should lead with the truncation notice: %q", stdout)
	}
	if !strings.Contains(stdout, "16 B omitted") {
		t.Fatalf("stdout missing omitted-byte count: %q", stdout)
	}
	// Head is kept at the front, tail at the back, with a marker between them.
	if !strings.Contains(stdout, "abcde") || !strings.Contains(stdout, "vwxyz") {
		t.Fatalf("stdout should keep both head and tail: %q", stdout)
	}
	if strings.Index(stdout, "abcde") > strings.Index(stdout, "vwxyz") {
		t.Fatalf("head should precede tail: %q", stdout)
	}
	if !strings.Contains(stdout, "publish it as an artifact") {
		t.Fatalf("stdout missing bash recovery hint: %q", stdout)
	}
	if out["exit_code"] != 0 {
		t.Fatalf("exit_code = %#v, want 0", out["exit_code"])
	}
	// The removed structured contract must be gone.
	for _, k := range []string{"partial", "truncated", "bytes_omitted", "max_output_bytes", "stdout_truncated", "stdout_bytes_omitted", "truncation_notice"} {
		if _, ok := out[k]; ok {
			t.Fatalf("unexpected structured truncation key %q in %#v", k, out)
		}
	}
}

// Small output passes through byte-for-byte with no notice.
func TestEnvironmentBashActionKeepsSmallOutputIntact(t *testing.T) {
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", realPath(t, t.TempDir()))
	out := executeEnvironmentAction(t, NewEnvironmentBashAction(), map[string]any{
		"command": "printf 'hello world'",
	})
	if got := out["stdout"]; got != "hello world" {
		t.Fatalf("stdout = %#v, want exact passthrough", got)
	}
	if strings.Contains(fmt.Sprint(out["stdout"]), "truncated") {
		t.Fatalf("small output should carry no truncation notice: %#v", out)
	}
}

// Every action that starts a command in dir names a missing dir, or a dir
// that is a file, instead of reporting a missing program ("fork/exec
// /usr/bin/bash: no such file or directory").
func TestEnvironmentCommandActionsNameABadDir(t *testing.T) {
	root := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", root)
	writeFile(t, root, "notes.txt", "x")
	actions := map[string]mobius.Action{
		"bash":       NewEnvironmentBashAction(),
		"git.status": NewEnvironmentGitStatusAction(),
		"git.diff":   NewEnvironmentGitDiffAction(),
		"git.fetch":  NewEnvironmentGitFetchAction(),
	}
	dirs := map[string]string{
		"app":       `dir "app" does not exist`,
		"notes.txt": `dir "notes.txt" is not a folder`,
	}
	for name, action := range actions {
		for dir, want := range dirs {
			_, err := action.Execute(testActionContext{Context: context.Background()}, map[string]any{
				"command": "true",
				"dir":     dir,
			})
			if err == nil || err.Error() != want {
				t.Errorf("%s in %q: err = %v, want %s", name, dir, err, want)
			}
		}
	}
}

// git diff: a single oversized file falls back to head+tail on the bytes but
// still surfaces the diff header and the --stat recovery hint.
func TestEnvironmentGitDiffActionTruncatesSingleLargeFile(t *testing.T) {
	repo := newTestRepo(t)
	writeFile(t, repo, "notes.txt", "one\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "initial")
	writeFile(t, repo, "notes.txt", strings.Repeat("changed line\n", 80))

	out := executeEnvironmentAction(t, NewEnvironmentGitDiffAction(), map[string]any{
		"max_output_bytes": 80,
	})
	stdout, _ := out["stdout"].(string)
	if !strings.HasPrefix(stdout, "[git diff truncated:") {
		t.Fatalf("stdout should lead with the diff truncation notice: %q", stdout)
	}
	if !strings.Contains(stdout, "diff --git") {
		t.Fatalf("stdout should still contain diff content: %q", stdout)
	}
	if !strings.Contains(stdout, "--stat") {
		t.Fatalf("stdout missing diff recovery hint: %q", stdout)
	}
}

// git diff: many changed files are truncated on whole-file boundaries, so the
// presented text stays a valid diff and the notice counts files, not bytes.
func TestEnvironmentGitDiffActionTruncatesOnFileBoundaries(t *testing.T) {
	repo := newTestRepo(t)
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		writeFile(t, repo, name, "x\n")
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "initial")
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		writeFile(t, repo, name, strings.Repeat("line\n", 40))
	}

	out := executeEnvironmentAction(t, NewEnvironmentGitDiffAction(), map[string]any{
		"max_output_bytes": 300,
	})
	stdout, _ := out["stdout"].(string)
	if !strings.Contains(stdout, "of 3 files") {
		t.Fatalf("notice should count files out of 3: %q", stdout)
	}
	body := stdout
	if i := strings.Index(stdout, "]\n\n"); i >= 0 {
		body = stdout[i+3:]
	}
	shown := strings.Count(body, "diff --git ")
	if shown < 1 || shown >= 3 {
		t.Fatalf("expected whole-file truncation (1-2 of 3 files), got %d: %q", shown, stdout)
	}
}

// git status: truncation is line-based (no mid-line cut) and counts lines.
func TestEnvironmentGitStatusActionTruncatesByLine(t *testing.T) {
	repo := newTestRepo(t)
	for i := 0; i < 60; i++ {
		writeFile(t, repo, fmt.Sprintf("file-%02d.txt", i), "x\n")
	}

	out := executeEnvironmentAction(t, NewEnvironmentGitStatusAction(), map[string]any{
		"max_output_bytes": 60,
	})
	stdout, _ := out["stdout"].(string)
	if !strings.HasPrefix(stdout, "[git status truncated: showing ") || !strings.Contains(stdout, "lines") {
		t.Fatalf("stdout missing line-based status notice: %q", stdout)
	}
	if !strings.Contains(stdout, "pathspec") {
		t.Fatalf("stdout missing status recovery hint: %q", stdout)
	}
	// Every kept status line must be complete (start with a status code).
	body := stdout[strings.Index(stdout, "]\n\n")+3:]
	for _, ln := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		if ln == "" {
			continue
		}
		if len(ln) < 2 {
			t.Fatalf("status line looks cut mid-line: %q", ln)
		}
	}
}

// A bash call may ask for more than the other tools return, so a program can
// read a script's whole output.
func TestEnvironmentBashActionReturnsTheOutputItWasAskedFor(t *testing.T) {
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", realPath(t, t.TempDir()))
	command := "head -c 200000 /dev/zero | tr '\\0' x"
	whole := executeEnvironmentAction(t, NewEnvironmentBashAction(), map[string]any{
		"command": command, "max_output_bytes": 256 << 10,
	})
	if stdout, _ := whole["stdout"].(string); stdout != strings.Repeat("x", 200_000) {
		t.Fatalf("stdout is %d bytes, want all 200000", len(stdout))
	}
	cut := executeEnvironmentAction(t, NewEnvironmentBashAction(), map[string]any{"command": command})
	if stdout, _ := cut["stdout"].(string); !strings.HasPrefix(stdout, "[stdout truncated:") || len(stdout) > absoluteOutputMaxBytes {
		t.Fatalf("a call that names no size returned %d bytes", len(stdout))
	}
}

// A request above the most a call can ask for is clamped to it, which the
// override helper drives down so the clamp is observable.
func TestEnvironmentBashActionClampsRequestToItsCap(t *testing.T) {
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", realPath(t, t.TempDir()))
	setSizeForTest(t, &requestedCommandOutputMaxBytes, 8)
	out := executeEnvironmentAction(t, NewEnvironmentBashAction(), map[string]any{
		"command":          "printf 'abcdefghijklmnop'", // 16 bytes
		"max_output_bytes": 1000,                        // well above the cap
	})
	stdout, _ := out["stdout"].(string)
	if !strings.HasPrefix(stdout, "[stdout truncated:") {
		t.Fatalf("request above the cap should still truncate: %q", stdout)
	}
	if !strings.Contains(stdout, "kept first 4 B + last 4 B") {
		t.Fatalf("a cap of 8 should keep 4+4 bytes: %q", stdout)
	}
}

// files.read requests are clamped to the absolute cap too — an explicit oversized
// max_bytes cannot bypass the layer ceiling.
func TestEnvironmentFileReadActionClampsRequestToAbsoluteCap(t *testing.T) {
	root := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", root)
	body := strings.Repeat("0123456789", 30) // 300 bytes
	writeFile(t, root, "big.txt", body)
	setSizeForTest(t, &absoluteOutputMaxBytes, 8)

	out := executeEnvironmentAction(t, NewEnvironmentFileReadAction(), map[string]any{
		"path":      "big.txt",
		"max_bytes": 1_000_000, // far above the absolute cap
	})
	if out["truncated"] != true {
		t.Fatalf("oversized read request should be clamped and truncated: %#v", out)
	}
	if out["next_offset"] != int64(8) {
		t.Fatalf("next_offset = %#v, want 8 (clamped page size)", out["next_offset"])
	}
	content, _ := out["content"].(string)
	if !strings.HasPrefix(content, body[:8]) {
		t.Fatalf("content should start with the first 8 bytes: %q", content)
	}
}

// logs.tail requests are clamped to the absolute cap too.
func TestEnvironmentLogsTailActionClampsRequestToAbsoluteCap(t *testing.T) {
	logDir := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_WORKER_LOG_DIR", logDir)
	var b strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "line%03d\n", i)
	}
	if err := os.WriteFile(filepath.Join(logDir, "worker.log"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	setSizeForTest(t, &absoluteOutputMaxBytes, 40)

	out := executeEnvironmentAction(t, NewEnvironmentLogsTailAction(), map[string]any{
		"max_bytes": 1_000_000, // far above the absolute cap
	})
	content, _ := out["content"].(string)
	if !strings.HasPrefix(content, "[logs truncated:") {
		t.Fatalf("oversized logs request should be clamped and truncated: %q", content)
	}
	if !strings.Contains(content, "line099") {
		t.Fatalf("clamped logs.tail should still keep the newest lines: %q", content)
	}
}

// Lowering capturedOutputCeiling forces structural truncation to report an
// approximate ("N+") total, proving the ceiling knob is wired through the tool.
func TestEnvironmentGitStatusActionCeilingMarksApproxTotal(t *testing.T) {
	repo := newTestRepo(t)
	for i := 0; i < 60; i++ {
		writeFile(t, repo, fmt.Sprintf("file-%02d.txt", i), "x\n")
	}
	setSizeForTest(t, &capturedOutputCeiling, 40)

	out := executeEnvironmentAction(t, NewEnvironmentGitStatusAction(), map[string]any{
		"max_output_bytes": 400, // above the ceiling, so the ceiling is the constraint
	})
	stdout, _ := out["stdout"].(string)
	if !strings.HasPrefix(stdout, "[git status truncated: showing ") {
		t.Fatalf("expected a status truncation notice: %q", stdout)
	}
	if !strings.Contains(stdout, "+ lines") {
		t.Fatalf("hitting the capture ceiling should mark the total approximate: %q", stdout)
	}
}

// files.read: oversized reads paginate — truncated content carries an in-band
// trailer and a next_offset the agent can pass back to continue.
func TestEnvironmentFileReadActionPaginatesWithOffset(t *testing.T) {
	root := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", root)
	body := strings.Repeat("0123456789", 30) // 300 bytes
	writeFile(t, root, "big.txt", body)

	out := executeEnvironmentAction(t, NewEnvironmentFileReadAction(), map[string]any{
		"path":      "big.txt",
		"max_bytes": 100,
	})
	if out["truncated"] != true {
		t.Fatalf("expected truncated read: %#v", out)
	}
	if out["next_offset"] != int64(100) {
		t.Fatalf("next_offset = %#v, want 100", out["next_offset"])
	}
	content, _ := out["content"].(string)
	if !strings.HasPrefix(content, body[:100]) {
		t.Fatalf("content should start with first 100 bytes: %q", content)
	}
	if !strings.Contains(content, "offset=100") {
		t.Fatalf("content missing pagination trailer: %q", content)
	}

	// Continue from the reported offset.
	out2 := executeEnvironmentAction(t, NewEnvironmentFileReadAction(), map[string]any{
		"path":      "big.txt",
		"max_bytes": 100,
		"offset":    int64(100),
	})
	content2, _ := out2["content"].(string)
	if !strings.HasPrefix(content2, body[100:200]) {
		t.Fatalf("second page should start at offset 100: %q", content2)
	}
}

// files.list: entries are ranked newest-first and the overflow is reported with
// an accurate total (not an off-by-one "looks full" guess).
func TestEnvironmentFileListRanksNewestAndReportsTotal(t *testing.T) {
	root := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", root)
	for i := 0; i < 5; i++ {
		writeFile(t, root, fmt.Sprintf("f%d.txt", i), "x")
	}

	out := executeEnvironmentAction(t, NewEnvironmentFileListAction(), map[string]any{
		"max_entries": 2,
	})
	if out["truncated"] != true {
		t.Fatalf("expected truncated listing: %#v", out)
	}
	note, _ := out["note"].(string)
	if !strings.Contains(note, "of 5 entries") {
		t.Fatalf("note should report the true total: %q", note)
	}
	entries, _ := out["entries"].([]map[string]any)
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
}

// files.list is byte-capped too: a large max_entries cannot push the serialized
// listing past the absolute cap.
func TestEnvironmentFileListClampsToAbsoluteCap(t *testing.T) {
	root := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", root)
	for i := 0; i < 10; i++ {
		writeFile(t, root, fmt.Sprintf("file-with-a-longish-name-%02d.txt", i), "x")
	}
	setSizeForTest(t, &absoluteOutputMaxBytes, 200)

	out := executeEnvironmentAction(t, NewEnvironmentFileListAction(), map[string]any{
		"max_entries": 100, // far more than the byte budget allows
	})
	if out["truncated"] != true {
		t.Fatalf("listing over the byte cap should be truncated: %#v", out)
	}
	entries, _ := out["entries"].([]map[string]any)
	if len(entries) < 1 || len(entries) >= 10 {
		t.Fatalf("byte cap should bind before max_entries (1-9 of 10), got %d", len(entries))
	}
	note, _ := out["note"].(string)
	if !strings.Contains(note, "cap") {
		t.Fatalf("note should attribute truncation to the size cap: %q", note)
	}
}

// A listing that fits exactly must NOT report truncation (regression for the
// old `len(entries) >= maxEntries` false positive).
func TestEnvironmentFileListExactFitNotTruncated(t *testing.T) {
	root := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", root)
	writeFile(t, root, "a.txt", "x")
	writeFile(t, root, "b.txt", "x")

	out := executeEnvironmentAction(t, NewEnvironmentFileListAction(), map[string]any{
		"max_entries": 2,
	})
	if out["truncated"] != false {
		t.Fatalf("exact-fit listing should not be truncated: %#v", out)
	}
	if _, ok := out["note"]; ok {
		t.Fatalf("exact-fit listing should carry no note: %#v", out)
	}
}

// git diff: a diff that fits passes through verbatim with no notice.
func TestEnvironmentGitDiffActionSmallDiffPassthrough(t *testing.T) {
	repo := newTestRepo(t)
	writeFile(t, repo, "notes.txt", "one\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "initial")
	writeFile(t, repo, "notes.txt", "two\n")

	out := executeEnvironmentAction(t, NewEnvironmentGitDiffAction(), map[string]any{})
	stdout, _ := out["stdout"].(string)
	if !strings.Contains(stdout, "diff --git") {
		t.Fatalf("stdout = %q, want git diff output", stdout)
	}
	if strings.Contains(stdout, "truncated") {
		t.Fatalf("small diff should carry no truncation notice: %q", stdout)
	}
}

// git status: a status that fits passes through verbatim with no notice.
func TestEnvironmentGitStatusActionSmallStatusPassthrough(t *testing.T) {
	repo := newTestRepo(t)
	writeFile(t, repo, "only.txt", "x\n")

	out := executeEnvironmentAction(t, NewEnvironmentGitStatusAction(), map[string]any{})
	stdout, _ := out["stdout"].(string)
	if !strings.Contains(stdout, "??") {
		t.Fatalf("stdout = %q, want untracked status output", stdout)
	}
	if strings.Contains(stdout, "truncated") {
		t.Fatalf("small status should carry no truncation notice: %q", stdout)
	}
}

// files.read: a file within the limit is returned exactly, with no trailer,
// no truncated flag, and no next_offset.
func TestEnvironmentFileReadActionSmallFilePassthrough(t *testing.T) {
	root := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", root)
	writeFile(t, root, "small.txt", "hello")

	out := executeEnvironmentAction(t, NewEnvironmentFileReadAction(), map[string]any{
		"path": "small.txt",
	})
	if out["truncated"] != false {
		t.Fatalf("small read should not be truncated: %#v", out)
	}
	if out["content"] != "hello" {
		t.Fatalf("content = %#v, want exact passthrough", out["content"])
	}
	if _, ok := out["next_offset"]; ok {
		t.Fatalf("small read should carry no next_offset: %#v", out)
	}
}

// logs.tail: output above the byte cap keeps the tail (newest lines) behind a
// prepended notice; output within the cap passes through untouched.
func TestEnvironmentLogsTailActionByteCap(t *testing.T) {
	logDir := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_WORKER_LOG_DIR", logDir)
	var b strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "line%03d\n", i)
	}
	if err := os.WriteFile(filepath.Join(logDir, "worker.log"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	out := executeEnvironmentAction(t, NewEnvironmentLogsTailAction(), map[string]any{
		"max_bytes": 50,
	})
	content, _ := out["content"].(string)
	if !strings.HasPrefix(content, "[logs truncated:") {
		t.Fatalf("content should lead with the truncation notice: %q", content)
	}
	if !strings.Contains(content, "line099") || strings.Contains(content, "line000") {
		t.Fatalf("logs.tail should keep the newest lines, not the oldest: %q", content)
	}
}

func TestEnvironmentLogsTailActionSmallLogPassthrough(t *testing.T) {
	logDir := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_WORKER_LOG_DIR", logDir)
	if err := os.WriteFile(filepath.Join(logDir, "worker.log"), []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out := executeEnvironmentAction(t, NewEnvironmentLogsTailAction(), map[string]any{})
	content, _ := out["content"].(string)
	if strings.Contains(content, "truncated") {
		t.Fatalf("small log should carry no truncation notice: %q", content)
	}
	if !strings.Contains(content, "alpha") || !strings.Contains(content, "beta") {
		t.Fatalf("small log should be returned intact: %q", content)
	}
}

// Direct coverage of the head+tail truncator that backs bash and git
// clone/fetch (whose action wiring needs a live credential broker).
func TestHeadTailTruncator(t *testing.T) {
	// Negative: within budget, byte-for-byte passthrough.
	small := newHeadTailTruncator(100, "stdout", "hint")
	_, _ = small.Write([]byte("hello"))
	if got := small.present(); got != "hello" {
		t.Fatalf("small present = %q, want exact passthrough", got)
	}

	// Boundary: exactly at the limit omits nothing.
	exact := newHeadTailTruncator(10, "stdout", "hint")
	_, _ = exact.Write([]byte("abcdefghij"))
	if got := exact.present(); got != "abcdefghij" {
		t.Fatalf("exact-fit present = %q, want no truncation", got)
	}

	// Positive across multiple writes: keeps first + last, drops the middle.
	big := newHeadTailTruncator(10, "stdout", "publish an artifact")
	_, _ = big.Write([]byte("abcdef"))
	_, _ = big.Write([]byte("ghijklmnop"))
	got := big.present()
	if !strings.HasPrefix(got, "[stdout truncated:") {
		t.Fatalf("present should lead with a notice: %q", got)
	}
	if !strings.Contains(got, "abcde") || !strings.Contains(got, "lmnop") {
		t.Fatalf("present should keep head and tail: %q", got)
	}
	if !strings.Contains(got, "publish an artifact") {
		t.Fatalf("present should carry the hint: %q", got)
	}
}

func TestSplitDiffSections(t *testing.T) {
	single := "diff --git a/x b/x\n@@ -1 +1 @@\n-a\n+b\n"
	if got := splitDiffSections(single); len(got) != 1 {
		t.Fatalf("single-file diff split into %d sections", len(got))
	}
	multi := "diff --git a/x b/x\n@@ -1 +1 @@\n-a\n+b\ndiff --git a/y b/y\n@@ -1 +1 @@\n-c\n+d\n"
	if got := splitDiffSections(multi); len(got) != 2 {
		t.Fatalf("two-file diff split into %d sections", len(got))
	}
	if got := splitDiffSections("not a diff"); got != nil {
		t.Fatalf("non-diff text split into %#v, want nil", got)
	}
}

func TestTruncateByLines(t *testing.T) {
	// Negative: fits, returned unchanged.
	if got := truncateByLines("a\nb\n", 100, "git status", "hint", false); got != "a\nb\n" {
		t.Fatalf("fitting lines = %q, want passthrough", got)
	}
	// Positive: whole lines only, with a count.
	raw := strings.Repeat("xxxx\n", 5)
	got := truncateByLines(raw, 10, "git status", "hint", false)
	if !strings.HasPrefix(got, "[git status truncated: showing 2 of 5 lines") {
		t.Fatalf("line truncation notice = %q", got)
	}
	// Capped: hitting the capture ceiling marks the total as approximate.
	capped := truncateByLines("a\nb\nc\n", 100, "git status", "hint", true)
	if !strings.Contains(capped, "of 3+ lines") {
		t.Fatalf("capped total should be marked approximate: %q", capped)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := map[int]string{512: "512 B", 1536: "1.5 KB", 2 * 1024 * 1024: "2.0 MB"}
	for n, want := range cases {
		if got := humanBytes(n); got != want {
			t.Fatalf("humanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func executeEnvironmentAction(t *testing.T, action interface {
	Execute(mobius.Context, map[string]any) (any, error)
}, params map[string]any) map[string]any {
	t.Helper()
	out, err := action.Execute(testActionContext{Context: context.Background()}, params)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("output = %T, want map[string]any", out)
	}
	return result
}

func newTestRepo(t *testing.T) string {
	t.Helper()
	repo := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", repo)
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "Test User")
	return repo
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func realPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// setSizeForTest overrides one of the package-level size caps for the duration
// of a test and restores it afterward.
func setSizeForTest(t *testing.T, target *int, v int) {
	t.Helper()
	old := *target
	*target = v
	t.Cleanup(func() { *target = old })
}

// TestConfigureEnvironmentGitIdentityForcesBotIdentity locks in the fix for
// commits being misattributed to the base image's default git identity: the
// managed environment must overwrite that default with the Mobius bot identity,
// while a repo-local identity still takes precedence — the guarantee that makes
// force-setting the global identity safe.
func TestConfigureEnvironmentGitIdentityForcesBotIdentity(t *testing.T) {
	// Sandbox global + system git config to temp files so the test never reads
	// or mutates the developer's real ~/.gitconfig.
	tmp := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(tmp, "gitconfig"))
	t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(tmp, "gitconfig-system"))

	ctx := context.Background()

	// Seed the base image default identity a managed environment ships with —
	// the value the old "set only if unset" guard mistook for a real identity.
	if err := runGitConfigGlobal(ctx, "user.name", "Sprite"); err != nil {
		t.Fatal(err)
	}
	if err := runGitConfigGlobal(ctx, "user.email", "noreply@sprites.dev"); err != nil {
		t.Fatal(err)
	}

	setEnvironmentGitIdentity(ctx)

	// The credential helper names the running binary and nothing secret.
	if err := ConfigureEnvironmentGitCredentials(ctx); err != nil {
		t.Fatalf("ConfigureEnvironmentGitCredentials: %v", err)
	}
	if got := gitGlobalConfig(t, "credential.helper"); !strings.HasSuffix(got, "' git-credential-helper") {
		t.Fatalf("global credential.helper = %q, want the running binary's git-credential-helper", got)
	}

	// The base image default must be overridden by the Mobius bot identity.
	if got := gitGlobalConfig(t, "user.name"); got != environmentGitUserName {
		t.Fatalf("global user.name = %q, want %q", got, environmentGitUserName)
	}
	if got := gitGlobalConfig(t, "user.email"); got != environmentGitUserEmail {
		t.Fatalf("global user.email = %q, want %q", got, environmentGitUserEmail)
	}

	// Precedence guarantee: a repo-local identity still wins over the forced
	// global one, so a repo or user that sets its own identity keeps control of
	// commit attribution.
	repo := realPath(t, t.TempDir())
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.name", "Repo Local")
	runGit(t, repo, "config", "user.email", "local@example.com")
	writeFile(t, repo, "f.txt", "hi")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "local identity wins")
	if got := gitOutput(t, repo, "log", "-1", "--format=%an <%ae>"); got != "Repo Local <local@example.com>" {
		t.Fatalf("commit author = %q, want repo-local identity to win over forced global", got)
	}
}

// With the worker's global credential helper installed, a brokered fetch must
// authenticate through its own askpass alone. The helper runs without the job
// lease, so letting git call it printed a 403 into every follow-up fetch.
func TestRunGitWithCredentialSkipsGlobalCredentialHelper(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(tmp, "gitconfig"))
	t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(tmp, "gitconfig-system"))
	helper := filepath.Join(tmp, "helper.sh")
	writeFile(t, tmp, "helper.sh", "#!/bin/sh\necho 'global helper ran' >&2\nexit 1\n")
	if err := os.Chmod(helper, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := runGitConfigGlobal(ctx, "credential.useHttpPath", "true"); err != nil {
		t.Fatal(err)
	}
	if err := runGitConfigGlobal(ctx, "credential.helper", "!"+helper); err != nil {
		t.Fatal(err)
	}

	var sawToken bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/computers/env_test/git/credentials" {
			_, _ = w.Write([]byte(`{"username":"x-access-token","token":"tok_brokered"}`))
			return
		}
		if user, pass, ok := r.BasicAuth(); ok && user == "x-access-token" && pass == "tok_brokered" {
			sawToken = true
			http.NotFound(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	client, err := mobius.NewClient(mobius.WithBaseURL(srv.URL), mobius.WithAPIKey("mbx_worker"))
	if err != nil {
		t.Fatal(err)
	}
	actx := testClientLeasedActionContext{testLeasedActionContext{testActionContext{Context: ctx}}, client}
	repo := realPath(t, t.TempDir())
	runGit(t, repo, "init", "-q")

	origin := gitHubOrigin
	gitHubOrigin = srv.URL
	t.Cleanup(func() { gitHubOrigin = origin })

	out, err := runGitWithCredential(actx, "o/r", "fetch", repo, []string{"fetch", gitHubRemoteURL("o/r")})
	if err != nil {
		t.Fatal(err)
	}
	result, _ := out.(map[string]any)
	if stderr := fmt.Sprint(result["stderr"]); strings.Contains(stderr, "global helper ran") {
		t.Fatalf("brokered fetch ran the global credential helper: %q", stderr)
	}
	if !sawToken {
		t.Fatalf("git never sent the brokered token: %#v", out)
	}
}

// gitGlobalConfig reads a value from the (test-sandboxed) global git config.
func gitGlobalConfig(t *testing.T, key string) string {
	t.Helper()
	return gitOutput(t, "", "config", "--global", "--get", key)
}

// gitOutput runs a git command and returns its trimmed combined output.
func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// --- environment.git.clone failure/retry semantics ---

func TestGitResultExitCode(t *testing.T) {
	cases := []struct {
		name     string
		result   any
		wantCode int
		wantOK   bool
	}{
		{"int", map[string]any{"exit_code": 128}, 128, true},
		{"zero", map[string]any{"exit_code": 0}, 0, true},
		{"int64", map[string]any{"exit_code": int64(2)}, 2, true},
		{"float64 from json", map[string]any{"exit_code": float64(1)}, 1, true},
		{"missing key", map[string]any{"stderr": "boom"}, 0, false},
		{"not a map", "nope", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, ok := gitResultExitCode(tc.result)
			if code != tc.wantCode || ok != tc.wantOK {
				t.Fatalf("gitResultExitCode(%#v) = (%d, %v), want (%d, %v)", tc.result, code, ok, tc.wantCode, tc.wantOK)
			}
		})
	}
}

func TestCloneFailedErrorSurfacesExitAndStderrTail(t *testing.T) {
	stderr := "Cloning into 'repo'...\nremote: Repository not found.\nfatal: repository 'https://github.com/acme/missing.git/' not found\n"
	err := cloneFailedError("acme/missing", 128, stderr)
	msg := err.Error()
	if !strings.Contains(msg, "acme/missing") {
		t.Fatalf("error should name the repo: %q", msg)
	}
	if !strings.Contains(msg, "exit 128") {
		t.Fatalf("error should carry the exit code: %q", msg)
	}
	if !strings.Contains(msg, "Repository not found") || !strings.Contains(msg, "not found") {
		t.Fatalf("error should carry the git stderr tail: %q", msg)
	}
}

func TestLastNonEmptyLines(t *testing.T) {
	if got := lastNonEmptyLines("a\n\nb\n \nc\n", 2); got != "b; c" {
		t.Fatalf("lastNonEmptyLines = %q, want %q", got, "b; c")
	}
	if got := lastNonEmptyLines("   \n\n", 3); got != "" {
		t.Fatalf("all-blank should yield empty, got %q", got)
	}
	if got := lastNonEmptyLines("only", 3); got != "only" {
		t.Fatalf("single line = %q, want %q", got, "only")
	}
}

func TestDecorateGitCloneResultAddsCheckoutMetadata(t *testing.T) {
	root := realPath(t, t.TempDir())
	target := filepath.Join(root, "app")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, target, "init")
	runGit(t, target, "checkout", "-b", "main")
	runGit(t, target, "config", "user.email", "test@example.com")
	runGit(t, target, "config", "user.name", "Test User")
	writeFile(t, target, "README.md", "hello\n")
	runGit(t, target, "add", ".")
	runGit(t, target, "commit", "-m", "initial")
	head := gitOutput(t, target, "rev-parse", "HEAD")

	out := decorateGitCloneResult(context.Background(), map[string]any{
		"stdout":    "ok",
		"stderr":    "",
		"exit_code": 0,
	}, GitCloneInput{
		RepoFullName: "acme/app",
		Dest:         "app",
		Branch:       "main",
		Commit:       "abc123",
		FetchRef:     "refs/pull/7/head",
		Depth:        1,
	}, "app", target, "https://github.com/acme/app.git", true)

	if out["stdout"] != "ok" || out["exit_code"] != 0 {
		t.Fatalf("original command output was not preserved: %#v", out)
	}
	assertCloneMetadata(t, out, map[string]any{
		"repo_full_name":   "acme/app",
		"dir":              "app",
		"path":             target,
		"remote_url":       "https://github.com/acme/app.git",
		"branch":           "main",
		"requested_branch": "main",
		"commit":           head,
		"head_sha":         head,
		"requested_commit": "abc123",
		"fetch_ref":        "refs/pull/7/head",
		"depth":            1,
		"shallow":          false,
	})
}

func TestDecorateGitCloneResultSkipsGitStateOnFailure(t *testing.T) {
	target := filepath.Join(realPath(t, t.TempDir()), "missing")
	out := decorateGitCloneResult(context.Background(), map[string]any{
		"stderr":    "fatal",
		"exit_code": 128,
	}, GitCloneInput{
		RepoFullName: "acme/app",
		Dest:         "app",
		Commit:       "abc123",
		FetchRef:     "refs/pull/7/head",
	}, "app", target, "https://github.com/acme/app.git", false)

	assertCloneMetadata(t, out, map[string]any{
		"repo_full_name":   "acme/app",
		"dir":              "app",
		"path":             target,
		"remote_url":       "https://github.com/acme/app.git",
		"requested_commit": "abc123",
		"fetch_ref":        "refs/pull/7/head",
	})
	for _, key := range []string{"branch", "commit", "head_sha", "shallow"} {
		if _, ok := out[key]; ok {
			t.Fatalf("failure metadata should not include git state key %q: %#v", key, out)
		}
	}
}

func assertCloneMetadata(t *testing.T, got map[string]any, want map[string]any) {
	t.Helper()
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("%s = %#v, want %#v in %#v", key, got[key], value, got)
		}
	}
}

func TestCloneWithRetrySucceedsOnFirstAttempt(t *testing.T) {
	ctx := testActionContext{Context: context.Background()}
	attempts := 0
	res, err := cloneWithRetryFunc(ctx, "acme/repo", t.TempDir(), func() (any, error) {
		attempts++
		return map[string]any{"exit_code": 0, "stdout": "ok"}, nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (no retry on success)", attempts)
	}
	if m, _ := res.(map[string]any); m["stdout"] != "ok" {
		t.Fatalf("result not passed through: %#v", res)
	}
}

func TestCloneWithRetryRecoversAfterTransientExit(t *testing.T) {
	restore := gitCloneRetryDelay
	gitCloneRetryDelay = time.Millisecond
	defer func() { gitCloneRetryDelay = restore }()

	ctx := testActionContext{Context: context.Background()}
	attempts := 0
	res, err := cloneWithRetryFunc(ctx, "acme/repo", t.TempDir(), func() (any, error) {
		attempts++
		if attempts < 2 {
			// Transient 404: freshly minted token not yet propagated.
			return map[string]any{"exit_code": 128, "stderr": "remote: Repository not found."}, nil
		}
		return map[string]any{"exit_code": 0}, nil
	})
	if err != nil {
		t.Fatalf("expected recovery, got error: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2 (one retry then success)", attempts)
	}
	if code, _ := gitResultExitCode(res); code != 0 {
		t.Fatalf("final result should be the successful clone, got exit %d", code)
	}
}

func TestCloneWithRetryFailsHardAfterMaxAttempts(t *testing.T) {
	restore := gitCloneRetryDelay
	gitCloneRetryDelay = time.Millisecond
	defer func() { gitCloneRetryDelay = restore }()

	ctx := testActionContext{Context: context.Background()}
	attempts := 0
	_, err := cloneWithRetryFunc(ctx, "acme/missing", t.TempDir(), func() (any, error) {
		attempts++
		return map[string]any{"exit_code": 128, "stderr": "fatal: repository not found"}, nil
	})
	if err == nil {
		t.Fatalf("a persistently failing clone must return an error, got nil")
	}
	if attempts != gitCloneMaxAttempts {
		t.Fatalf("attempts = %d, want %d", attempts, gitCloneMaxAttempts)
	}
	if !strings.Contains(err.Error(), "exit 128") || !strings.Contains(err.Error(), "repository not found") {
		t.Fatalf("error missing diagnostic detail: %v", err)
	}
}

func TestCloneWithRetryReturnsInfraErrorImmediately(t *testing.T) {
	ctx := testActionContext{Context: context.Background()}
	attempts := 0
	sentinel := fmt.Errorf("credential broker unavailable")
	_, err := cloneWithRetryFunc(ctx, "acme/repo", t.TempDir(), func() (any, error) {
		attempts++
		return nil, sentinel
	})
	if err != sentinel {
		t.Fatalf("infra error should surface as-is, got %v", err)
	}
	if attempts != 1 {
		t.Fatalf("infra error must not retry, attempts = %d", attempts)
	}
}

func TestCloneWithRetryMissingExitCodeIsFailure(t *testing.T) {
	restore := gitCloneRetryDelay
	gitCloneRetryDelay = time.Millisecond
	defer func() { gitCloneRetryDelay = restore }()

	ctx := testActionContext{Context: context.Background()}
	_, err := cloneWithRetryFunc(ctx, "acme/repo", t.TempDir(), func() (any, error) {
		// A result with no exit_code is not evidence of success.
		return map[string]any{"stdout": ""}, nil
	})
	if err == nil {
		t.Fatalf("a result lacking exit_code must be treated as failure")
	}
}

func TestSleepContextCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(ctx, time.Hour); err == nil {
		t.Fatalf("sleepContext should return the context error when cancelled")
	}
}

func TestCloneWithRetryFailsFastOnMissingBranch(t *testing.T) {
	// "Remote branch X not found in upstream origin" is permanent — the branch
	// was deleted, merged-and-deleted, renamed, or force-pushed — so the retry
	// loop must fail on the FIRST attempt rather than burning every attempt on a
	// ref that will never reappear (and widening the window for a mutable branch
	// to vanish). This is the fix for the recurring PR-review clone failures.
	restore := gitCloneRetryDelay
	gitCloneRetryDelay = time.Millisecond
	defer func() { gitCloneRetryDelay = restore }()

	ctx := testActionContext{Context: context.Background()}
	attempts := 0
	_, err := cloneWithRetryFunc(ctx, "acme/app", t.TempDir(), func() (any, error) {
		attempts++
		return map[string]any{
			"exit_code": 128,
			"stderr":    "Cloning into 'app'...\nfatal: Remote branch codex/fix not found in upstream origin\n",
		}, nil
	})
	if err == nil {
		t.Fatalf("a missing branch must surface an error")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (missing branch is permanent, no retry)", attempts)
	}
	if !strings.Contains(err.Error(), "not found in upstream origin") {
		t.Fatalf("error should carry the git stderr tail: %v", err)
	}
}

func TestIsPermanentRefError(t *testing.T) {
	permanent := []string{
		"fatal: Remote branch codex/fix not found in upstream origin",
		"fatal: couldn't find remote ref refs/pull/47/head",
		"fatal: Could not find remote ref refs/heads/gone",
	}
	for _, s := range permanent {
		if !isPermanentRefError(s) {
			t.Fatalf("expected permanent ref error: %q", s)
		}
	}
	// "Repository not found" is the transient freshly-minted-token case and must
	// stay retryable, not be swept up as permanent.
	transient := []string{
		"remote: Repository not found.",
		"fatal: repository 'https://github.com/acme/missing.git/' not found",
		"fatal: Authentication failed",
		"",
	}
	for _, s := range transient {
		if isPermanentRefError(s) {
			t.Fatalf("must not classify transient/other as permanent: %q", s)
		}
	}
}

// A pull request checkout pins the PR's head commit, but reviewing it needs
// the base branch too. The checkout once held only the fetched commit, so
// `git diff origin/main...HEAD` failed and the assistant had to find the base
// commit by hand.
func TestImmutableCheckoutAlsoFetchesRemoteBranches(t *testing.T) {
	tmp, base, prHead := newPullRequestOrigin(t)
	actx := brokeredGitContext(t, func(int) bool { return true })

	target := filepath.Join(tmp, "checkout")
	out, err := prepareImmutableCheckout(actx, GitCloneInput{
		RepoFullName: "o/r",
		Commit:       prHead,
		FetchRef:     "refs/pull/7/head",
	}, target, false)
	if err != nil {
		t.Fatal(err)
	}
	if code, ok := gitResultExitCode(out); !ok || code != 0 {
		t.Fatalf("checkout failed: %#v", out)
	}
	if got := gitOutput(t, target, "rev-parse", "HEAD"); got != prHead {
		t.Fatalf("HEAD = %s, want the pull request head %s", got, prHead)
	}
	if got := gitOutput(t, target, "rev-parse", "origin/main"); got != base {
		t.Fatalf("origin/main = %s, want %s", got, base)
	}
	if got := gitOutput(t, target, "diff", "--name-only", "origin/main...HEAD"); got != "README.md" {
		t.Fatalf("diff against origin/main = %q, want README.md", got)
	}
}

// The branch fetch runs after the checkout is already at the requested
// commit, so its failure must not fail the clone.
func TestImmutableCheckoutSucceedsWhenBranchFetchFails(t *testing.T) {
	tmp, _, prHead := newPullRequestOrigin(t)
	// The first credential request (the checkout's fetch) succeeds; the
	// second (the branch fetch) fails.
	actx := brokeredGitContext(t, func(call int) bool { return call == 1 })

	target := filepath.Join(tmp, "checkout")
	out, err := prepareImmutableCheckout(actx, GitCloneInput{
		RepoFullName: "o/r",
		Commit:       prHead,
		FetchRef:     "refs/pull/7/head",
	}, target, false)
	if err != nil {
		t.Fatalf("a failed branch fetch failed the clone: %v", err)
	}
	if code, ok := gitResultExitCode(out); !ok || code != 0 {
		t.Fatalf("checkout failed: %#v", out)
	}
	if got := gitOutput(t, target, "rev-parse", "HEAD"); got != prHead {
		t.Fatalf("HEAD = %s, want the pull request head %s", got, prHead)
	}
}

// brokeredGitContext is an action context whose credential broker answers the
// nth request when ok(n) is true and returns 500 otherwise.
func brokeredGitContext(t *testing.T, ok func(call int) bool) testClientLeasedActionContext {
	t.Helper()
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if !ok(calls) {
			http.Error(w, "broker unavailable", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"username":"x-access-token","token":"tok_brokered"}`))
	}))
	t.Cleanup(srv.Close)
	client, err := mobius.NewClient(mobius.WithBaseURL(srv.URL), mobius.WithAPIKey("mbx_worker"))
	if err != nil {
		t.Fatal(err)
	}
	return testClientLeasedActionContext{testLeasedActionContext{testActionContext{Context: context.Background()}}, client}
}

// newPullRequestOrigin points gitHubOrigin at a local bare repository o/r
// with main and a pull request ref one commit ahead of it. It returns the
// temp directory and the two commits.
func newPullRequestOrigin(t *testing.T) (tmp, base, prHead string) {
	t.Helper()
	tmp = realPath(t, t.TempDir())
	// The clone cache goes in the workspace, which is otherwise this package's folder.
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", tmp)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(tmp, "gitconfig"))
	t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(tmp, "gitconfig-system"))

	// A bare "GitHub" repository with main and a pull request ref one commit
	// ahead of it.
	work := filepath.Join(tmp, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, "init", "-q", "-b", "main")
	runGit(t, work, "config", "user.email", "test@example.com")
	runGit(t, work, "config", "user.name", "Test")
	writeFile(t, work, "README.md", "base\n")
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-q", "-m", "base")
	base = gitOutput(t, work, "rev-parse", "HEAD")
	writeFile(t, work, "README.md", "change\n")
	runGit(t, work, "commit", "-q", "-am", "change")
	prHead = gitOutput(t, work, "rev-parse", "HEAD")
	runGit(t, work, "reset", "-q", "--hard", base)
	bare := filepath.Join(tmp, "origin", "o", "r.git")
	runGit(t, tmp, "clone", "-q", "--bare", work, bare)
	runGit(t, bare, "update-ref", "refs/pull/7/head", prHead)

	origin := gitHubOrigin
	gitHubOrigin = "file://" + filepath.Join(tmp, "origin")
	t.Cleanup(func() { gitHubOrigin = origin })
	return tmp, base, prHead
}

func TestEnvironmentActionsRegistersBothNames(t *testing.T) {
	names := map[string]bool{}
	for _, a := range EnvironmentActions() {
		if names[a.Name()] {
			t.Fatalf("duplicate action name %s", a.Name())
		}
		names[a.Name()] = true
	}
	for name := range names {
		var other string
		switch {
		case strings.HasPrefix(name, "computer."):
			other = "environment." + strings.TrimPrefix(name, "computer.")
		case strings.HasPrefix(name, "environment."):
			other = "computer." + strings.TrimPrefix(name, "environment.")
		default:
			t.Fatalf("unexpected stock action %s", name)
		}
		if !names[other] {
			t.Errorf("%s registered without %s", name, other)
		}
	}
}

func TestWithComputerActionAliases(t *testing.T) {
	got := WithComputerActionAliases([]string{"environment.bash", "computer.files.read", "custom.thing", "environment.agent.run", "computer.bash"})
	want := []string{"environment.bash", "computer.bash", "computer.files.read", "environment.files.read", "custom.thing", "environment.agent.run"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := WithComputerActionAliases(nil); got != nil {
		t.Fatalf("empty list = %v, want nil (advertise every registered action)", got)
	}
}
