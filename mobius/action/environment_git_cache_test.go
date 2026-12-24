package action

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type cacheFixture struct {
	tmp     string
	remote  string
	cache   string
	baseSHA string
	headSHA string
	nextSHA string
	otherSH string
}

func newCacheFixture(t *testing.T) cacheFixture {
	t.Helper()
	tmp := realPath(t, t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(tmp, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")

	seed := filepath.Join(tmp, "seed")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, seed, "init", "-q", "-b", "main")
	writeFile(t, seed, "old.txt", "historical blob deleted before base\n")
	writeFile(t, seed, "app.go", "package app\nconst V = 1\n")
	writeFile(t, seed, "keep.txt", "unchanged\n")
	runGit(t, seed, "add", ".")
	runGit(t, seed, "commit", "-qm", "initial")

	_ = os.Remove(filepath.Join(seed, "old.txt"))
	runGit(t, seed, "add", "-A")
	runGit(t, seed, "commit", "-qm", "drop old")
	baseSHA := gitOutput(t, seed, "rev-parse", "HEAD")

	// Unrelated branch that must NOT be fetched when extra_refs is supplied.
	runGit(t, seed, "checkout", "-q", "-b", "unrelated-branch")
	writeFile(t, seed, "unrelated.txt", "noise\n")
	runGit(t, seed, "add", ".")
	runGit(t, seed, "commit", "-qm", "unrelated")
	otherSHA := gitOutput(t, seed, "rev-parse", "HEAD")

	// PR branch with two commits.
	runGit(t, seed, "checkout", "-q", "-b", "pr-branch", baseSHA)
	writeFile(t, seed, "app.go", "package app\nconst V = 2\n")
	runGit(t, seed, "add", ".")
	runGit(t, seed, "commit", "-qm", "pr commit 1")
	headSHA := gitOutput(t, seed, "rev-parse", "HEAD")

	writeFile(t, seed, "app.go", "package app\nconst V = 3\n")
	runGit(t, seed, "add", ".")
	runGit(t, seed, "commit", "-qm", "pr commit 2")
	nextSHA := gitOutput(t, seed, "rev-parse", "HEAD")

	remote := filepath.Join(tmp, "remote.git")
	runGit(t, tmp, "clone", "-q", "--bare", seed, remote)
	runGit(t, remote, "config", "uploadpack.allowFilter", "true")
	runGit(t, remote, "config", "uploadpack.allowAnySHA1InWant", "true")

	return cacheFixture{
		tmp:     tmp,
		remote:  remote,
		cache:   filepath.Join(tmp, ".git-cache", "acme", "app.git"),
		baseSHA: baseSHA,
		headSHA: headSHA,
		nextSHA: nextSHA,
		otherSH: otherSHA,
	}
}

func (f cacheFixture) runner(calls *[][]string) gitRemoteRunner {
	return func(dir, stdin string, args []string) (any, error) {
		if calls != nil {
			*calls = append(*calls, append([]string(nil), args...))
		}
		local := append([]string(nil), args...)
		for i, a := range local {
			if a == "origin" {
				local[i] = "file://" + f.remote
			}
		}
		cmd := exec.Command("git", local...)
		cmd.Dir = dir
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		return runCommand(cmd,
			newHeadTailTruncator(1<<20, "stdout", ""),
			newHeadTailTruncator(1<<20, "stderr", ""))
	}
}

func TestPrepareImmutableCheckoutWithCachePartialAndExtraRefs(t *testing.T) {
	f := newCacheFixture(t)
	var calls [][]string
	target1 := filepath.Join(f.tmp, "runs", "run1", "repository")

	_, err := prepareImmutableCheckoutWithCache(
		testActionContext{Context: context.Background()},
		GitCloneInput{
			RepoFullName: "acme/app",
			Commit:       f.headSHA,
			ExtraRefs:    []string{f.baseSHA},
			Partial:      true,
		},
		target1, f.cache, false, f.runner(&calls),
	)
	if err != nil {
		t.Fatalf("cold partial checkout failed: %v", err)
	}

	// Verify no full remote-branch sweep ran.
	for _, c := range calls {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "+refs/heads/*") {
			t.Fatalf("expected extra_refs to skip all-branches fetch, saw: %s", joined)
		}
	}

	// Unrelated branch commit should not even exist in the cache.
	if _, err := gitTrimmedOutputNoLazy(context.Background(), f.cache, "cat-file", "-e", f.otherSH); err == nil {
		t.Fatalf("unrelated branch commit %s should not have been fetched", f.otherSH)
	}

	// Checkout, merge-base, and diff against baseSHA must work 100% offline.
	mb, err := gitTrimmedOutputNoLazy(context.Background(), target1, "merge-base", f.baseSHA, f.headSHA)
	if err != nil || mb != f.baseSHA {
		t.Fatalf("offline merge-base = (%q, %v), want %q", mb, err, f.baseSHA)
	}
	diff, err := gitOutputNoLazy(context.Background(), target1, "diff", f.baseSHA, f.headSHA)
	if err != nil || !strings.Contains(diff, "-const V = 1") || !strings.Contains(diff, "+const V = 2") {
		t.Fatalf("offline diff failed: err=%v diff=%q", err, diff)
	}

	// Second run on the same Sprite (warm cache) into a separate run directory.
	target2 := filepath.Join(f.tmp, "runs", "run2", "repository")
	_, err = prepareImmutableCheckoutWithCache(
		testActionContext{Context: context.Background()},
		GitCloneInput{
			RepoFullName: "acme/app",
			Commit:       f.nextSHA,
			ExtraRefs:    []string{f.baseSHA, f.headSHA},
			Partial:      true,
		},
		target2, f.cache, false, f.runner(nil),
	)
	if err != nil {
		t.Fatalf("warm second checkout failed: %v", err)
	}
	// Both run directories remain isolated at their own commits.
	if got := gitOutput(t, target1, "rev-parse", "HEAD"); got != f.headSHA {
		t.Fatalf("run1 HEAD = %s, want %s", got, f.headSHA)
	}
	if got := gitOutput(t, target2, "rev-parse", "HEAD"); got != f.nextSHA {
		t.Fatalf("run2 HEAD = %s, want %s", got, f.nextSHA)
	}
	incDiff, err := gitOutputNoLazy(context.Background(), target2, "diff", f.headSHA, f.nextSHA)
	if err != nil || !strings.Contains(incDiff, "-const V = 2") || !strings.Contains(incDiff, "+const V = 3") {
		t.Fatalf("incremental offline diff failed: err=%v diff=%q", err, incDiff)
	}
}

func TestPrepareImmutableCheckoutWithCacheFallsBackWhenExtraRefMissing(t *testing.T) {
	f := newCacheFixture(t)
	target := filepath.Join(f.tmp, "runs", "run-forcepush", "repository")
	missingSHA := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	_, err := prepareImmutableCheckoutWithCache(
		testActionContext{Context: context.Background()},
		GitCloneInput{
			RepoFullName: "acme/app",
			Commit:       f.headSHA,
			ExtraRefs:    []string{f.baseSHA, missingSHA},
			Partial:      true,
		},
		target, f.cache, false, f.runner(nil),
	)
	if err != nil {
		t.Fatalf("checkout with dropped extra ref should fall back cleanly, got: %v", err)
	}
	if got := gitOutput(t, target, "rev-parse", "HEAD"); got != f.headSHA {
		t.Fatalf("HEAD = %s, want %s", got, f.headSHA)
	}
	// Base SHA should still have been fetched individually.
	if mb, err := gitTrimmedOutputNoLazy(context.Background(), target, "merge-base", f.baseSHA, f.headSHA); err != nil || mb != f.baseSHA {
		t.Fatalf("merge-base after fallback = (%q, %v), want %q", mb, err, f.baseSHA)
	}
}

func TestPrepareImmutableCheckoutWithCacheConcurrentRuns(t *testing.T) {
	f := newCacheFixture(t)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i, sha := range []string{f.headSHA, f.nextSHA} {
		wg.Add(1)
		go func(idx int, commit string) {
			defer wg.Done()
			target := filepath.Join(f.tmp, "runs", "concurrent-"+string(rune('a'+idx)), "repository")
			_, err := prepareImmutableCheckoutWithCache(
				testActionContext{Context: context.Background()},
				GitCloneInput{
					RepoFullName: "acme/app",
					Commit:       commit,
					ExtraRefs:    []string{f.baseSHA},
					Partial:      true,
				},
				target, f.cache, false, f.runner(nil),
			)
			if err != nil {
				errs <- err
				return
			}
			got, err := gitTrimmedOutputNoLazy(context.Background(), target, "rev-parse", "HEAD")
			if err != nil {
				errs <- err
				return
			}
			if got != commit {
				errs <- os.ErrInvalid
			}
		}(i, sha)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent checkout error: %v", err)
	}
}

func TestValidateGitCloneInputRejectsOptionExtraRefs(t *testing.T) {
	for _, bad := range []string{"--upload-pack=evil", "refs/pull/1/head:refs/heads/main", "+refs/heads/main"} {
		err := validateGitCloneInput(GitCloneInput{
			RepoFullName: "acme/app",
			Commit:       "abc123",
			ExtraRefs:    []string{bad},
		})
		if err == nil {
			t.Fatalf("expected extra_refs %q to be rejected", bad)
		}
	}
}

func TestPrepareImmutableCheckoutFetchRefFallbackPreservesFetchHead(t *testing.T) {
	f := newCacheFixture(t)
	target := filepath.Join(f.tmp, "runs", "run-fetchref", "repository")
	missingSHA := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	_, err := prepareImmutableCheckoutWithCache(
		testActionContext{Context: context.Background()},
		GitCloneInput{
			RepoFullName: "acme/app",
			FetchRef:     "refs/heads/pr-branch",
			ExtraRefs:    []string{f.baseSHA, missingSHA},
			Partial:      true,
		},
		target, f.cache, false, f.runner(nil),
	)
	if err != nil {
		t.Fatalf("fetch_ref fallback failed: %v", err)
	}
	// HEAD must land on pr-branch tip (nextSHA), NOT baseSHA.
	if got := gitOutput(t, target, "rev-parse", "HEAD"); got != f.nextSHA {
		t.Fatalf("HEAD = %s, want pr-branch tip %s (FETCH_HEAD must not be overwritten by extras)", got, f.nextSHA)
	}
}

func TestEnsureBareGitCacheRepairsMissingOrigin(t *testing.T) {
	tmp := realPath(t, t.TempDir())
	cacheDir := filepath.Join(tmp, "broken.git")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, cacheDir, "init", "--bare", "-q")
	if err := ensureBareGitCache(context.Background(), cacheDir, "https://github.com/acme/app.git", true); err != nil {
		t.Fatalf("ensureBareGitCache should repair missing origin: %v", err)
	}
	got := gitOutput(t, cacheDir, "config", "--get", "remote.origin.url")
	if got != "https://github.com/acme/app.git" {
		t.Fatalf("remote.origin.url = %q, want https://github.com/acme/app.git", got)
	}
}

func TestGitObjectCacheDirSeparatesPartialAndFull(t *testing.T) {
	t.Setenv("MOBIUS_RUNTIME_WORKSPACE", t.TempDir())
	partialDir := gitObjectCacheDir("acme/app", true)
	fullDir := gitObjectCacheDir("acme/app", false)
	if partialDir == "" || fullDir == "" || partialDir == fullDir {
		t.Fatalf("expected distinct cache dirs for partial (%q) vs full (%q)", partialDir, fullDir)
	}
}

func TestUpdateExistingCheckoutFallbackWhenExtraRefMissing(t *testing.T) {
	f := newReuseFixture(t)
	newHead := f.push(t, "feature", "README.md", "updated\n")
	missingSHA := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	_, err := f.update(t, GitCloneInput{
		Commit:    newHead,
		ExtraRefs: []string{missingSHA},
	})
	if err != nil {
		t.Fatalf("updateExistingCheckout should fall back when extra ref is missing: %v", err)
	}
	if got := gitOutput(t, f.checkout, "rev-parse", "HEAD"); got != newHead {
		t.Fatalf("HEAD = %s, want %s", got, newHead)
	}
}

func TestPrepareImmutableCheckoutClearsStaleGitLockFiles(t *testing.T) {
	f := newCacheFixture(t)
	if err := ensureBareGitCache(context.Background(), f.cache, "https://github.com/acme/app.git", true); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	// Simulate a git process killed mid-fetch leaving behind ref lock files.
	writeFile(t, f.cache, "FETCH_HEAD.lock", "")
	writeFile(t, f.cache, "config.lock", "")
	writeFile(t, filepath.Join(f.cache, "refs", "heads"), "main.lock", "")

	target := filepath.Join(f.tmp, "runs", "run-after-kill", "repository")
	_, err := prepareImmutableCheckoutWithCache(
		testActionContext{Context: context.Background()},
		GitCloneInput{
			RepoFullName: "acme/app",
			Commit:       f.headSHA,
			ExtraRefs:    []string{f.baseSHA},
			Partial:      true,
		},
		target, f.cache, false, f.runner(nil),
	)
	if err != nil {
		t.Fatalf("checkout should recover from stale cache lock files: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(f.cache, "FETCH_HEAD.lock")); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale FETCH_HEAD.lock to be removed, stat err = %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(f.cache, "refs", "heads", "main.lock")); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale refs/heads/main.lock to be removed, stat err = %v", statErr)
	}
}
