package action

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/deepnoodle-ai/mobius/mobius"
)

// A workspace can outlive one clone: a conversation that follows a pull request
// keeps its environment across events, so a second environment.git.clone often
// lands on the first one's checkout. These helpers let the clone update that
// checkout in place, and refuse a destination that holds anything else, so the
// action never deletes work it did not create.

// checkoutHeadConfigKey records the commit this action last checked out, so a
// later update can tell commits it put there from commits made since.
const checkoutHeadConfigKey = "mobius.checkouthead"

type cloneTargetState int

const (
	// cloneTargetAbsent: nothing exists at the destination.
	cloneTargetAbsent cloneTargetState = iota
	// cloneTargetEmpty: an empty directory exists; clone into it, keep it.
	cloneTargetEmpty
	// cloneTargetSameRepo: a checkout of the requested repository is there.
	cloneTargetSameRepo
)

// inspectCloneTarget classifies the destination. Anything other than nothing,
// an empty directory, or a checkout of the same repository is an error: a
// clone must not overwrite or delete it.
func inspectCloneTarget(ctx context.Context, target, repoFullName string) (cloneTargetState, error) {
	info, err := os.Stat(target)
	if os.IsNotExist(err) {
		return cloneTargetAbsent, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 0, fmt.Errorf("clone destination %s exists and is not a directory; choose another dest", target)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return 0, err
	}
	if len(entries) == 0 {
		return cloneTargetEmpty, nil
	}
	if !isCheckoutRoot(ctx, target) {
		return 0, fmt.Errorf("clone destination %s already has files and is not a git checkout; choose another dest", target)
	}
	want := normalizeRepoFullName(repoFullName)
	got := normalizeRepoFullName(repoFullNameFromOrigin(target))
	if got == "" || got != want {
		holder := got
		if holder == "" {
			holder = "a repository without a GitHub origin"
		}
		return 0, fmt.Errorf("clone destination %s already holds %s, not %s; choose another dest", target, holder, repoFullName)
	}
	return cloneTargetSameRepo, nil
}

// isCheckoutRoot reports whether dir is the top of a git work tree, not merely
// a directory inside one.
func isCheckoutRoot(ctx context.Context, dir string) bool {
	top, err := gitTrimmedOutput(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil || top == "" {
		return false
	}
	return sameDir(top, dir)
}

func sameDir(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

func normalizeRepoFullName(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), ".git"))
}

// resetCloneTarget clears a failed attempt's output. A directory that existed
// before the call (empty, or inspection would have refused it) keeps its own
// inode and loses only what the attempt wrote into it.
func resetCloneTarget(target string, preexisting bool) error {
	if !preexisting {
		return os.RemoveAll(target)
	}
	entries, err := os.ReadDir(target)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(target, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// updateExistingCheckout brings a checkout of the requested repository to the
// requested state without deleting it. fetch runs one remote git command in
// the checkout with fresh credentials; it is injected for tests.
//
//   - commit or fetch_ref: fetch it and check out that exact commit, on branch
//     when one is named, detached otherwise.
//   - branch: fetch it and check it out at the remote's tip.
//   - neither: fetch, then fast-forward the current branch to its upstream.
//
// Uncommitted changes ride along when git can carry them; when it cannot, the
// checkout fails and leaves them in place. Moving a branch or a detached HEAD
// off commits that exist nowhere else fails too, naming the commit.
func updateExistingCheckout(ctx mobius.Context, in GitCloneInput, target string, fetch func(args []string) (any, error)) (any, error) {
	branch := strings.TrimSpace(in.Branch)
	commit := strings.TrimSpace(in.Commit)
	fetchRef := strings.TrimSpace(in.FetchRef)
	previousHead, _ := gitHeadSHA(ctx, target)

	hasExplicitExtras := len(cleanExtraRefs("", in.ExtraRefs)) > 0
	var extras []string
	var result any
	var err error
	switch {
	case commit != "" || fetchRef != "":
		if fetchRef == "" {
			fetchRef = commit
		}
		extras = cleanExtraRefs(fetchRef, in.ExtraRefs)
		if in.Partial {
			// Ensure promisor config exists before running a blobless fetch on
			// a checkout that was originally created non-partial.
			_ = setLocalGitConfig(ctx, target, "remote.origin.promisor", "true")
			_ = setLocalGitConfig(ctx, target, "remote.origin.partialclonefilter", "blob:none")
		}
		remote := func(_ string, stdin string, a []string) (any, error) {
			if stdin != "" {
				return runGitWithCredentialStdin(ctx, in.RepoFullName, "fetch", target, stdin, a)
			}
			return fetch(a)
		}
		result, err = fetchImmutableIntoRepo(ctx, in, target, fetchRef, extras, remote)
	case branch != "":
		args := []string{"fetch"}
		if in.Partial {
			args = append(args, "--filter=blob:none")
		}
		if in.Depth > 0 {
			args = append(args, "--depth", fmt.Sprint(in.Depth))
		}
		// An explicit refspec updates origin/<branch> even in a single-branch
		// clone, whose default refspec names only the branch it was cloned at.
		args = append(args, "--", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
		result, err = retryGitAttempts(ctx, in.RepoFullName, nil, func() (any, error) { return fetch(args) })
	default:
		args := []string{"fetch"}
		if in.Partial {
			args = append(args, "--filter=blob:none")
		}
		if in.Depth > 0 {
			args = append(args, "--depth", fmt.Sprint(in.Depth))
		}
		args = append(args, "--", "origin")
		result, err = retryGitAttempts(ctx, in.RepoFullName, nil, func() (any, error) { return fetch(args) })
	}
	if err != nil {
		return result, err
	}

	var want string
	switch {
	case commit != "" || fetchRef != "":
		want = commit
		if want == "" {
			want = "FETCH_HEAD"
		}
	case branch != "":
		want = "refs/remotes/origin/" + branch
	default:
		if _, err := gitTrimmedOutput(ctx, target, "rev-parse", "--abbrev-ref", "@{upstream}"); err != nil {
			// Detached, or a branch without an upstream: the fetch is the update.
			return reusedCheckoutResult(result, previousHead), nil
		}
		res, err := runLocalGit(ctx, target, "merge", "--ff-only", "@{upstream}")
		if err != nil {
			return res, err
		}
		if code, _ := gitResultExitCode(res); code != 0 {
			return res, fmt.Errorf("update %s: the current branch has diverged from its upstream; the checkout was left as it was: %s", target, lastLine(gitResultStderr(res)))
		}
		return reusedCheckoutResult(result, previousHead), nil
	}
	wantSHA, err := gitTrimmedOutput(ctx, target, "rev-parse", "--verify", want+"^{commit}")
	if err != nil {
		return result, fmt.Errorf("update %s: %s is not a commit after fetching", target, want)
	}

	// The commits at risk are the tip of the branch being reset and a detached
	// HEAD that is about to be left. Both can apply at once: a checkout pinned
	// to a pull request commit is detached, and a later update may name a
	// branch.
	type atRisk struct{ label, sha string }
	var risks []atRisk
	if branch != "" {
		if tip, _ := gitTrimmedOutput(ctx, target, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); tip != "" {
			risks = append(risks, atRisk{"branch " + branch, tip})
		}
	}
	if _, err := gitCurrentBranch(ctx, target); err != nil && previousHead != "" {
		risks = append(risks, atRisk{"detached HEAD", previousHead})
	}
	for _, r := range risks {
		if !commitIsSafeToLeave(ctx, target, r.sha, wantSHA) {
			return result, fmt.Errorf("update %s: %s is at %s, which has commits not on the remote; push them or use another dest before checking out %s", target, r.label, shortSHA(r.sha), shortSHA(wantSHA))
		}
	}

	if in.Partial && (commit != "" || fetchRef != "") {
		prefetchPartialBlobs(ctx, target, wantSHA, extras, func(_ string, stdin string, a []string) (any, error) {
			if stdin != "" {
				return runGitWithCredentialStdin(ctx, in.RepoFullName, "fetch", target, stdin, a)
			}
			return fetch(a)
		})
	}
	coArgs := []string{"checkout", "--detach", wantSHA}
	if branch != "" {
		coArgs = []string{"checkout", "-B", branch, wantSHA}
	}
	res, err := runLocalGit(ctx, target, coArgs...)
	if err != nil {
		return res, err
	}
	if code, _ := gitResultExitCode(res); code != 0 {
		return res, fmt.Errorf("update %s: could not check out %s over local changes, which were kept; commit or discard them, or use another dest: %s", target, shortSHA(wantSHA), lastLine(gitResultStderr(res)))
	}
	if !hasExplicitExtras {
		refreshRemoteBranches(ctx, in, target, fetch)
	}
	return reusedCheckoutResult(result, previousHead), nil
}

// refreshRemoteBranches updates every remote-tracking branch after a named
// commit, ref, or branch was fetched on its own. Without it a reused
// checkout keeps the origin/main it was first cloned with, and a pull request
// diff against it is stale. Best effort, like fetchRemoteBranches: the
// checkout is already where it was asked to be.
func refreshRemoteBranches(ctx mobius.Context, in GitCloneInput, target string, fetch func(args []string) (any, error)) {
	args := []string{"fetch"}
	if in.Depth > 0 {
		args = append(args, "--depth", fmt.Sprint(in.Depth))
	}
	args = append(args, "--", "origin")
	result, err := fetch(args)
	if code, ok := gitResultExitCode(result); err == nil && ok && code == 0 {
		return
	}
	if lg := ctx.Logger(); lg != nil {
		lg.Warn("git clone: refreshing remote branches of a reused checkout failed",
			"repo_full_name", in.RepoFullName,
			"path", target,
			"stderr", lastNonEmptyLines(gitResultStderr(result), 3),
			"error", err)
	}
}

// commitIsSafeToLeave reports whether moving off sha loses nothing: the target
// contains it, a remote-tracking ref contains it, or it is (an ancestor of)
// what this action last checked out, such as a pull request head that has
// since been force-pushed.
func commitIsSafeToLeave(ctx context.Context, dir, sha, target string) bool {
	if sha == target || gitIsAncestor(ctx, dir, sha, target) {
		return true
	}
	if recorded, err := gitTrimmedOutput(ctx, dir, "config", "--get", checkoutHeadConfigKey); err == nil && recorded != "" {
		if recorded == sha || gitIsAncestor(ctx, dir, sha, recorded) {
			return true
		}
	}
	remotes, err := gitTrimmedOutput(ctx, dir, "for-each-ref", "--contains", sha, "--count=1", "--format=%(refname)", "refs/remotes/")
	return err == nil && remotes != ""
}

// recordCheckoutHead notes the commit this action left checked out. Best
// effort: without it a later update is only more cautious.
func recordCheckoutHead(ctx context.Context, dir string) {
	if head, err := gitHeadSHA(ctx, dir); err == nil && head != "" {
		_, _ = runLocalGit(ctx, dir, "config", checkoutHeadConfigKey, head)
	}
}

func reusedCheckoutResult(fetchResult any, previousHead string) map[string]any {
	out, _ := fetchResult.(map[string]any)
	if out == nil {
		out = map[string]any{}
	}
	out["exit_code"] = 0
	out["reused_checkout"] = true
	if previousHead != "" {
		out["previous_head"] = previousHead
	}
	return out
}

func gitIsAncestor(ctx context.Context, dir, ancestor, descendant string) bool {
	cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", ancestor, descendant)
	cmd.Dir = dir
	return cmd.Run() == nil
}

func gitTrimmedOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
