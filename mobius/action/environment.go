package action

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/deepnoodle-ai/mobius/mobius"
)

const defaultCommandTimeout = 5 * time.Minute

// A git clone that exits non-zero produced an EMPTY workspace, so the synthetic
// prepare_repository step must fail (and halt the run) rather than complete with
// the exit code buried in its output — otherwise later steps run against nothing
// and fail confusingly. The dominant transient failure is a freshly minted
// repo-scoped GitHub App token that briefly 404s ("remote: Repository not found")
// before it propagates on GitHub's side; a couple of quick re-mints clear it. The
// attempt bound keeps a genuinely inaccessible repo failing fast.
const gitCloneMaxAttempts = 3

// gitCloneRetryDelay is a package var (not a const) so tests can shrink it; it is
// read at call time. See the note above on the retry rationale.
var gitCloneRetryDelay = 2 * time.Second

// approxBytesPerToken converts a token budget into the byte limit the truncators
// enforce. Roughly 4 bytes per token is the common rule of thumb; this is only a
// coarse sizing approximation, so exact tokenizer variation across models and
// content does not matter here.
const approxBytesPerToken = 4

// Output caps are sized in tokens because context, not disk, is the scarce
// resource: the models we target have a 200k-token (often smaller) window, and a
// single tool result should consume only a small fraction of it. They are
// package-level variables (not constants) so they can be tuned at runtime and
// overridden in tests via setSizeForTest; values are read at call time, so an
// override takes effect on the next call.
var (
	// absoluteOutputMaxBytes is the hard ceiling on any single tool result at
	// this layer (~32k tokens, ~16% of a 200k-token window). Every byte-output
	// tool clamps to it, except a bash call that names its own size; each
	// tool's own default and truncation strategy operate below it.
	absoluteOutputMaxBytes = 32_000 * approxBytesPerToken

	// requestedCommandOutputMaxBytes is the most of each stream a bash call can
	// ask for. A program may read the output, such as a workflow step that
	// parses a script's JSON, so this is above the ceiling for a model. The
	// worker can't tell who reads a result: Mobius Cloud cuts it for a model.
	requestedCommandOutputMaxBytes = 256 << 10 // 256 KiB

	// Per-tool defaults, applied when the caller does not request a size. Each is
	// a fraction of absoluteOutputMaxBytes, leaving headroom a caller can opt
	// into up to the absolute cap.
	defaultCommandOutputMaxBytes       = 16_000 * approxBytesPerToken // bash, git status, git diff
	gitCloneFetchCommandOutputMaxBytes = 16_000 * approxBytesPerToken // clone/fetch progress text
	defaultLogsTailMaxBytes            = 16_000 * approxBytesPerToken
	defaultFileReadMaxBytes            = 16_000 * approxBytesPerToken // per read page; larger files paginate

	// capturedOutputCeiling bounds in-memory buffering for structural truncation
	// (git status/diff). It is a MEMORY guard, not a context budget — only the
	// truncated result reaches the model — so it stays well above the
	// presentation caps to keep file/line counts accurate.
	capturedOutputCeiling = 1 << 20 // 1 MiB

	// defaultFileListMaxScan bounds how many entries files.list scans before
	// ranking and cutting (an entry count, not bytes).
	defaultFileListMaxScan = 5000
)

// Per-tool suggestions embedded in truncation notices. Each is phrased as a
// concrete next action the agent can take to recover the omitted content.
const (
	bashOutputHint      = "redirect large output to a file, then read it back in ranges, or publish it as an artifact"
	gitStatusOutputHint = "scope the check to a pathspec (git status -- <path>) in a large working tree"
	gitDiffOutputHint   = "re-run with a pathspec, --stat, or a lower --context to see the rest"
	gitRemoteOutputHint = "retry with a narrower git operation if you need the full output"
)

type environmentContext interface {
	EnvironmentID() string
	MobiusClient() *mobius.Client
}

type environmentLeaseContext interface {
	LeaseToken() string
}

type BashInput struct {
	Command        string            `json:"command"`
	Dir            string            `json:"dir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
	MaxOutputBytes int               `json:"max_output_bytes,omitempty"`
}

type FileReadInput struct {
	Path     string `json:"path"`
	Encoding string `json:"encoding,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
	Offset   int64  `json:"offset,omitempty"`
}

type FileWriteInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Append  bool   `json:"append,omitempty"`
	Mode    string `json:"mode,omitempty"`
}

type FileListInput struct {
	Path       string `json:"path,omitempty"`
	Recursive  bool   `json:"recursive,omitempty"`
	MaxEntries int    `json:"max_entries,omitempty"`
}

type FileDeleteInput struct {
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

type GitCloneInput struct {
	RepoFullName string `json:"repo_full_name"`
	Dest         string `json:"dest,omitempty"`
	Branch       string `json:"branch,omitempty"`
	Depth        int    `json:"depth,omitempty"`
	// Commit pins the checkout to an immutable commit sha (e.g. a pull request
	// head sha). When set, the action fetches and checks out this exact commit
	// instead of `git clone --branch <Branch>`, so a branch deleted, merged, or
	// force-pushed between the trigger event and this clone does not fail the
	// step. Branch, if also set, names the local branch created at that commit so
	// a later `git push origin <Branch>` still targets the PR branch.
	Commit string `json:"commit,omitempty"`
	// FetchRef is the remote ref the commit is fetched from — for pull requests,
	// refs/pull/<n>/head, which the host retains even after the source branch is
	// deleted. Empty falls back to fetching Commit by sha directly.
	FetchRef string `json:"fetch_ref,omitempty"`
	// ExtraRefs are additional commits or remote refs to fetch alongside Commit
	// or FetchRef (for example a pull request's base SHA and prior head SHA).
	// When set, only these explicit targets are fetched instead of pulling every
	// remote branch on origin.
	ExtraRefs []string `json:"extra_refs,omitempty"`
	// Partial enables a blobless partial clone (--filter=blob:none), fetching
	// commits and trees plus only the blobs needed for the checked-out commit
	// and diffs against ExtraRefs.
	Partial bool `json:"partial,omitempty"`
}

type GitFetchInput struct {
	RepoFullName string `json:"repo_full_name,omitempty"`
	Dir          string `json:"dir,omitempty"`
	Remote       string `json:"remote,omitempty"`
}

type GitStatusInput struct {
	Dir            string `json:"dir,omitempty"`
	MaxOutputBytes int    `json:"max_output_bytes,omitempty"`
}

type GitDiffInput struct {
	Dir            string `json:"dir,omitempty"`
	Staged         bool   `json:"staged,omitempty"`
	Context        int    `json:"context,omitempty"`
	MaxOutputBytes int    `json:"max_output_bytes,omitempty"`
}

type ArtifactPublishInput struct {
	Path string            `json:"path"`
	Name string            `json:"name,omitempty"`
	Mime string            `json:"mime,omitempty"`
	Tags map[string]string `json:"tags,omitempty"`
}

type ArtifactDownloadInput struct {
	ArtifactID string `json:"artifact_id"`
	Dest       string `json:"dest,omitempty"`
	MaxBytes   int64  `json:"max_bytes,omitempty"`
}

type LogsTailInput struct {
	LogName  string `json:"log_name,omitempty"`
	Tail     int    `json:"tail,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

func NewEnvironmentBashAction() mobius.Action {
	return mobius.NewTypedAction("environment.bash", func(ctx mobius.Context, in BashInput) (any, error) {
		if strings.TrimSpace(in.Command) == "" {
			return nil, fmt.Errorf("command is required")
		}
		timeout := defaultCommandTimeout
		if in.TimeoutSeconds > 0 {
			timeout = time.Duration(in.TimeoutSeconds) * time.Second
		}
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		dir, err := commandDir(in.Dir)
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(runCtx, "bash", "-lc", in.Command)
		configureProcessGroup(cmd)
		cmd.Dir = dir
		// Commands inherit the worker's environment. `mobius worker` removes
		// its own MOBIUS_API_KEY at startup, so the key is not in it. See
		// SECURITY.md.
		cmd.Env = os.Environ()
		for key, value := range in.Env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		// The job's lease never enters the command's environment, where any
		// process in the computer could read it. The worker's sockets find
		// the job from a caller's parent processes instead (JobProcesses).
		leaseToken := ""
		if lease, ok := ctx.(environmentLeaseContext); ok && lease.LeaseToken() != "" {
			leaseToken = lease.LeaseToken()
		}
		limit := resolveOutputMaxBytes(0, defaultCommandOutputMaxBytes)
		if in.MaxOutputBytes > 0 {
			limit = min(in.MaxOutputBytes, requestedCommandOutputMaxBytes)
		}
		// The command's process is the root of the job's process tree, so
		// the action socket can tell the job's processes from any other.
		// Starting covers the gap between the start and Register, so a
		// lookup in that gap waits instead of refusing the job's process.
		registered := JobProcesses.Starting()
		defer registered()
		started := func(pid int) func() {
			defer registered()
			return JobProcesses.Register(pid, leaseToken)
		}
		return runCommandTracked(cmd,
			newHeadTailTruncator(limit, "stdout", bashOutputHint),
			newHeadTailTruncator(limit, "stderr", bashOutputHint),
			started)
	})
}

func NewEnvironmentFileReadAction() mobius.Action {
	return mobius.NewTypedAction("environment.files.read", func(ctx mobius.Context, in FileReadInput) (any, error) {
		path, err := workspacePath(in.Path)
		if err != nil {
			return nil, err
		}
		limit := resolveOutputMaxBytes(in.MaxBytes, defaultFileReadMaxBytes)
		offset := in.Offset
		if offset < 0 {
			offset = 0
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = file.Close() }()
		if offset > 0 {
			if _, err := file.Seek(offset, io.SeekStart); err != nil {
				return nil, err
			}
		}
		data, err := io.ReadAll(io.LimitReader(file, int64(limit+1)))
		if err != nil {
			return nil, err
		}
		truncated := len(data) > limit
		if truncated {
			data = data[:limit]
		}
		nextOffset := offset + int64(len(data))
		if in.Encoding == "base64" {
			// Binary payload: keep the truncation signal out-of-band so the
			// base64 content stays decodable as a single blob.
			out := map[string]any{"path": in.Path, "encoding": "base64", "content": base64.StdEncoding.EncodeToString(data), "truncated": truncated}
			if truncated {
				out["next_offset"] = nextOffset
			}
			return out, nil
		}
		content := string(data)
		if truncated {
			content += fmt.Sprintf(
				"\n\n[file truncated: read %s ending at byte %d; call again with offset=%d to continue]",
				humanBytes(len(data)), nextOffset, nextOffset)
		}
		out := map[string]any{"path": in.Path, "encoding": "text", "content": content, "truncated": truncated}
		if truncated {
			out["next_offset"] = nextOffset
		}
		return out, nil
	})
}

func NewEnvironmentFileWriteAction() mobius.Action {
	return mobius.NewTypedAction("environment.files.write", func(ctx mobius.Context, in FileWriteInput) (any, error) {
		path, err := workspacePath(in.Path)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if in.Append {
			flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		}
		mode := os.FileMode(0o644)
		if in.Mode != "" {
			modeValue, err := strconv.ParseUint(in.Mode, 8, 32)
			if err != nil {
				return nil, fmt.Errorf("invalid mode: %w", err)
			}
			mode = os.FileMode(modeValue)
		}
		file, err := os.OpenFile(path, flag, mode)
		if err != nil {
			return nil, err
		}
		defer func() { _ = file.Close() }()
		n, err := file.WriteString(in.Content)
		if err != nil {
			return nil, err
		}
		return map[string]any{"path": in.Path, "bytes_written": n}, nil
	})
}

func NewEnvironmentFileListAction() mobius.Action {
	return mobius.NewTypedAction("environment.files.list", func(ctx mobius.Context, in FileListInput) (any, error) {
		root, err := workspacePath(in.Path)
		if err != nil {
			return nil, err
		}
		maxEntries := in.MaxEntries
		if maxEntries <= 0 {
			maxEntries = 200
		}
		type scannedEntry struct {
			m   map[string]any
			mod time.Time
		}
		// Collect up to a scan ceiling, then rank and cut. Scanning a bounded
		// superset lets us surface the most recently modified entries and report
		// an accurate total rather than an off-by-one "looks full" guess.
		scanLimit := maxEntries
		if scanLimit < defaultFileListMaxScan {
			scanLimit = defaultFileListMaxScan
		}
		var scanned []scannedEntry
		scanCapped := false
		add := func(path string, info os.FileInfo) {
			if len(scanned) >= scanLimit {
				scanCapped = true
				return
			}
			rel, _ := filepath.Rel(workspaceRoot(), path)
			scanned = append(scanned, scannedEntry{
				m:   map[string]any{"path": filepath.ToSlash(rel), "dir": info.IsDir(), "size": info.Size(), "modified_at": info.ModTime()},
				mod: info.ModTime(),
			})
		}
		if in.Recursive {
			err = filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if len(scanned) >= scanLimit {
					scanCapped = true
					return filepath.SkipAll
				}
				add(path, info)
				return nil
			})
		} else {
			var items []os.DirEntry
			items, err = os.ReadDir(root)
			for _, item := range items {
				if len(scanned) >= scanLimit {
					scanCapped = true
					break
				}
				info, statErr := item.Info()
				if statErr != nil {
					return nil, statErr
				}
				add(filepath.Join(root, item.Name()), info)
			}
		}
		if err != nil {
			return nil, err
		}
		sort.SliceStable(scanned, func(i, j int) bool { return scanned[i].mod.After(scanned[j].mod) })
		total := len(scanned)

		// Include newest-first entries until we hit either the requested max or
		// the layer's absolute byte budget, whichever binds first — so a large
		// max_entries can't push the serialized listing past the absolute cap.
		// At least one entry is always returned.
		entries := make([]map[string]any, 0)
		used := 0
		byteCapped := false
		for _, e := range scanned {
			if len(entries) >= maxEntries {
				break
			}
			est := estimatedEntryBytes(e.m)
			if len(entries) > 0 && used+est > absoluteOutputMaxBytes {
				byteCapped = true
				break
			}
			entries = append(entries, e.m)
			used += est
		}
		truncated := len(entries) < total
		out := map[string]any{"path": in.Path, "entries": entries, "truncated": truncated}
		if truncated {
			totalLabel := fmt.Sprintf("%d", total)
			if scanCapped {
				totalLabel = fmt.Sprintf("%d+", total)
			}
			reason := "narrow the path or raise max_entries to see more"
			if byteCapped {
				reason = fmt.Sprintf("output hit the ~%s cap; narrow the path to see more", humanBytes(absoluteOutputMaxBytes))
			}
			out["note"] = fmt.Sprintf("showing %d of %s entries (newest first); %s", len(entries), totalLabel, reason)
		}
		return out, nil
	})
}

func NewEnvironmentFileDeleteAction() mobius.Action {
	return mobius.NewTypedAction("environment.files.delete", func(ctx mobius.Context, in FileDeleteInput) (any, error) {
		if strings.TrimSpace(in.Path) == "" {
			return nil, fmt.Errorf("path is required")
		}
		path, err := workspacePath(in.Path)
		if err != nil {
			return nil, err
		}
		if path == workspaceRootAbs() {
			return nil, fmt.Errorf("refusing to delete workspace root")
		}
		if in.Recursive {
			err = os.RemoveAll(path)
		} else {
			err = os.Remove(path)
		}
		if err != nil {
			if os.IsNotExist(err) {
				return map[string]any{"path": in.Path, "deleted": false}, nil
			}
			return nil, err
		}
		return map[string]any{"path": in.Path, "deleted": true}, nil
	})
}

func NewEnvironmentGitCloneAction() mobius.Action {
	return mobius.NewTypedAction("environment.git.clone", func(ctx mobius.Context, in GitCloneInput) (any, error) {
		if strings.TrimSpace(in.RepoFullName) == "" {
			return nil, fmt.Errorf("repo_full_name is required")
		}
		if err := validateGitCloneInput(in); err != nil {
			return nil, err
		}
		dest := in.Dest
		if dest == "" {
			dest = strings.TrimSuffix(filepath.Base(in.RepoFullName), ".git")
		}
		target, err := workspacePath(dest)
		if err != nil {
			return nil, err
		}
		remoteURL := gitHubRemoteURL(in.RepoFullName)
		// A reused workspace can already hold this checkout. Update it in place
		// rather than deleting it, and refuse a destination holding anything
		// else: this action only ever deletes what it created itself.
		state, err := inspectCloneTarget(ctx, target, in.RepoFullName)
		if err != nil {
			return decorateGitCloneResult(ctx, nil, in, dest, target, remoteURL, false), err
		}
		preexisting := state == cloneTargetEmpty
		var result any
		if state == cloneTargetSameRepo {
			result, err = updateExistingCheckout(ctx, in, target, func(args []string) (any, error) {
				return runGitWithCredential(ctx, in.RepoFullName, "fetch", target, args)
			})
		} else if strings.TrimSpace(in.Commit) != "" || strings.TrimSpace(in.FetchRef) != "" {
			// Immutable checkout: fetch and check out an exact commit so a branch
			// that vanished between the trigger event and this clone does not fail
			// the run. See prepareImmutableCheckout.
			result, err = prepareImmutableCheckout(ctx, in, target, preexisting)
		} else {
			args := []string{"clone"}
			if in.Depth > 0 {
				args = append(args, "--depth", fmt.Sprint(in.Depth))
			}
			if in.Branch != "" {
				args = append(args, "--branch", in.Branch)
			}
			args = append(args, "--", remoteURL, target)
			result, err = cloneWithRetry(ctx, in.RepoFullName, target, args, preexisting)
		}
		if err != nil {
			return decorateGitCloneResult(ctx, result, in, dest, target, remoteURL, false), err
		}
		recordCheckoutHead(ctx, target)
		// Attribute commits made later in the environment to the Mobius bot.
		// The credential helper those commands use is configured by the
		// worker at startup (ConfigureEnvironmentGitCredentials).
		if _, ok := ctx.(environmentContext); ok {
			setEnvironmentGitIdentity(ctx)
		}
		return decorateGitCloneResult(ctx, result, in, dest, target, remoteURL, true), nil
	})
}

// validateGitCloneInput refuses a clone whose repository is not a plain
// GitHub owner/name, or whose branch, commit, or fetch ref git would read as
// an option. Commit and branch also reach `git checkout`, where `--` cannot
// separate them, so the option check is the guard there.
func validateGitCloneInput(in GitCloneInput) error {
	if err := validateRepoFullName(in.RepoFullName); err != nil {
		return err
	}
	for field, value := range map[string]string{
		"branch":    in.Branch,
		"commit":    in.Commit,
		"fetch_ref": in.FetchRef,
	} {
		if err := refuseGitOption(field, value); err != nil {
			return err
		}
	}
	for _, ref := range in.ExtraRefs {
		if err := validateExtraRef(ref); err != nil {
			return err
		}
	}
	return nil
}

// gitHubOrigin is the only origin that brokered git credentials go to. Tests
// point it at a local server.
var gitHubOrigin = "https://github.com"

func gitHubRemoteURL(repoFullName string) string {
	return gitHubOrigin + "/" + repoFullName + ".git"
}

func decorateGitCloneResult(ctx context.Context, result any, in GitCloneInput, dir, path, remoteURL string, includeGitState bool) map[string]any {
	out, ok := result.(map[string]any)
	if !ok || out == nil {
		out = map[string]any{}
	}
	out["repo_full_name"] = in.RepoFullName
	out["dir"] = dir
	out["path"] = path
	out["remote_url"] = remoteURL
	if in.Depth > 0 {
		out["depth"] = in.Depth
	}
	if branch := strings.TrimSpace(in.Branch); branch != "" {
		out["requested_branch"] = branch
	}
	if commit := strings.TrimSpace(in.Commit); commit != "" {
		out["requested_commit"] = commit
	}
	if fetchRef := strings.TrimSpace(in.FetchRef); fetchRef != "" {
		out["fetch_ref"] = fetchRef
	}
	if !includeGitState {
		return out
	}
	if branch, err := gitCurrentBranch(ctx, path); err == nil && branch != "" {
		out["branch"] = branch
	}
	if head, err := gitHeadSHA(ctx, path); err == nil && head != "" {
		out["commit"] = head
		out["head_sha"] = head
	}
	if shallow, err := gitIsShallowRepository(ctx, path); err == nil {
		out["shallow"] = shallow
	}
	return out
}

// cloneWithRetry runs the git clone, retrying a non-zero git exit a bounded
// number of times before failing the step. A non-zero exit means the clone did
// not populate the workspace, so it MUST surface as a Go error: the worker then
// reports the job failed and the run halts, instead of marching on against an
// empty checkout. Each attempt re-mints a fresh credential (runGitWithCredential)
// and, before a retry, clears any partial destination so git does not refuse a
// non-empty directory. Infrastructure errors (credential broker, non-exit git
// failure) are surfaced immediately — retrying will not help them.
//
// preexisting marks a destination that existed, empty, before this call: a
// retry then clears only what the failed attempt wrote and keeps the directory.
func cloneWithRetry(ctx mobius.Context, repoFullName, target string, args []string, preexisting bool) (any, error) {
	return retryGitAttempts(ctx, repoFullName, func() { _ = resetCloneTarget(target, preexisting) }, func() (any, error) {
		return runGitWithCredential(ctx, repoFullName, "clone", "", args)
	})
}

// prepareImmutableCheckout materializes the workspace at an exact commit rather
// than a mutable branch name. It initializes an empty repo, fetches the immutable
// target (a pull ref like refs/pull/<n>/head, or the commit sha directly), and
// checks that commit out. Because the host retains the pull ref permanently, this
// succeeds even after the PR's source branch is deleted, merged-and-deleted,
// renamed, or force-pushed — the failure a `git clone --branch <name>` cannot
// survive. The whole sequence runs under the same bounded retry as a clone (so a
// transient credential 404 still recovers), and each attempt rebuilds from a
// clean directory. The caller has already established that target is absent or
// an empty directory (preexisting), so a reset only ever removes this call's
// own work.
func prepareImmutableCheckout(ctx mobius.Context, in GitCloneInput, target string, preexisting bool) (any, error) {
	// Shallow checkouts stay isolated from the shared cache so a shallow
	// boundary never truncates history for a later full-depth run.
	if in.Depth <= 0 {
		if cacheDir := gitObjectCacheDir(in.RepoFullName, in.Partial); cacheDir != "" {
			return prepareImmutableCheckoutWithCache(ctx, in, target, cacheDir, preexisting, func(dir, stdin string, args []string) (any, error) {
				return runGitWithCredentialStdin(ctx, in.RepoFullName, "fetch", dir, stdin, args)
			})
		}
	}
	result, err := checkoutImmutableTarget(ctx, in, target, preexisting)
	if err != nil {
		return result, err
	}
	if code, ok := gitResultExitCode(result); ok && code == 0 && len(cleanExtraRefs("", in.ExtraRefs)) == 0 {
		fetchRemoteBranches(ctx, in, target)
	}
	return result, nil
}

// fetchRemoteBranches gives an immutable checkout the remote-tracking branches
// a plain clone has, so reviewing a pull request can diff against origin/main.
// Without them the checkout held only the fetched commit, and
// `git diff origin/main...HEAD` failed. It is best effort: the checkout is
// already at the requested commit, so a failure here is logged, not returned.
//
// It keeps the requested depth. A shallow checkout's branch tips usually
// share no history with HEAD, so a three-dot diff needs a full-depth clone.
func fetchRemoteBranches(ctx mobius.Context, in GitCloneInput, target string) {
	args := []string{"fetch"}
	if in.Depth > 0 {
		args = append(args, "--depth", fmt.Sprint(in.Depth))
	}
	args = append(args, "--", "origin")
	result, err := runGitWithCredential(ctx, in.RepoFullName, "fetch", target, args)
	code, ok := gitResultExitCode(result)
	if err == nil && ok && code == 0 {
		return
	}
	if lg := ctx.Logger(); lg != nil {
		lg.Warn("git clone: fetching remote branches failed; checkout has only the requested commit",
			"repo_full_name", in.RepoFullName,
			"exit_code", code,
			"stderr", lastNonEmptyLines(gitResultStderr(result), 3),
			"error", err)
	}
}

func checkoutImmutableTarget(ctx mobius.Context, in GitCloneInput, target string, preexisting bool) (any, error) {
	url := gitHubRemoteURL(in.RepoFullName)
	fetchTarget := strings.TrimSpace(in.FetchRef)
	if fetchTarget == "" {
		fetchTarget = strings.TrimSpace(in.Commit)
	}
	return retryGitAttempts(ctx, in.RepoFullName, nil, func() (any, error) {
		// Every attempt starts clean so `git init`/`remote add` never trip over a
		// partial prior attempt.
		if err := resetCloneTarget(target, preexisting); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			return nil, err
		}
		if res, err := runLocalGit(ctx, target, "init", "-q"); err != nil {
			return res, err
		} else if code, _ := gitResultExitCode(res); code != 0 {
			return res, nil
		}
		if res, err := runLocalGit(ctx, target, "remote", "add", "origin", url); err != nil {
			return res, err
		} else if code, _ := gitResultExitCode(res); code != 0 {
			return res, nil
		}
		// Fetch the immutable target. A fresh credential is minted per attempt by
		// runGitWithCredential, matching the clone path's retry semantics.
		fetchArgs := []string{"fetch"}
		if in.Depth > 0 {
			fetchArgs = append(fetchArgs, "--depth", fmt.Sprint(in.Depth))
		}
		fetchArgs = append(fetchArgs, "--", "origin", fetchTarget)
		result, err := runGitWithCredential(ctx, in.RepoFullName, "fetch", target, fetchArgs)
		if err != nil {
			return result, err
		}
		if code, ok := gitResultExitCode(result); !ok || code != 0 {
			// Surface the fetch result so the retry loop applies its policy: a
			// permanent missing ref fails fast, a transient 404 retries.
			return result, nil
		}
		// Check out the exact commit. Naming a local branch at it keeps a later
		// `git push origin <branch>` pointed at the PR branch; without a branch
		// name, detach at the commit.
		checkoutRef := strings.TrimSpace(in.Commit)
		if checkoutRef == "" {
			checkoutRef = "FETCH_HEAD"
		}
		coArgs := []string{"checkout", "--detach", checkoutRef}
		if b := strings.TrimSpace(in.Branch); b != "" {
			coArgs = []string{"checkout", "-B", b, checkoutRef}
		}
		if res, err := runLocalGit(ctx, target, coArgs...); err != nil {
			return res, err
		} else if code, _ := gitResultExitCode(res); code != 0 {
			// The fetched commit is unusable; surface the checkout stderr so the
			// attempt fails (bounded) with a diagnosable message.
			return res, nil
		}
		return result, nil
	})
}

// runLocalGit runs a git subcommand that needs no remote credentials (init,
// remote add, checkout) in dir, capturing output like runCommand. A nil error
// with a non-zero exit_code in the result signals a git-level failure the caller
// treats as an attempt failure.
func runLocalGit(ctx context.Context, dir string, args ...string) (any, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	configureProcessGroup(cmd)
	if dir != "" {
		cmd.Dir = dir
	}
	limit := resolveOutputMaxBytes(0, gitCloneFetchCommandOutputMaxBytes)
	return runCommand(cmd,
		newHeadTailTruncator(limit, "stdout", gitRemoteOutputHint),
		newHeadTailTruncator(limit, "stderr", gitRemoteOutputHint))
}

// isPermanentRefError reports whether git stderr indicates the requested
// branch/ref does not exist on the remote — a permanent condition (the branch
// was deleted, merged-and-deleted, renamed, or force-pushed away). It
// deliberately does NOT match "Repository not found", which is the transient
// case a freshly minted repo-scoped token briefly returns and which the retry
// loop should still retry.
func isPermanentRefError(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "not found in upstream origin") ||
		strings.Contains(s, "couldn't find remote ref") ||
		strings.Contains(s, "could not find remote ref") ||
		strings.Contains(s, "not our ref")
}

// cloneWithRetryFunc is the retry state machine for a fresh clone into a
// destination this call created, with the single-attempt clone injected so it
// can be exercised without a live credential broker. `run` re-mints a fresh
// credential on each call.
func cloneWithRetryFunc(ctx mobius.Context, repoFullName, target string, run func() (any, error)) (any, error) {
	return retryGitAttempts(ctx, repoFullName, func() { _ = resetCloneTarget(target, false) }, run)
}

// retryGitAttempts runs a remote git operation under the bounded clone retry
// policy. beforeRetry, when set, clears a failed attempt's partial output; an
// update of an existing checkout passes nil so nothing it found is touched.
func retryGitAttempts(ctx mobius.Context, repoFullName string, beforeRetry func(), run func() (any, error)) (any, error) {
	var result any
	for attempt := 1; ; attempt++ {
		if attempt > 1 && beforeRetry != nil {
			// A failed clone can leave a partial destination behind; git refuses
			// to clone into a non-empty directory, so clear it before retrying.
			beforeRetry()
		}
		var err error
		result, err = run()
		if err != nil {
			return result, err
		}
		exitCode, ok := gitResultExitCode(result)
		if ok && exitCode == 0 {
			return result, nil
		}
		stderr := gitResultStderr(result)
		// A missing branch/ref is permanent — the branch was deleted, merged, or
		// force-pushed away — so retrying only burns attempts and widens the
		// window for a mutable branch to vanish further. Fail fast. This is
		// distinct from the transient "Repository not found" a freshly minted
		// token briefly returns, which is retried below.
		if isPermanentRefError(stderr) {
			return result, cloneFailedError(repoFullName, exitCode, stderr)
		}
		if attempt >= gitCloneMaxAttempts {
			return result, cloneFailedError(repoFullName, exitCode, stderr)
		}
		if lg := ctx.Logger(); lg != nil {
			lg.Warn("git clone failed; retrying",
				"repo_full_name", repoFullName,
				"attempt", attempt,
				"max_attempts", gitCloneMaxAttempts,
				"exit_code", exitCode)
		}
		if err := sleepContext(ctx, gitCloneRetryDelay); err != nil {
			return result, err
		}
	}
}

// gitResultExitCode extracts the git exit code from a runCommand result map. The
// value is an int in-process; the other numeric cases tolerate a JSON round-trip.
// The bool is false when the result carries no usable exit code, which is itself
// treated as a failed clone (there is no evidence it succeeded).
func gitResultExitCode(result any) (int, bool) {
	m, ok := result.(map[string]any)
	if !ok {
		return 0, false
	}
	switch v := m["exit_code"].(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}

// gitResultStderr returns the captured stderr from a runCommand result map.
func gitResultStderr(result any) string {
	m, ok := result.(map[string]any)
	if !ok {
		return ""
	}
	s, _ := m["stderr"].(string)
	return s
}

// cloneFailedError builds the run-level error for a git clone that exhausted its
// attempts with a non-zero exit. It surfaces the exit code and the tail of git's
// stderr (which carries the fatal line, e.g. "remote: Repository not found") so
// the failure is diagnosable from the run without opening the worker logs.
func cloneFailedError(repoFullName string, exitCode int, stderr string) error {
	msg := fmt.Sprintf("git clone %s failed (exit %d)", repoFullName, exitCode)
	if tail := lastNonEmptyLines(stderr, 3); tail != "" {
		msg += ": " + tail
	}
	return fmt.Errorf("%s", msg)
}

// lastNonEmptyLines joins up to n trailing non-empty lines of s with "; " for a
// compact single-line error suffix.
func lastNonEmptyLines(s string, n int) string {
	var lines []string
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "; ")
}

// sleepContext pauses for d, returning early with the context error if the
// context is cancelled first (e.g. the job lease is lost or the run is cancelled
// mid-retry).
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Bot identity stamped on commits made inside a managed environment, so agent
// commits are attributable to the Mobius bot rather than to the base image's
// default git identity (`Sprite <noreply@sprites.dev>`) or `unknown <root@…>`.
const (
	environmentGitUserName  = "Mobius Agent"
	environmentGitUserEmail = "noreply@mobiusops.com"
)

// ConfigureEnvironmentGitCredentials writes the global git config that lets
// arbitrary git commands in the environment authenticate through the Mobius
// credential broker. `mobius worker` calls it at startup in a managed
// environment, next to the credential socket it serves, so the config always
// names the running binary even after a runtime upgrade. The config holds no
// secret, only the path to this binary. The helper asks the running worker for
// a fresh token over the worker's local socket (see `mobius
// git-credential-helper`), so it needs no API key. Uses the absolute path to
// the running worker binary so git can find the helper regardless of PATH.
func ConfigureEnvironmentGitCredentials(ctx context.Context) error {
	bin, err := os.Executable()
	if err != nil || strings.TrimSpace(bin) == "" {
		bin = "mobius"
	}
	helper := "!" + shellQuoteSingle(bin) + " git-credential-helper"
	// credential.useHttpPath makes git pass the repository path to the helper so
	// it can broker a token scoped to that exact repository.
	if err := runGitConfigGlobal(ctx, "credential.useHttpPath", "true"); err != nil {
		return err
	}
	return runGitConfigGlobal(ctx, "credential.helper", helper)
}

func runGitConfigGlobal(ctx context.Context, key, value string) error {
	cmd := exec.CommandContext(ctx, "git", "config", "--global", key, value)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git config --global %s: %w: %s", key, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// setEnvironmentGitIdentity force-sets the global git identity in a
// Mobius-managed environment so agent commits are attributable to the Mobius
// bot. Forcing the GLOBAL identity is deliberate and safe: git resolves the
// commit identity from higher-precedence sources first, so a repo-local
// identity (`git config user.name` inside the repo) or an explicit
// GIT_AUTHOR_*/GIT_COMMITTER_* environment variable still wins. The only global
// identity a managed environment ships is the base image default
// (`Sprite <noreply@sprites.dev>`) — precisely the value we must replace. An
// earlier "set only if unset" guard treated that default as already-configured
// and so never applied the Mobius identity, misattributing commits to Sprite.
// Best-effort: an identity write failure is ignored — the clone already
// succeeded and git simply falls back to whatever identity it can resolve.
func setEnvironmentGitIdentity(ctx context.Context) {
	_ = runGitConfigGlobal(ctx, "user.name", environmentGitUserName)
	_ = runGitConfigGlobal(ctx, "user.email", environmentGitUserEmail)
}

// shellQuoteSingle single-quotes s for safe embedding in the `!`-prefixed shell
// string git runs for a credential helper.
func shellQuoteSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func NewEnvironmentGitFetchAction() mobius.Action {
	return mobius.NewTypedAction("environment.git.fetch", func(ctx mobius.Context, in GitFetchInput) (any, error) {
		dir, err := commandDir(in.Dir)
		if err != nil {
			return nil, err
		}
		repo := strings.TrimSpace(in.RepoFullName)
		if repo == "" {
			repo = repoFullNameFromOrigin(dir)
		}
		remote := in.Remote
		if remote == "" {
			remote = "origin"
		}
		if err := validateRepoFullName(repo); err != nil {
			return nil, err
		}
		if err := checkFetchRemote(ctx, dir, remote, repo); err != nil {
			return nil, err
		}
		return runGitWithCredential(ctx, repo, "fetch", dir, []string{"fetch", "--prune", "--", remote})
	})
}

func NewEnvironmentGitStatusAction() mobius.Action {
	return mobius.NewTypedAction("environment.git.status", func(ctx mobius.Context, in GitStatusInput) (any, error) {
		dir, err := commandDir(in.Dir)
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(ctx, "git", "status", "--short", "--branch")
		cmd.Dir = dir
		limit := resolveOutputMaxBytes(in.MaxOutputBytes, defaultCommandOutputMaxBytes)
		return runCommand(cmd,
			newLineTruncator(limit, "git status", gitStatusOutputHint),
			newHeadTailTruncator(limit, "stderr", gitStatusOutputHint))
	})
}

func NewEnvironmentGitDiffAction() mobius.Action {
	return mobius.NewTypedAction("environment.git.diff", func(ctx mobius.Context, in GitDiffInput) (any, error) {
		dir, err := commandDir(in.Dir)
		if err != nil {
			return nil, err
		}
		args := []string{"diff"}
		if in.Staged {
			args = append(args, "--staged")
		}
		if in.Context > 0 {
			args = append(args, "--unified="+fmt.Sprint(in.Context))
		}
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		limit := resolveOutputMaxBytes(in.MaxOutputBytes, defaultCommandOutputMaxBytes)
		return runCommand(cmd,
			newDiffTruncator(limit, gitDiffOutputHint),
			newHeadTailTruncator(limit, "stderr", gitDiffOutputHint))
	})
}

func NewEnvironmentArtifactPublishAction() mobius.Action {
	return mobius.NewTypedAction("environment.artifact.publish", func(ctx mobius.Context, in ArtifactPublishInput) (any, error) {
		path, err := workspacePath(in.Path)
		if err != nil {
			return nil, err
		}
		ec, ok := ctx.(environmentContext)
		if !ok || ec.MobiusClient() == nil {
			return nil, fmt.Errorf("mobius client is not available in worker context")
		}
		// The worker key may create artifacts only on a job lease, which ties
		// the file to the job's run and step.
		leaseToken := ""
		if lc, ok := ctx.(environmentLeaseContext); ok {
			leaseToken = strings.TrimSpace(lc.LeaseToken())
		}
		if leaseToken == "" {
			return nil, fmt.Errorf("artifact.publish needs an active job lease")
		}
		ref, err := ec.MobiusClient().CreateArtifactRefFromFileWithLease(ctx, path, in.Name, in.Mime, leaseToken, in.Tags)
		if err != nil {
			return nil, err
		}
		return ref, nil
	})
}

func NewEnvironmentArtifactDownloadAction() mobius.Action {
	return mobius.NewTypedAction("environment.artifact.download", func(ctx mobius.Context, in ArtifactDownloadInput) (any, error) {
		if strings.TrimSpace(in.ArtifactID) == "" {
			return nil, fmt.Errorf("artifact_id is required")
		}
		dest := in.Dest
		if strings.TrimSpace(dest) == "" {
			dest = in.ArtifactID
		}
		path, err := workspacePath(dest)
		if err != nil {
			return nil, err
		}
		ec, ok := ctx.(environmentContext)
		if !ok || ec.MobiusClient() == nil {
			return nil, fmt.Errorf("mobius client is not available in worker context")
		}
		leaseToken := ""
		if lc, ok := ctx.(environmentLeaseContext); ok {
			leaseToken = lc.LeaseToken()
		}
		out, err := ec.MobiusClient().DownloadArtifactToFileWithLease(ctx, in.ArtifactID, path, in.MaxBytes, leaseToken)
		if err != nil {
			return nil, err
		}
		return map[string]any{"artifact_id": in.ArtifactID, "path": dest, "bytes_written": out.BytesWritten}, nil
	})
}

func NewEnvironmentLogsTailAction() mobius.Action {
	return mobius.NewTypedAction("environment.logs.tail", func(ctx mobius.Context, in LogsTailInput) (any, error) {
		logName := in.LogName
		if logName == "" {
			logName = "worker"
		}
		tail := in.Tail
		if tail <= 0 {
			tail = 200
		}
		logDir := os.Getenv("MOBIUS_WORKER_LOG_DIR")
		if logDir == "" {
			logDir = filepath.Join(os.TempDir(), "mobius-worker")
		}
		files := map[string]string{
			"worker":    "worker.log",
			"stdout":    "worker.stdout.log",
			"stderr":    "worker.stderr.log",
			"bootstrap": "bootstrap.log",
		}
		file, ok := files[logName]
		if !ok {
			return nil, fmt.Errorf("log_name must be one of bootstrap, stderr, stdout, worker")
		}
		path := filepath.Join(logDir, file)
		content, err := tailFile(path, tail)
		if err != nil {
			return nil, err
		}
		content = redactSecrets(content)
		maxBytes := resolveOutputMaxBytes(in.MaxBytes, defaultLogsTailMaxBytes)
		// Logs are read newest-last, so keep the tail bytes (most recent) and
		// prepend the notice where an outer truncation is least likely to drop it.
		if len(content) > maxBytes {
			omitted := len(content) - maxBytes
			content = content[len(content)-maxBytes:]
			if nl := strings.IndexByte(content, '\n'); nl >= 0 && nl < len(content)-1 {
				content = content[nl+1:]
			}
			content = fmt.Sprintf(
				"[logs truncated: kept last %s, %s of earlier output omitted; request fewer lines or a specific log]\n\n",
				humanBytes(len(content)), humanBytes(omitted)) + content
		}
		return map[string]any{"log_name": logName, "path": path, "tail": tail, "content": content}, nil
	})
}

// Stock computer actions answer to two names. "computer." is the current
// name; "environment." is the name servers sent before the Environment to
// Computer rename and that every older worker knows. Each action is
// registered under both, so a job for either name runs the same code.
const (
	computerActionPrefix    = "computer."
	environmentActionPrefix = "environment."
)

// EnvironmentActions returns the stock computer actions (bash, files, git,
// artifacts, logs), each registered as both computer.<name> and
// environment.<name>. Both names run the same implementation.
func EnvironmentActions() []mobius.Action {
	base := []mobius.Action{
		NewEnvironmentBashAction(),
		NewEnvironmentFileReadAction(),
		NewEnvironmentFileWriteAction(),
		NewEnvironmentFileListAction(),
		NewEnvironmentFileDeleteAction(),
		NewEnvironmentGitCloneAction(),
		NewEnvironmentGitFetchAction(),
		NewEnvironmentGitStatusAction(),
		NewEnvironmentGitDiffAction(),
		NewEnvironmentArtifactPublishAction(),
		NewEnvironmentArtifactDownloadAction(),
		NewEnvironmentLogsTailAction(),
	}
	out := make([]mobius.Action, 0, 2*len(base))
	for _, a := range base {
		out = append(out, renamedAction{name: computerActionName(a.Name()), Action: a}, a)
	}
	return out
}

// WithComputerActionAliases returns names with the other name of every
// stock computer action added: an explicit list naming environment.bash also
// advertises computer.bash, and the reverse. Other names pass through, and the
// order of the given names is kept.
func WithComputerActionAliases(names []string) []string {
	if len(names) == 0 {
		return names
	}
	stock := map[string]string{}
	for _, a := range EnvironmentActions() {
		name := a.Name()
		if rest, ok := strings.CutPrefix(name, environmentActionPrefix); ok {
			stock[name] = computerActionPrefix + rest
		} else if rest, ok := strings.CutPrefix(name, computerActionPrefix); ok {
			stock[name] = environmentActionPrefix + rest
		}
	}
	seen := make(map[string]struct{}, 2*len(names))
	out := make([]string, 0, 2*len(names))
	add := func(name string) {
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	for _, name := range names {
		add(name)
		if alias, ok := stock[name]; ok {
			add(alias)
		}
	}
	return out
}

func computerActionName(environmentName string) string {
	return computerActionPrefix + strings.TrimPrefix(environmentName, environmentActionPrefix)
}

// renamedAction runs another action under a different name.
type renamedAction struct {
	mobius.Action
	name string
}

func (a renamedAction) Name() string { return a.name }

func workspaceRoot() string {
	if root := strings.TrimSpace(os.Getenv("MOBIUS_RUNTIME_WORKSPACE")); root != "" {
		return root
	}
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return wd
}

func workspacePath(path string) (string, error) {
	root := workspaceRootAbs()
	if root == "" {
		return "", fmt.Errorf("workspace root is unavailable")
	}
	var target string
	if strings.TrimSpace(path) == "" {
		target = root
	} else if filepath.IsAbs(path) {
		target = filepath.Clean(path)
	} else {
		target = filepath.Clean(filepath.Join(root, path))
	}
	if err := assertInsideWorkspace(root, target); err != nil {
		return "", err
	}
	// Resolve symlinks to defeat boundary bypass via in-workspace symlinks
	// that point outside the workspace. The target itself may not exist yet
	// (files.write creates it), so resolve the deepest EXISTING ancestor and
	// re-join the not-yet-existing suffix — otherwise writing through a
	// symlinked parent directory that points outside the workspace would pass
	// the lexical check above.
	resolved, err := resolveDeepestExisting(target)
	if err == nil && resolved != "" {
		resolvedRoot := root
		if rr, err := filepath.EvalSymlinks(root); err == nil {
			resolvedRoot = rr
		}
		if err := assertInsideWorkspace(resolvedRoot, resolved); err != nil {
			return "", err
		}
	}
	return target, nil
}

// commandDir is workspacePath for a folder a command starts in. The folder
// must exist: otherwise exec reports the failed chdir as a missing program
// ("fork/exec /usr/bin/bash: no such file or directory"), which reads as a
// broken computer instead of a wrong dir.
func commandDir(path string) (string, error) {
	dir, err := workspacePath(path)
	if err != nil {
		return "", err
	}
	// An empty dir is the workspace root: name the folder itself.
	name := path
	if strings.TrimSpace(name) == "" {
		name = dir
	}
	info, err := os.Stat(dir)
	if os.IsNotExist(err) {
		return "", fmt.Errorf("dir %q does not exist", name)
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("dir %q is not a folder", name)
	}
	return dir, nil
}

// resolveDeepestExisting resolves symlinks in the longest existing prefix of
// path and re-joins the remaining (not-yet-created) components. Returns "" if
// no component of the path exists.
func resolveDeepestExisting(path string) (string, error) {
	var suffix []string
	p := path
	for {
		resolved, err := filepath.EvalSymlinks(p)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", nil // nothing on the path exists
		}
		suffix = append(suffix, filepath.Base(p))
		p = parent
	}
}

func assertInsideWorkspace(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("path escapes environment workspace")
	}
	return nil
}

func workspaceRootAbs() string {
	root, err := filepath.Abs(workspaceRoot())
	if err != nil {
		return ""
	}
	return filepath.Clean(root)
}

// streamTruncator captures a command's output stream (bounding its own memory)
// and renders the agent-facing string, self-describing any truncation in-band.
// Each tool picks the strategy that fits its output shape; the only shared
// contract is that truncation is announced in the returned text.
type streamTruncator interface {
	io.Writer
	present() string
}

func runCommand(cmd *exec.Cmd, stdout, stderr streamTruncator) (map[string]any, error) {
	return runCommandTracked(cmd, stdout, stderr, nil)
}

// runCommandTracked runs cmd like runCommand. When started is set, it is
// called with the process ID once the command starts, and the func it
// returns is called when the command ends.
func runCommandTracked(cmd *exec.Cmd, stdout, stderr streamTruncator, started func(pid int) func()) (map[string]any, error) {
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Start()
	if err == nil {
		if started != nil {
			done := started(cmd.Process.Pid)
			err = cmd.Wait()
			done()
		} else {
			err = cmd.Wait()
		}
	}
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return nil, err
		}
	}
	return map[string]any{
		"stdout":    stdout.present(),
		"stderr":    stderr.present(),
		"exit_code": exitCode,
	}, nil
}

func gitCurrentBranch(ctx context.Context, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "symbolic-ref", "--quiet", "--short", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func gitHeadSHA(ctx context.Context, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func gitIsShallowRepository(ctx context.Context, dir string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--is-shallow-repository")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == "true", nil
}

// githubRepoFullNamePattern is the owner/name shape GitHub allows. A name that
// matches it cannot add a host, a port, a path, a query, or an option to the
// remote URL built from it.
var githubRepoFullNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.-]*/[A-Za-z0-9_.-]+$`)

// validateRepoFullName refuses a repository name that is not a plain GitHub
// owner/name. Every remote this file builds is https://github.com/<name>.git,
// so this check is what keeps a brokered token on GitHub.
func validateRepoFullName(repo string) error {
	owner, name, _ := strings.Cut(repo, "/")
	if !githubRepoFullNamePattern.MatchString(repo) ||
		owner == "." || owner == ".." ||
		name == "." || name == ".." {
		return fmt.Errorf("repo_full_name %q must be a GitHub owner/name", repo)
	}
	return nil
}

// refuseGitOption refuses a caller value that git would read as an option,
// such as --upload-pack=<command>.
func refuseGitOption(field, value string) error {
	if strings.HasPrefix(strings.TrimSpace(value), "-") {
		return fmt.Errorf("%s %q must not start with '-'", field, value)
	}
	return nil
}

// checkFetchRemote allows a fetch only from a named remote of dir whose URL is
// the repository's GitHub URL. The fetch carries a token minted for repo, so
// a remote that names any other host or repository would receive it.
func checkFetchRemote(ctx context.Context, dir, remote, repo string) error {
	if err := refuseGitOption("remote", remote); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", "remote", "get-url", remote)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("remote %q is not a configured remote of %s", remote, dir)
	}
	url := strings.TrimSpace(string(out))
	want := gitHubRemoteURL(repo)
	// Exact match: the askpass script compares git's prompt literally, so a
	// remote that differs only in case would pass here and then fail auth.
	if url != want && url != strings.TrimSuffix(want, ".git") {
		return fmt.Errorf("remote %q points at %s; environment.git.fetch fetches only from %s", remote, url, want)
	}
	return nil
}

func runGitWithCredential(ctx mobius.Context, repoFullName, operation, dir string, args []string) (any, error) {
	return runGitWithCredentialStdin(ctx, repoFullName, operation, dir, "", args)
}

func runGitWithCredentialStdin(ctx mobius.Context, repoFullName, operation, dir, stdin string, args []string) (any, error) {
	if err := validateRepoFullName(repoFullName); err != nil {
		return nil, err
	}
	ec, ok := ctx.(environmentContext)
	if !ok || ec.MobiusClient() == nil || ec.EnvironmentID() == "" {
		return nil, fmt.Errorf("environment credential broker is not available")
	}
	request := mobius.EnvironmentGitCredentialRequest{
		RepoFullName: repoFullName,
		Operation:    operation,
	}
	if lease, ok := ctx.(environmentLeaseContext); ok {
		request.LeaseToken = lease.LeaseToken()
	}
	cred, err := ec.MobiusClient().CreateEnvironmentGitCredential(ctx, ec.EnvironmentID(), request)
	if err != nil {
		return nil, err
	}
	askpass, err := writeGitAskpass()
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(filepath.Dir(askpass)) }()
	// The askpass already holds this call's credential. Reset the global
	// credential.helper that the worker installs at startup for job shells: git asks
	// helpers before askpass, and the helper has no job lease in this process,
	// so it would print a 403 into the result before askpass succeeded.
	args = append([]string{"-c", "credential.helper="}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	configureProcessGroup(cmd)
	if dir != "" {
		cmd.Dir = dir
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS="+askpass)
	cmd.Env = append(cmd.Env, gitAskpassEnv(cred.Username, cred.Token, repoFullName)...)
	limit := resolveOutputMaxBytes(0, gitCloneFetchCommandOutputMaxBytes)
	out, err := runCommand(cmd,
		newHeadTailTruncator(limit, "stdout", gitRemoteOutputHint),
		newHeadTailTruncator(limit, "stderr", gitRemoteOutputHint))
	if out != nil {
		out["repo_full_name"] = repoFullName
		out["credential_expires_at"] = cred.ExpiresAt
	}
	return out, err
}

// gitAskpassScript answers git's credential prompts only for gitHubOrigin.
// Git builds each prompt as "<what> for '<scheme>://[user@]host[/path]': ".
// By default the prompt names only the host, so any github.com prompt is
// answered; the broker already scopes the token to the one repository. When
// credential.useHttpPath is set the prompt carries the path, and only the
// minted repository's path is answered. Quoted expansions in a case pattern
// match literally, so a prompt from any other host, path, or user gets no
// answer and the script exits non-zero.
const gitAskpassScript = `#!/bin/sh
s="$MOBIUS_GIT_SCHEME"
h="$MOBIUS_GIT_HOST"
u="$MOBIUS_GIT_USERNAME"
r="$MOBIUS_GIT_REPO"
case "$1" in
"Username for '$s://$h': "|"Username for '$s://$h/$r.git': "|"Username for '$s://$h/$r': ")
  printf '%s\n' "$u" ;;
"Password for '$s://$u@$h': "|"Password for '$s://$u@$h/$r.git': "|"Password for '$s://$u@$h/$r': ")
  printf '%s\n' "$MOBIUS_GIT_TOKEN" ;;
*)
  exit 1 ;;
esac
`

// gitAskpassEnv is the environment gitAskpassScript reads. The token stays out
// of the script file so nothing secret is written to disk.
func gitAskpassEnv(username, token, repoFullName string) []string {
	scheme, host, _ := strings.Cut(gitHubOrigin, "://")
	return []string{
		"MOBIUS_GIT_SCHEME=" + scheme,
		"MOBIUS_GIT_HOST=" + host,
		"MOBIUS_GIT_USERNAME=" + username,
		"MOBIUS_GIT_TOKEN=" + token,
		"MOBIUS_GIT_REPO=" + repoFullName,
	}
}

func writeGitAskpass() (string, error) {
	dir, err := os.MkdirTemp("", "mobius-git-*")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "askpass.sh")
	script := gitAskpassScript
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return path, nil
}

func repoFullNameFromOrigin(dir string) string {
	cmd := exec.Command("git", "remote", "get-url", "origin")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	remote := strings.TrimSpace(string(out))
	// gitHubOrigin first: it is what gitHubRemoteURL wrote, and differs from
	// github.com only in tests.
	remote = strings.TrimPrefix(remote, gitHubOrigin+"/")
	remote = strings.TrimPrefix(remote, "https://github.com/")
	remote = strings.TrimPrefix(remote, "git@github.com:")
	remote = strings.TrimSuffix(remote, ".git")
	return remote
}

// tailFileMaxScanBytes bounds how much of the file's end tailFile reads. Logs
// can grow to gigabytes; reading the whole file to take its tail would OOM the
// worker. The presentation layer truncates far below this anyway.
const tailFileMaxScanBytes = 4 << 20

func tailFile(path string, lines int) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	offset := info.Size() - tailFileMaxScanBytes
	if offset < 0 {
		offset = 0
	}
	if offset > 0 {
		if _, err := file.Seek(offset, io.SeekStart); err != nil {
			return "", err
		}
	}
	data, err := io.ReadAll(io.LimitReader(file, tailFileMaxScanBytes))
	if err != nil {
		return "", err
	}
	if offset > 0 {
		// Drop the partial first line of a mid-file read.
		if nl := strings.IndexByte(string(data), '\n'); nl >= 0 && nl < len(data)-1 {
			data = data[nl+1:]
		}
	}
	parts := strings.Split(string(data), "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return strings.Join(parts, "\n"), nil
}

var secretRedactionPattern = regexp.MustCompile(`(mbx_|github_pat_|ghp_|gho_|ghu_|ghs_|ghr_)[A-Za-z0-9_]+`)

func redactSecrets(s string) string {
	return secretRedactionPattern.ReplaceAllString(s, "[redacted]")
}

// resolveOutputMaxBytes picks the effective byte cap for a tool result: the
// caller's requested size if given, else the tool default — always clamped to
// absoluteOutputMaxBytes so no single tool result at this layer can exceed it.
func resolveOutputMaxBytes(requested, toolDefault int) int {
	limit := toolDefault
	if limit <= 0 {
		limit = defaultCommandOutputMaxBytes
	}
	if requested > 0 {
		limit = requested
	}
	if limit > absoluteOutputMaxBytes {
		return absoluteOutputMaxBytes
	}
	return limit
}

// headTailTruncator keeps the first and last bytes of a stream, dropping the
// middle. It suits unstructured output (bash, git clone/fetch) where the most
// diagnostic content — the final error — lives at the end. Memory is bounded to
// the presentation limit no matter how much the command emits.
type headTailTruncator struct {
	label   string
	hint    string
	headMax int
	tailMax int
	head    []byte
	tail    []byte
	total   int
}

func newHeadTailTruncator(limit int, label, hint string) *headTailTruncator {
	if limit < 2 {
		limit = 2
	}
	return &headTailTruncator{
		label:   label,
		hint:    hint,
		headMax: limit / 2,
		tailMax: limit - limit/2,
	}
}

func (t *headTailTruncator) Write(p []byte) (int, error) {
	n := len(p)
	t.total += n
	if len(t.head) < t.headMax {
		take := t.headMax - len(t.head)
		if take > len(p) {
			take = len(p)
		}
		t.head = append(t.head, p[:take]...)
		p = p[take:]
	}
	if len(p) > 0 {
		t.tail = append(t.tail, p...)
		if len(t.tail) > t.tailMax {
			t.tail = t.tail[len(t.tail)-t.tailMax:]
		}
	}
	return n, nil
}

func (t *headTailTruncator) present() string {
	if t.total <= t.headMax {
		return string(t.head)
	}
	afterHead := t.total - len(t.head)
	if afterHead <= len(t.tail) {
		// Everything past the head still fit in the tail buffer: nothing lost.
		return string(t.head) + string(t.tail)
	}
	omitted := afterHead - len(t.tail)
	return truncationNotice(t.label, omitted, len(t.head), len(t.tail), t.hint) +
		"\n\n" + string(t.head) +
		fmt.Sprintf("\n\n[... %s omitted ...]\n\n", humanBytes(omitted)) + string(t.tail)
}

// capturedTruncator buffers output up to a memory ceiling and defers truncation
// to a format function that can see structure (whole lines, whole diff files).
// It presents from the head, so the ceiling only needs to exceed what we might
// present — bytes past it are never shown anyway.
type capturedTruncator struct {
	ceiling int
	buf     []byte
	total   int
	format  func(raw string, cappedAtCeiling bool) string
}

func (t *capturedTruncator) Write(p []byte) (int, error) {
	t.total += len(p)
	if len(t.buf) < t.ceiling {
		take := t.ceiling - len(t.buf)
		if take > len(p) {
			take = len(p)
		}
		t.buf = append(t.buf, p[:take]...)
	}
	return len(p), nil
}

func (t *capturedTruncator) present() string {
	return t.format(string(t.buf), t.total > t.ceiling)
}

// newLineTruncator keeps whole lines up to the limit — never cutting mid-line —
// and reports how many lines were shown of the total.
func newLineTruncator(limit int, label, hint string) *capturedTruncator {
	return &capturedTruncator{
		ceiling: capturedOutputCeiling,
		format: func(raw string, cappedAtCeiling bool) string {
			return truncateByLines(raw, limit, label, hint, cappedAtCeiling)
		},
	}
}

// newDiffTruncator keeps whole per-file sections of a unified diff up to the
// limit, so the presented text stays a valid, parseable diff.
func newDiffTruncator(limit int, hint string) *capturedTruncator {
	return &capturedTruncator{
		ceiling: capturedOutputCeiling,
		format: func(raw string, cappedAtCeiling bool) string {
			return truncateDiff(raw, limit, hint, cappedAtCeiling)
		},
	}
}

func truncateByLines(raw string, limit int, label, hint string, cappedAtCeiling bool) string {
	if len(raw) <= limit && !cappedAtCeiling {
		return raw
	}
	lines := strings.SplitAfter(raw, "\n")
	// SplitAfter yields a trailing "" when raw ends in "\n"; drop it.
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	var b strings.Builder
	shown := 0
	for _, ln := range lines {
		if shown > 0 && b.Len()+len(ln) > limit {
			break
		}
		b.WriteString(ln)
		shown++
	}
	if shown >= len(lines) && !cappedAtCeiling {
		return raw
	}
	notice := fmt.Sprintf("[%s truncated: showing %d of %s lines", label, shown, countLabel(len(lines), cappedAtCeiling))
	if h := strings.TrimSpace(hint); h != "" {
		notice += " — " + h
	}
	return notice + "]\n\n" + b.String()
}

func truncateDiff(raw string, limit int, hint string, cappedAtCeiling bool) string {
	if len(raw) <= limit && !cappedAtCeiling {
		return raw
	}
	sections := splitDiffSections(raw)
	if len(sections) <= 1 {
		// A single enormous file (or non-standard diff): fall back to head+tail
		// on the bytes so the agent still sees both ends of the change.
		return headTailString(raw, limit, "git diff", hint)
	}
	var b strings.Builder
	shown := 0
	for _, s := range sections {
		if shown > 0 && b.Len()+len(s) > limit {
			break
		}
		b.WriteString(s)
		shown++
	}
	if shown == 0 {
		return headTailString(raw, limit, "git diff", hint)
	}
	if shown >= len(sections) && !cappedAtCeiling {
		return raw
	}
	notice := fmt.Sprintf("[git diff truncated: showing %d of %s files (%s of %s)",
		shown, countLabel(len(sections), cappedAtCeiling), humanBytes(b.Len()), humanBytes(len(raw)))
	if h := strings.TrimSpace(hint); h != "" {
		notice += " — " + h
	}
	return notice + "]\n\n" + b.String()
}

// splitDiffSections splits unified-diff text on "diff --git " boundaries so each
// element is one complete file's diff. Any preamble before the first section is
// dropped (plain `git diff` output has none).
func splitDiffSections(raw string) []string {
	const marker = "diff --git "
	var starts []int
	if strings.HasPrefix(raw, marker) {
		starts = append(starts, 0)
	}
	for i := 0; ; {
		j := strings.Index(raw[i:], "\n"+marker)
		if j < 0 {
			break
		}
		pos := i + j + 1 // index of 'd' in the marker
		starts = append(starts, pos)
		i = pos + len(marker)
	}
	if len(starts) == 0 {
		return nil
	}
	sections := make([]string, 0, len(starts))
	for k, start := range starts {
		end := len(raw)
		if k+1 < len(starts) {
			end = starts[k+1]
		}
		sections = append(sections, raw[start:end])
	}
	return sections
}

// headTailString applies head+tail truncation to an already-captured string.
func headTailString(s string, limit int, label, hint string) string {
	if len(s) <= limit {
		return s
	}
	if limit < 2 {
		limit = 2
	}
	head := limit / 2
	tail := limit - head
	omitted := len(s) - head - tail
	return truncationNotice(label, omitted, head, tail, hint) +
		"\n\n" + s[:head] +
		fmt.Sprintf("\n\n[... %s omitted ...]\n\n", humanBytes(omitted)) + s[len(s)-tail:]
}

// truncationNotice renders the leading one-liner for head+tail truncation. It is
// prepended (not appended) so a downstream token cap trims trailing content
// before this signal.
func truncationNotice(label string, omitted, head, tail int, hint string) string {
	notice := fmt.Sprintf("[%s truncated: %s omitted (kept first %s + last %s)",
		label, humanBytes(omitted), humanBytes(head), humanBytes(tail))
	if h := strings.TrimSpace(hint); h != "" {
		notice += " — " + h
	}
	return notice + "]"
}

func countLabel(n int, capped bool) string {
	if capped {
		return fmt.Sprintf("%d+", n)
	}
	return fmt.Sprintf("%d", n)
}

// fileListEntryOverheadBytes approximates the JSON overhead of one files.list
// entry beyond its path: the keys, dir bool, size, and RFC3339 timestamp.
const fileListEntryOverheadBytes = 96

// estimatedEntryBytes approximates the serialized size of one files.list entry,
// dominated by the (variable-length) path. It only needs to be good enough to
// keep the listing under absoluteOutputMaxBytes.
func estimatedEntryBytes(m map[string]any) int {
	p, _ := m["path"].(string)
	return len(p) + fileListEntryOverheadBytes
}

func humanBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
