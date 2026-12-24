package action

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/deepnoodle-ai/mobius/mobius"
)

// gitRemoteRunner executes a remote git command (fetch/clone) in dir with
// optional stdin. Production callers use runGitWithCredentialStdin; tests
// inject a local bare remote.
type gitRemoteRunner func(dir, stdin string, args []string) (any, error)

// gitObjectCacheDir returns the workspace-local bare object cache path for
// repoFullName (validated owner/repo) and mode (partial vs full), or "" if the
// workspace root is unavailable. Keeping partial and full caches separate
// ensures a partial run never leaves missing blobs for a non-partial run.
func gitObjectCacheDir(repoFullName string, partial bool) string {
	root := workspaceRootAbs()
	if root == "" {
		return ""
	}
	norm := normalizeRepoFullName(repoFullName)
	owner, repo, ok := strings.Cut(norm, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return ""
	}
	mode := "full"
	if partial {
		mode = "partial"
	}
	return filepath.Join(root, ".git-cache", mode, owner, repo+".git")
}

// cleanExtraRefs returns deduplicated, trimmed, non-empty extra refs, excluding
// primary so git fetch never lists the same ref twice.
func cleanExtraRefs(primary string, extras []string) []string {
	seen := map[string]struct{}{}
	if p := strings.TrimSpace(primary); p != "" {
		seen[p] = struct{}{}
	}
	var out []string
	for _, raw := range extras {
		r := strings.TrimSpace(raw)
		if r == "" {
			continue
		}
		if _, dup := seen[r]; dup {
			continue
		}
		seen[r] = struct{}{}
		out = append(out, r)
	}
	return out
}

func validateExtraRef(ref string) error {
	if err := refuseGitOption("extra_refs", ref); err != nil {
		return err
	}
	r := strings.TrimSpace(ref)
	if r == "" {
		return nil
	}
	if strings.Contains(r, ":") || strings.HasPrefix(r, "+") {
		return fmt.Errorf("invalid extra_refs entry %q: must be a commit or ref name, not a refspec", r)
	}
	return nil
}

func setLocalGitConfig(ctx context.Context, dir, key, value string) error {
	res, err := runLocalGit(ctx, dir, "config", key, value)
	if err != nil {
		return err
	}
	if code, ok := gitResultExitCode(res); !ok || code != 0 {
		return fmt.Errorf("git config %s failed: %s", key, lastNonEmptyLines(gitResultStderr(res), 2))
	}
	return nil
}

// ensureBareGitCache initializes the shared bare object cache if absent and
// ensures its origin remote and partial-clone settings are intact (including
// recovering if a prior init was interrupted before adding origin).
func ensureBareGitCache(ctx context.Context, cacheDir, remoteURL string, partial bool) error {
	headPath := filepath.Join(cacheDir, "HEAD")
	if _, err := os.Stat(headPath); os.IsNotExist(err) {
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			return fmt.Errorf("create git cache dir: %w", err)
		}
		if res, err := runLocalGit(ctx, cacheDir, "init", "--bare", "-q"); err != nil {
			return err
		} else if code, _ := gitResultExitCode(res); code != 0 {
			return fmt.Errorf("git init --bare cache failed: %s", lastNonEmptyLines(gitResultStderr(res), 2))
		}
	} else if err != nil {
		return err
	}

	if existing, err := gitTrimmedOutputNoLazy(ctx, cacheDir, "config", "--get", "remote.origin.url"); err != nil || existing == "" {
		if res, err := runLocalGit(ctx, cacheDir, "remote", "add", "origin", remoteURL); err != nil {
			return err
		} else if code, _ := gitResultExitCode(res); code != 0 {
			return fmt.Errorf("git remote add origin on cache failed: %s", lastNonEmptyLines(gitResultStderr(res), 2))
		}
	} else if existing != remoteURL {
		if res, err := runLocalGit(ctx, cacheDir, "remote", "set-url", "origin", remoteURL); err != nil {
			return err
		} else if code, _ := gitResultExitCode(res); code != 0 {
			return fmt.Errorf("git remote set-url origin on cache failed: %s", lastNonEmptyLines(gitResultStderr(res), 2))
		}
	}

	if partial {
		if err := setLocalGitConfig(ctx, cacheDir, "remote.origin.promisor", "true"); err != nil {
			return err
		}
		if err := setLocalGitConfig(ctx, cacheDir, "remote.origin.partialclonefilter", "blob:none"); err != nil {
			return err
		}
	}
	return nil
}

// removeStaleGitCacheLocks deletes git lock files that a git process killed
// mid-write (timeout or cancellation) left behind inside the bare cache. Must
// be called only while holding lockGitCache so no other run is mutating the
// cache concurrently.
func removeStaleGitCacheLocks(cacheDir string) {
	for _, name := range []string{"FETCH_HEAD.lock", "packed-refs.lock", "shallow.lock", "HEAD.lock", "config.lock"} {
		_ = os.Remove(filepath.Join(cacheDir, name))
	}
	_ = filepath.WalkDir(filepath.Join(cacheDir, "refs"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".lock") {
			_ = os.Remove(path)
		}
		return nil
	})
}

// prepareImmutableCheckoutWithCache materializes an immutable checkout at
// target using a workspace-local bare object cache when available.
//
// Shallow checkouts (Depth > 0) are not routed through the shared cache so a
// shallow boundary from one run never truncates history for a full-depth run.
// When ExtraRefs is non-empty, only [fetchTarget, ...ExtraRefs] are fetched
// (skipping the full `git fetch origin` of all remote branches). When Partial
// is true, commits and trees are fetched with --filter=blob:none and the blobs
// for the checked-out commit and diffs against ExtraRefs are prefetched into
// the cache in a single batch so subsequent local git operations need no
// network access.
func prepareImmutableCheckoutWithCache(
	ctx mobius.Context,
	in GitCloneInput,
	target, cacheDir string,
	preexisting bool,
	remote gitRemoteRunner,
) (any, error) {
	remoteURL := gitHubRemoteURL(in.RepoFullName)
	fetchTarget := strings.TrimSpace(in.FetchRef)
	if fetchTarget == "" {
		fetchTarget = strings.TrimSpace(in.Commit)
	}
	hasExplicitExtras := len(cleanExtraRefs("", in.ExtraRefs)) > 0
	extras := cleanExtraRefs(fetchTarget, in.ExtraRefs)

	// Step 1: Populate or incrementally update the shared bare object cache
	// under its per-repo lock, then release the lock before writing the working
	// tree so concurrent runs on the same repository check out in parallel.
	unlock, err := lockGitCache(ctx, cacheDir)
	if err != nil {
		return nil, err
	}

	var fetchResult any
	var resolvedSHA string
	var fetchedBranches bool
	func() {
		defer unlock()
		removeStaleGitCacheLocks(cacheDir)
		if err = ensureBareGitCache(ctx, cacheDir, remoteURL, in.Partial); err != nil {
			return
		}
		fetchResult, err = fetchImmutableIntoRepo(ctx, in, cacheDir, fetchTarget, extras, remote)
		if err != nil {
			return
		}
		want := strings.TrimSpace(in.Commit)
		if want == "" {
			want = "FETCH_HEAD"
		}
		resolvedSHA, err = gitTrimmedOutputNoLazy(ctx, cacheDir, "rev-parse", "--verify", want+"^{commit}")
		if err != nil {
			err = fmt.Errorf("git clone %s: %s is not a commit after fetching: %w", in.RepoFullName, want, err)
			return
		}
		if in.Partial {
			prefetchPartialBlobs(ctx, cacheDir, resolvedSHA, extras, remote)
		}
		// Legacy callers that did not name explicit extra_refs still expect
		// remote-tracking branches (origin/main, etc.) so three-dot diffs work.
		if !hasExplicitExtras {
			args := []string{"fetch", "--prune"}
			if in.Partial {
				args = append(args, "--filter=blob:none")
			}
			args = append(args, "--", "origin", "+refs/heads/*:refs/remotes/origin/*")
			if res, ferr := remote(cacheDir, "", args); ferr == nil {
				if code, ok := gitResultExitCode(res); ok && code == 0 {
					fetchedBranches = true
				}
			}
		}
	}()
	if err != nil {
		return fetchResult, err
	}

	// Step 2: Materialize target as an isolated working tree backed by the
	// shared cache's objects via alternates.
	if err := resetCloneTarget(target, preexisting); err != nil {
		return fetchResult, err
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return fetchResult, err
	}
	if res, err := runLocalGit(ctx, target, "init", "-q"); err != nil {
		return res, err
	} else if code, _ := gitResultExitCode(res); code != 0 {
		return res, cloneFailedError(in.RepoFullName, code, gitResultStderr(res))
	}
	if res, err := runLocalGit(ctx, target, "remote", "add", "origin", remoteURL); err != nil {
		return res, err
	} else if code, _ := gitResultExitCode(res); code != 0 {
		return res, cloneFailedError(in.RepoFullName, code, gitResultStderr(res))
	}
	altPath := filepath.Join(target, ".git", "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(altPath), 0o755); err != nil {
		return fetchResult, err
	}
	if err := os.WriteFile(altPath, []byte(filepath.Join(cacheDir, "objects")+"\n"), 0o644); err != nil {
		return fetchResult, err
	}
	if in.Partial {
		if err := setLocalGitConfig(ctx, target, "remote.origin.promisor", "true"); err != nil {
			return fetchResult, err
		}
		if err := setLocalGitConfig(ctx, target, "remote.origin.partialclonefilter", "blob:none"); err != nil {
			return fetchResult, err
		}
	}
	if fetchedBranches {
		// Copy remote-tracking refs locally from the bare cache (no network).
		_, _ = runLocalGit(ctx, target, "fetch", "--no-tags", "--", cacheDir, "+refs/remotes/origin/*:refs/remotes/origin/*")
	}

	coArgs := []string{"checkout", "--detach", resolvedSHA}
	if b := strings.TrimSpace(in.Branch); b != "" {
		coArgs = []string{"checkout", "-B", b, resolvedSHA}
	}
	var coRes any
	if in.Partial {
		// Most or all blobs are already in the cache from prefetchPartialBlobs;
		// run checkout with credentials anyway so any missed blob still fetches.
		coRes, err = remote(target, "", coArgs)
	} else {
		coRes, err = runLocalGit(ctx, target, coArgs...)
	}
	if err != nil {
		return coRes, err
	}
	if code, ok := gitResultExitCode(coRes); !ok || code != 0 {
		return coRes, cloneFailedError(in.RepoFullName, code, gitResultStderr(coRes))
	}
	return fetchResult, nil
}

// fetchImmutableIntoRepo fetches fetchTarget and any extras into dir. When
// extras are present and the combined fetch fails with a permanent ref error
// (for example a force-pushed previous_head_sha that GitHub dropped), it falls
// back to fetching the required fetchTarget alone and then each extra ref
// best-effort with --no-write-fetch-head so FETCH_HEAD always points to
// fetchTarget.
func fetchImmutableIntoRepo(
	ctx mobius.Context,
	in GitCloneInput,
	dir, fetchTarget string,
	extras []string,
	remote gitRemoteRunner,
) (any, error) {
	buildArgs := func(noWriteFetchHead bool, refs ...string) []string {
		args := []string{"fetch", "--no-tags"}
		if noWriteFetchHead {
			args = append(args, "--no-write-fetch-head")
		}
		if in.Partial {
			args = append(args, "--filter=blob:none")
		}
		if in.Depth > 0 {
			args = append(args, "--depth", fmt.Sprint(in.Depth))
		}
		args = append(args, "--", "origin")
		args = append(args, refs...)
		return args
	}

	allRefs := append([]string{fetchTarget}, extras...)
	res, err := retryGitAttempts(ctx, in.RepoFullName, nil, func() (any, error) {
		return remote(dir, "", buildArgs(false, allRefs...))
	})
	if err == nil || len(extras) == 0 || !isPermanentRefError(gitResultStderr(res)) {
		return res, err
	}

	// Fallback: fetch required primary target (writing FETCH_HEAD), then each
	// extra best-effort without overwriting FETCH_HEAD.
	res, err = retryGitAttempts(ctx, in.RepoFullName, nil, func() (any, error) {
		return remote(dir, "", buildArgs(false, fetchTarget))
	})
	if err != nil {
		return res, err
	}
	for _, extra := range extras {
		_, _ = remote(dir, "", buildArgs(true, extra))
	}
	return res, nil
}

// prefetchPartialBlobs finds every missing blob needed to check out headSHA and
// diff it against any locally present extra refs, then fetches them into
// cacheDir in a single batched `git fetch --stdin` while credentials are live.
func prefetchPartialBlobs(ctx mobius.Context, cacheDir, headSHA string, extras []string, remote gitRemoteRunner) {
	needed := map[string]struct{}{}
	if out, err := gitOutputNoLazy(ctx, cacheDir, "ls-tree", "-r", "--full-tree", headSHA); err == nil {
		for _, line := range strings.Split(out, "\n") {
			// Format: "<mode> <type> <object>\t<path>"
			meta, _, ok := strings.Cut(line, "\t")
			if !ok {
				continue
			}
			fields := strings.Fields(meta)
			if len(fields) >= 3 && fields[1] == "blob" {
				needed[fields[2]] = struct{}{}
			}
		}
	}
	for _, extra := range extras {
		extraSHA, err := gitTrimmedOutputNoLazy(ctx, cacheDir, "rev-parse", "--verify", "--quiet", extra+"^{commit}")
		if err != nil || extraSHA == "" || extraSHA == headSHA {
			continue
		}
		// Compute diff against merge-base when available (matching PR review
		// diffs), falling back to direct diff against extraSHA.
		base := extraSHA
		if mb, err := gitTrimmedOutputNoLazy(ctx, cacheDir, "merge-base", extraSHA, headSHA); err == nil && mb != "" {
			base = mb
		}
		out, err := gitOutputNoLazy(ctx, cacheDir, "diff-tree", "-r", "--no-commit-id", base, headSHA)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			// Format: ":<oldmode> <newmode> <oldsha> <newsha> <status>\t<path>"
			meta, _, ok := strings.Cut(line, "\t")
			if !ok {
				continue
			}
			fields := strings.Fields(strings.TrimPrefix(meta, ":"))
			if len(fields) < 4 {
				continue
			}
			// Skip submodules (mode 160000) and zero SHAs.
			if fields[0] != "160000" && !isZeroGitSHA(fields[2]) {
				needed[fields[2]] = struct{}{}
			}
			if fields[1] != "160000" && !isZeroGitSHA(fields[3]) {
				needed[fields[3]] = struct{}{}
			}
		}
	}
	if len(needed) == 0 {
		return
	}
	oids := make([]string, 0, len(needed))
	for oid := range needed {
		oids = append(oids, oid)
	}
	sort.Strings(oids)

	missing := filterMissingGitObjects(ctx, cacheDir, oids)
	if len(missing) == 0 {
		return
	}
	// Batch fetch in chunks so very large trees never hit a single huge request.
	const chunkSize = 5000
	for start := 0; start < len(missing); start += chunkSize {
		end := min(start+chunkSize, len(missing))
		stdin := strings.Join(missing[start:end], "\n") + "\n"
		_, _ = remote(cacheDir, stdin, []string{"fetch", "--no-tags", "--no-write-fetch-head", "--stdin", "origin"})
	}
}

func isZeroGitSHA(sha string) bool {
	if sha == "" {
		return true
	}
	for i := 0; i < len(sha); i++ {
		if sha[i] != '0' {
			return false
		}
	}
	return true
}

func filterMissingGitObjects(ctx context.Context, dir string, oids []string) []string {
	cmd := exec.CommandContext(ctx, "git", "cat-file", "--batch-check=%(objectname) %(objecttype)")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
	cmd.Stdin = strings.NewReader(strings.Join(oids, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		return oids
	}
	var missing []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasSuffix(line, " missing") {
			if oid, _, ok := strings.Cut(line, " "); ok && oid != "" {
				missing = append(missing, oid)
			}
		}
	}
	return missing
}

func gitOutputNoLazy(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
	out, err := cmd.Output()
	return string(out), err
}

func gitTrimmedOutputNoLazy(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitOutputNoLazy(ctx, dir, args...)
	return strings.TrimSpace(out), err
}
