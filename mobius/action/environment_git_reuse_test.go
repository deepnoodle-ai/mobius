package action

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// reuseFixture is a remote (a bare repo standing in for GitHub) and a checkout
// of it whose origin URL names acme/app on GitHub, as a real clone's would.
type reuseFixture struct {
	remote, checkout string
}

func newReuseFixture(t *testing.T) reuseFixture {
	t.Helper()
	tmp := realPath(t, t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(tmp, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
	seed := filepath.Join(tmp, "seed")
	remote := filepath.Join(tmp, "remote.git")
	checkout := filepath.Join(tmp, "app")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, seed, "init", "-q", "-b", "main")
	writeFile(t, seed, "README.md", "one\n")
	writeFile(t, seed, "notes.txt", "notes\n")
	runGit(t, seed, "add", ".")
	runGit(t, seed, "commit", "-qm", "one")
	runGit(t, seed, "branch", "feature")
	runGit(t, tmp, "clone", "-q", "--bare", seed, remote)
	runGit(t, tmp, "clone", "-q", "--branch", "feature", remote, checkout)
	runGit(t, checkout, "remote", "set-url", "origin", "https://github.com/acme/app.git")
	recordCheckoutHead(context.Background(), checkout)
	return reuseFixture{remote: remote, checkout: checkout}
}

// push adds a commit to the remote's branch, as another contributor would.
func (f reuseFixture) push(t *testing.T, branch, file, content string) string {
	t.Helper()
	work := filepath.Join(filepath.Dir(f.remote), "pusher-"+branch+"-"+file)
	runGit(t, filepath.Dir(f.remote), "clone", "-q", "--branch", branch, f.remote, work)
	writeFile(t, work, file, content)
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-qm", "update "+file)
	runGit(t, work, "push", "-q", "origin", branch)
	return gitOutput(t, work, "rev-parse", "HEAD")
}

// forcePush replaces the remote branch with an unrelated rewrite.
func (f reuseFixture) forcePush(t *testing.T, branch string) string {
	t.Helper()
	work := filepath.Join(filepath.Dir(f.remote), "rewriter")
	runGit(t, filepath.Dir(f.remote), "clone", "-q", "--branch", branch, f.remote, work)
	runGit(t, work, "commit", "-q", "--amend", "-m", "rewritten")
	runGit(t, work, "push", "-q", "--force", "origin", branch)
	return gitOutput(t, work, "rev-parse", "HEAD")
}

// fetch runs the update's fetch against the local remote in place of GitHub.
func (f reuseFixture) fetch(t *testing.T) func(args []string) (any, error) {
	return func(args []string) (any, error) {
		local := append([]string(nil), args...)
		for i, arg := range local {
			if arg == "origin" {
				local[i] = f.remote
			}
		}
		// A bare `git fetch origin` uses origin's configured refspec; a path
		// has none, so spell it out.
		if args[len(args)-1] == "origin" {
			local = append(local, "+refs/heads/*:refs/remotes/origin/*")
		}
		return runLocalGit(context.Background(), f.checkout, local...)
	}
}

func (f reuseFixture) update(t *testing.T, in GitCloneInput) (any, error) {
	t.Helper()
	in.RepoFullName = "acme/app"
	return updateExistingCheckout(testActionContext{Context: context.Background()}, in, f.checkout, f.fetch(t))
}

func TestInspectCloneTargetRefusesAnythingButItsOwnRepo(t *testing.T) {
	f := newReuseFixture(t)
	ctx := context.Background()
	tmp := t.TempDir()

	if state, err := inspectCloneTarget(ctx, filepath.Join(tmp, "missing"), "acme/app"); err != nil || state != cloneTargetAbsent {
		t.Fatalf("missing dest = (%v, %v), want absent", state, err)
	}
	empty := filepath.Join(tmp, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if state, err := inspectCloneTarget(ctx, empty, "acme/app"); err != nil || state != cloneTargetEmpty {
		t.Fatalf("empty dest = (%v, %v), want empty", state, err)
	}
	if state, err := inspectCloneTarget(ctx, f.checkout, "Acme/App.git"); err != nil || state != cloneTargetSameRepo {
		t.Fatalf("same repo = (%v, %v), want same repo", state, err)
	}

	refused := map[string]string{
		"other repo":  f.checkout,
		"plain files": filepath.Join(tmp, "plain"),
		"a file":      filepath.Join(tmp, "file"),
		"a subdir":    filepath.Join(f.checkout, "sub"),
	}
	if err := os.MkdirAll(refused["plain files"], 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, refused["plain files"], "keep.txt", "mine")
	writeFile(t, tmp, "file", "mine")
	if err := os.MkdirAll(refused["a subdir"], 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, refused["a subdir"], "x.txt", "x")
	for name, dir := range refused {
		repo := "acme/app"
		if name == "other repo" {
			repo = "acme/other"
		}
		if _, err := inspectCloneTarget(ctx, dir, repo); err == nil || !strings.Contains(err.Error(), "choose another dest") {
			t.Fatalf("%s: want a refusal naming another dest, got %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(refused["plain files"], "keep.txt")); err != nil {
		t.Fatalf("inspection must not touch the destination: %v", err)
	}
}

func TestResetCloneTargetKeepsAPreexistingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dest")
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "partial", "x")
	if err := resetCloneTarget(dir, true); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("preexisting dest should be kept and emptied, got %v entries, err %v", len(entries), err)
	}
	if err := resetCloneTarget(dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("a dest this call created should be removed, stat err = %v", err)
	}
}

func TestUpdateExistingCheckoutFastForwardsBranchAndKeepsLocalChanges(t *testing.T) {
	f := newReuseFixture(t)
	writeFile(t, f.checkout, "notes.txt", "my uncommitted notes\n")
	writeFile(t, f.checkout, "scratch.txt", "untracked\n")
	before := gitOutput(t, f.checkout, "rev-parse", "HEAD")
	tip := f.push(t, "feature", "README.md", "two\n")
	// main moves too; the update must refresh origin/main, not only the
	// named branch.
	mainTip := f.push(t, "main", "OTHER.md", "landed\n")

	res, err := f.update(t, GitCloneInput{Branch: "feature"})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if got := gitOutput(t, f.checkout, "rev-parse", "origin/main"); got != mainTip {
		t.Fatalf("origin/main = %s, want the current main %s", got, mainTip)
	}
	if got := gitOutput(t, f.checkout, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("HEAD = %s, want remote tip %s", got, tip)
	}
	if got := gitOutput(t, f.checkout, "symbolic-ref", "--short", "HEAD"); got != "feature" {
		t.Fatalf("branch = %s, want feature", got)
	}
	assertFile(t, f.checkout, "notes.txt", "my uncommitted notes\n")
	assertFile(t, f.checkout, "scratch.txt", "untracked\n")
	m := res.(map[string]any)
	if m["reused_checkout"] != true || m["previous_head"] != before {
		t.Fatalf("result should report the reuse and previous head: %#v", m)
	}
}

func TestUpdateExistingCheckoutRefusesToDropUnpushedCommits(t *testing.T) {
	f := newReuseFixture(t)
	writeFile(t, f.checkout, "fix.txt", "local fix\n")
	runGit(t, f.checkout, "add", ".")
	runGit(t, f.checkout, "commit", "-qm", "local fix")
	local := gitOutput(t, f.checkout, "rev-parse", "HEAD")
	f.forcePush(t, "feature")

	_, err := f.update(t, GitCloneInput{Branch: "feature"})
	if err == nil || !strings.Contains(err.Error(), "commits not on the remote") {
		t.Fatalf("want a refusal naming unpushed commits, got %v", err)
	}
	if got := gitOutput(t, f.checkout, "rev-parse", "feature"); got != local {
		t.Fatalf("branch moved to %s; the local commit %s must stay", got, local)
	}
}

// A checkout pinned to a commit is detached. A local commit made there must
// survive a later update that names a branch, even though the branch tip
// itself is safe to move.
func TestUpdateExistingCheckoutRefusesToLeaveUnpushedDetachedCommits(t *testing.T) {
	f := newReuseFixture(t)
	runGit(t, f.checkout, "checkout", "-q", "--detach")
	writeFile(t, f.checkout, "fix.txt", "local fix\n")
	runGit(t, f.checkout, "add", ".")
	runGit(t, f.checkout, "commit", "-qm", "local fix on a detached HEAD")
	local := gitOutput(t, f.checkout, "rev-parse", "HEAD")

	_, err := f.update(t, GitCloneInput{Branch: "feature"})
	if err == nil || !strings.Contains(err.Error(), "detached HEAD") {
		t.Fatalf("want a refusal naming the detached HEAD, got %v", err)
	}
	if got := gitOutput(t, f.checkout, "rev-parse", "HEAD"); got != local {
		t.Fatalf("HEAD moved to %s; the local commit %s must stay checked out", got, local)
	}
}

func TestUpdateExistingCheckoutFollowsAForcePushOfWhatItCheckedOut(t *testing.T) {
	f := newReuseFixture(t)
	rewritten := f.forcePush(t, "feature")

	if _, err := f.update(t, GitCloneInput{Branch: "feature"}); err != nil {
		t.Fatalf("a force-pushed branch with no local commits should update: %v", err)
	}
	if got := gitOutput(t, f.checkout, "rev-parse", "HEAD"); got != rewritten {
		t.Fatalf("HEAD = %s, want rewritten tip %s", got, rewritten)
	}
}

func TestUpdateExistingCheckoutPinsAnExactCommit(t *testing.T) {
	f := newReuseFixture(t)
	tip := f.push(t, "feature", "README.md", "pinned\n")

	if _, err := f.update(t, GitCloneInput{Commit: tip, FetchRef: "refs/heads/feature"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if got := gitOutput(t, f.checkout, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("HEAD = %s, want %s", got, tip)
	}
	if got := gitOutput(t, f.checkout, "rev-parse", "feature"); got == tip {
		t.Fatalf("without a branch the checkout should detach and leave feature alone")
	}
	if _, err := f.update(t, GitCloneInput{Commit: tip, FetchRef: "refs/heads/feature", Branch: "review"}); err != nil {
		t.Fatalf("update onto a named branch: %v", err)
	}
	if got := gitOutput(t, f.checkout, "symbolic-ref", "--short", "HEAD"); got != "review" {
		t.Fatalf("branch = %s, want review", got)
	}
}

func TestUpdateExistingCheckoutKeepsConflictingChanges(t *testing.T) {
	f := newReuseFixture(t)
	f.push(t, "feature", "README.md", "theirs\n")
	writeFile(t, f.checkout, "README.md", "mine\n")

	_, err := f.update(t, GitCloneInput{Branch: "feature"})
	if err == nil || !strings.Contains(err.Error(), "local changes, which were kept") {
		t.Fatalf("want a refusal that keeps local changes, got %v", err)
	}
	assertFile(t, f.checkout, "README.md", "mine\n")
}

func TestUpdateExistingCheckoutFastForwardsCurrentBranchWhenNothingIsNamed(t *testing.T) {
	f := newReuseFixture(t)
	tip := f.push(t, "feature", "README.md", "two\n")

	if _, err := f.update(t, GitCloneInput{}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if got := gitOutput(t, f.checkout, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("HEAD = %s, want upstream tip %s", got, tip)
	}
}

// The action refuses an occupied destination before minting any credential,
// and never deletes what it found there.
func TestGitCloneActionRefusesAnOccupiedDestination(t *testing.T) {
	workspace := realPath(t, t.TempDir())
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", workspace)
	dest := filepath.Join(workspace, "app")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dest, "report.md", "hours of work")

	_, err := NewEnvironmentGitCloneAction().Execute(testActionContext{Context: context.Background()}, map[string]any{
		"repo_full_name": "acme/app",
		"dest":           "app",
	})
	if err == nil || !strings.Contains(err.Error(), "choose another dest") {
		t.Fatalf("want a refusal, got %v", err)
	}
	assertFile(t, dest, "report.md", "hours of work")
}

func assertFile(t *testing.T, dir, name, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}

// A conversation following a pull request clones it again into the same
// workspace on each event. The second clone updates the checkout in place,
// keeps the uncommitted work it finds, and refreshes origin/main so a review
// diffs against the current base rather than the one from the first clone.
func TestGitCloneActionUpdatesAReusedPullRequestCheckout(t *testing.T) {
	tmp, base, prHead := newPullRequestOrigin(t)
	workspace := filepath.Join(tmp, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", workspace)
	actx := brokeredGitContext(t, func(int) bool { return true })
	clone := func() {
		t.Helper()
		if _, err := NewEnvironmentGitCloneAction().Execute(actx, map[string]any{
			"repo_full_name": "o/r",
			"dest":           "r",
			"commit":         prHead,
			"fetch_ref":      "refs/pull/7/head",
		}); err != nil {
			t.Fatal(err)
		}
	}
	clone()
	dest := filepath.Join(workspace, "r")
	writeFile(t, dest, "notes.md", "unsaved review notes")

	// main moves on after the first clone.
	work := filepath.Join(tmp, "work")
	writeFile(t, work, "OTHER.md", "landed on main\n")
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-q", "-m", "main moves")
	newBase := gitOutput(t, work, "rev-parse", "HEAD")
	runGit(t, work, "push", "-q", filepath.Join(tmp, "origin", "o", "r.git"), "main")
	if newBase == base {
		t.Fatal("main did not move")
	}

	clone()
	if got := gitOutput(t, dest, "rev-parse", "HEAD"); got != prHead {
		t.Fatalf("HEAD = %s, want the pull request head %s", got, prHead)
	}
	if got := gitOutput(t, dest, "rev-parse", "origin/main"); got != newBase {
		t.Fatalf("origin/main = %s, want the current main %s", got, newBase)
	}
	assertFile(t, dest, "notes.md", "unsaved review notes")
}
