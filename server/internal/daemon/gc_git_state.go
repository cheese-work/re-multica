package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/internal/daemon/gitguard"
)

// checkoutGitState classifies the local Git state of a task workdir checkout
// for GC safety decisions. Every uncertain or failing check resolves to
// checkoutStateUnknown (fail-closed) so live or unpushed work is never removed.
type checkoutGitState int

const (
	checkoutStateUnknown checkoutGitState = iota
	checkoutStateDirty
	checkoutStateUnpushed
	checkoutStatePushedUnmerged
	checkoutStateMerged
	checkoutStateUnchanged
)

func (s checkoutGitState) String() string {
	switch s {
	case checkoutStateDirty:
		return "dirty"
	case checkoutStateUnpushed:
		return "unpushed"
	case checkoutStatePushedUnmerged:
		return "pushed_unmerged"
	case checkoutStateMerged:
		return "merged"
	case checkoutStateUnchanged:
		return "unchanged"
	default:
		return "unknown"
	}
}

// isCleanAndPushed reports whether the checkout has a clean working tree and
// no unpushed local commits, making it safe to reclaim and re-checkout later.
func (s checkoutGitState) isCleanAndPushed() bool {
	return s == checkoutStateUnchanged || s == checkoutStateMerged || s == checkoutStatePushedUnmerged
}

type workdirCheckoutInfo struct {
	Path  string
	State checkoutGitState
}

// maxNestedGitScanEntries bounds the filesystem entries one discovery walk
// may visit while looking for repositories that a containing `git status`
// cannot describe. Running out fails closed: the directory is kept.
const maxNestedGitScanEntries = 100_000

var errNestedGitScanLimit = errors.New("nested git scan entry limit reached")

// regenerableCacheDirs are dependency and build caches that a checkout's
// ignored-directory search does not descend into. Package managers and build
// tools recreate them, and they are the largest trees in a typical checkout
// (a JavaScript monorepo's node_modules alone can exceed 150k entries).
var regenerableCacheDirs = buildPatternSet(DefaultGCArtifactPatterns)

// wrapperCacheDirs are the caches skipped while searching non-Git workdir
// directories. Without a .gitignore to confirm it, a generic name such as
// build or out may hold a task's checkouts, so like artifact cleanup this
// search only skips unambiguous cache names.
var wrapperCacheDirs = func() map[string]struct{} {
	dirs := buildPatternSet(DefaultGCArtifactPatterns)
	for name := range ambiguousArtifactPatterns {
		delete(dirs, name)
	}
	return dirs
}()

// taskWorkdirRepos is the result of one discovery pass over <taskDir>/workdir.
type taskWorkdirRepos struct {
	// checkouts are the workdir/<name> repositories GC may reclaim one by one.
	checkouts []workdirCheckoutInfo
	// others are a repository at workdir itself and repositories beneath
	// non-Git directories. Only whole-task removal has to account for them.
	others []workdirCheckoutInfo
	// hasNonCheckoutContent is set by any non-dot workdir entry that is not a
	// checkout, so whole-directory cleanup never discards standalone files
	// placed directly in workdir/.
	hasNonCheckoutContent bool
	// incomplete means discovery stopped early (entry limit, unreadable entry,
	// cancellation), so a repository may be missing from the lists above.
	incomplete bool
}

// allCleanAndPushed reports whether removing the whole workdir loses no Git
// work: discovery finished and every repository it found is clean and pushed.
func (r taskWorkdirRepos) allCleanAndPushed() bool {
	if r.incomplete {
		return false
	}
	for _, list := range [][]workdirCheckoutInfo{r.checkouts, r.others} {
		for _, c := range list {
			if !c.State.isCleanAndPushed() {
				return false
			}
		}
	}
	return true
}

// inspectTaskWorkdirCheckouts classifies the workdir/<name> checkouts that GC
// may reclaim individually.
func inspectTaskWorkdirCheckouts(ctx context.Context, taskDir string) (checkouts []workdirCheckoutInfo, hasNonCheckoutContent bool) {
	r := scanTaskWorkdir(ctx, taskDir, false)
	return r.checkouts, r.hasNonCheckoutContent
}

// inspectTaskWorkdir is the single discovery pass behind removing a whole task
// directory. Besides the workdir/<name> checkouts it inspects a repository at
// workdir itself and repositories beneath wrapper or hidden directories.
func inspectTaskWorkdir(ctx context.Context, taskDir string) taskWorkdirRepos {
	return scanTaskWorkdir(ctx, taskDir, true)
}

func scanTaskWorkdir(ctx context.Context, taskDir string, wholeTask bool) (r taskWorkdirRepos) {
	if ctx.Err() != nil {
		r.incomplete = true
		return r
	}
	if taskDir == "" {
		return r
	}
	workdirPath := filepath.Join(taskDir, "workdir")
	wdInfo, err := os.Lstat(workdirPath)
	if err != nil || wdInfo.Mode()&linkedDirModes != 0 || !wdInfo.IsDir() {
		// A missing workdir holds nothing, and removing a link never touches
		// its target.
		r.incomplete = err != nil && !errors.Is(err, os.ErrNotExist)
		return r
	}
	budget := maxNestedGitScanEntries
	if wholeTask {
		// The general wrapper scan skips .cache. Inspect the designated scratch
		// subtree before removing the whole task, since it can hold a checkout
		// whose state would otherwise be hidden by the scratch ignore file.
		cache := filepath.Join(workdirPath, ".cache")
		if info, err := os.Lstat(cache); err == nil && info.IsDir() && info.Mode()&linkedDirModes == 0 {
			scratch := filepath.Join(workdirPath, taskScratchRelPath)
			if _, err := os.Lstat(scratch); !os.IsNotExist(err) {
				repos, ok := findGitRepos(ctx, scratch, &budget, nil)
				r.incomplete = !ok
				for _, repo := range repos {
					r.others = append(r.others, workdirCheckoutInfo{Path: repo, State: inspectCheckoutGitState(ctx, repo)})
				}
			}
		} else if err != nil && !os.IsNotExist(err) {
			r.incomplete = true
		}
	}
	// A repository at workdir itself accounts for everything below it; its
	// submodules and nested repositories are not separate checkouts.
	if _, err := os.Lstat(filepath.Join(workdirPath, ".git")); err == nil {
		if wholeTask {
			r.others = append(r.others, workdirCheckoutInfo{Path: workdirPath, State: inspectCheckoutGitState(ctx, workdirPath)})
		}
		r.hasNonCheckoutContent = true
		return r
	} else if !errors.Is(err, os.ErrNotExist) {
		r.hasNonCheckoutContent = true
		r.incomplete = true
		return r
	}
	entries, err := os.ReadDir(workdirPath)
	if err != nil {
		r.incomplete = true
		return r
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			r.hasNonCheckoutContent = true
			r.incomplete = true
			return r
		}
		name := entry.Name()
		entryPath := filepath.Join(workdirPath, name)
		info, statErr := os.Lstat(entryPath)
		if statErr == nil && info.Mode()&linkedDirModes == 0 && info.IsDir() {
			if _, gitErr := os.Lstat(filepath.Join(entryPath, ".git")); gitErr == nil {
				r.checkouts = append(r.checkouts, workdirCheckoutInfo{Path: entryPath, State: inspectCheckoutGitState(ctx, entryPath)})
				continue
			}
			if wholeTask {
				repos, ok := findGitRepos(ctx, entryPath, &budget, wrapperCacheDirs)
				r.incomplete = r.incomplete || !ok
				for _, repo := range repos {
					r.others = append(r.others, workdirCheckoutInfo{Path: repo, State: inspectCheckoutGitState(ctx, repo)})
				}
			}
		}
		r.incomplete = r.incomplete || (wholeTask && statErr != nil)
		if !strings.HasPrefix(name, ".") {
			r.hasNonCheckoutContent = true
		}
	}
	return r
}

// findGitRepos walks root for directories holding Git metadata (a `.git`
// directory or file) and returns them without descending into them; each is
// inspected as a repository of its own. Linked directories are not followed:
// removal deletes a link, never its target. Directories named in skipDirs are
// not searched below their own top level. ok is false when the walk did not
// finish (entry budget spent, unreadable directory, cancellation), so callers
// fail closed.
func findGitRepos(ctx context.Context, root string, budget *int, skipDirs map[string]struct{}) (repos []string, ok bool) {
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if walkErr != nil {
			return walkErr
		}
		*budget--
		if *budget < 0 {
			return errNestedGitScanLimit
		}
		if !entry.IsDir() {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&linkedDirModes != 0 {
			return filepath.SkipDir
		}
		if isBareRepo(path) {
			repos = append(repos, path)
			return filepath.SkipDir
		}
		if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
			repos = append(repos, path)
			return filepath.SkipDir
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if _, skip := skipDirs[entry.Name()]; skip {
			return filepath.SkipDir
		}
		return nil
	})
	return repos, err == nil
}

// nestedGitRepos lists the repositories inside repoDir that its own `git
// status` does not fully describe: initialized submodules and embedded
// repositories (gitlinks, mode 160000), whose stash and unpushed commits the
// parent cannot see, and repositories under directories the checkout ignores.
// A repository anywhere else is untracked content and already makes the
// parent dirty.
func nestedGitRepos(ctx context.Context, repoDir string, ignoredDirs []string, budget *int, hasGitlink *bool) ([]string, bool) {
	out, err := runGitGCReadOnlyCommandContext(ctx, repoDir, "ls-files", "--stage", "-z")
	if err != nil {
		return nil, false
	}
	var repos []string
	for _, record := range strings.Split(out, "\x00") {
		meta, rel, found := strings.Cut(record, "\t")
		if !found || !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		if hasGitlink != nil {
			*hasGitlink = true
			return nil, true
		}
		dir := filepath.Join(repoDir, filepath.FromSlash(rel))
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			repos = append(repos, dir)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, false
		}
	}
	for _, rel := range ignoredDirs {
		found, ok := findGitRepos(ctx, filepath.Join(repoDir, filepath.FromSlash(rel)), budget, regenerableCacheDirs)
		if !ok {
			return nil, false
		}
		repos = append(repos, found...)
	}
	return repos, true
}

// inspectCheckoutGitState determines whether repoDir is clean, unchanged,
// merged into the remote default branch, pushed to another remote branch, or
// holding local uncommitted/unpushed work. Repositories nested inside it
// (submodules, repositories in ignored directories) count as part of it. Any
// Git failure, lockfile, ambiguous ref state, or unfinished nested search
// returns checkoutStateUnknown (fail-closed).
func inspectCheckoutGitState(ctx context.Context, repoDir string) checkoutGitState {
	budget := maxNestedGitScanEntries
	return inspectRepoGitState(ctx, filepath.Clean(repoDir), &budget, "")
}

// verifyCheckoutGitState checks origin and the local history that would
// disappear with removalRoot. Use the same check for a dry run.
func verifyCheckoutGitState(ctx context.Context, repoDir, removalRoot string) checkoutGitState {
	budget := maxNestedGitScanEntries
	return inspectRepoGitState(ctx, filepath.Clean(repoDir), &budget, removalRoot)
}

func (r taskWorkdirRepos) verifyForRemoval(ctx context.Context, taskDir string) bool {
	for _, list := range [][]workdirCheckoutInfo{r.checkouts, r.others} {
		for _, c := range list {
			if !verifyCheckoutGitState(ctx, c.Path, taskDir).isCleanAndPushed() {
				return false
			}
		}
	}
	return true
}

// inspectRepoGitState classifies repoDir itself first and searches inside it
// only when that is clean and pushed, so a known dirty or unpushed state is
// never replaced by a nested result and needs no extra scan. budget is shared
// by every nested search below the checkout being classified.
func inspectRepoGitState(ctx context.Context, repoDir string, budget *int, removalRoot string) checkoutGitState {
	return inspectRepoGitStateWithOrigins(ctx, repoDir, budget, removalRoot, nil, nil)
}

func inspectRepoGitStateWithOrigins(ctx context.Context, repoDir string, budget *int, removalRoot string, origins map[string]struct{}, inspection *finishedCheckoutInspection) checkoutGitState {
	var ignoredDirs []string
	state := inspectOwnGitState(ctx, repoDir, &ignoredDirs, removalRoot, origins, inspection)
	if !state.isCleanAndPushed() || inspection != nil {
		return state
	}
	nested, ok := nestedGitRepos(ctx, repoDir, ignoredDirs, budget, nil)
	if !ok {
		return checkoutStateUnknown
	}
	for _, dir := range nested {
		if nestedState := inspectRepoGitStateWithOrigins(ctx, dir, budget, removalRoot, origins, nil); !nestedState.isCleanAndPushed() {
			return nestedState
		}
	}
	return state
}

// inspectOwnGitState classifies repoDir without looking into nested
// repositories, and appends the directories its status reports as ignored to
// ignoredDirs.
func inspectOwnGitState(ctx context.Context, repoDir string, ignoredDirs *[]string, removalRoot string, origins map[string]struct{}, inspection *finishedCheckoutInspection) checkoutGitState {
	if ctx.Err() != nil {
		return checkoutStateUnknown
	}
	info, err := os.Lstat(repoDir)
	if err != nil || info.Mode()&linkedDirModes != 0 || !info.IsDir() {
		return checkoutStateUnknown
	}
	gitMetaInfo, err := os.Lstat(filepath.Join(repoDir, ".git"))
	if err != nil || gitMetaInfo.Mode()&linkedDirModes != 0 {
		return checkoutStateUnknown
	}

	repo, err := gitguard.Resolve(repoDir)
	if err != nil {
		return checkoutStateUnknown
	}
	// A linked worktree shares refs and stash with its main repository. Any
	// other repository, including a submodule whose metadata lives under the
	// parent's .git/modules, loses them together with this directory.
	isIsolated := !repo.Linked || (removalRoot != "" && isPathWithin(removalRoot, repo.CommonDir))
	if checkoutHasActiveOperationOrLock(repo.GitDir) || gitHistoryHasGrafts(repo.CommonDir) {
		return checkoutStateUnknown
	}

	// The status overrides a repository's own submodule ignore settings, but
	// does not look for changes inside submodules: the caller inspects each one
	// as a repository of its own. Ignored directories are listed (not descended into) so nested
	// repositories hidden from this status can be searched afterwards.
	statusOut, err := runGitGCReadOnlyCommandContext(ctx, repoDir, "status", "--porcelain=v1", "-z", "--untracked-files=normal", "--ignored=matching")
	if err != nil {
		return checkoutStateUnknown
	}
	for _, record := range strings.Split(statusOut, "\x00") {
		if record == "" {
			continue
		}
		rel, ignored := strings.CutPrefix(record, "!! ")
		if !ignored {
			return checkoutStateDirty
		}
		if inspection != nil {
			inspection.ignored = true
		} else if origins != nil {
			return checkoutStateDirty
		}
		if strings.HasSuffix(rel, "/") {
			*ignoredDirs = append(*ignoredDirs, rel)
		}
	}

	if inspection != nil {
		if inspection.ignored {
			return checkoutStateDirty
		}
		if _, ok := nestedGitRepos(ctx, repoDir, nil, nil, &inspection.submodule); !ok || inspection.submodule {
			return checkoutStateUnknown
		}
	}

	if isIsolated {
		stashOut, err := runGitGCReadOnlyCommandContext(ctx, repoDir, "stash", "list")
		if err != nil {
			return checkoutStateUnknown
		}
		if strings.TrimSpace(stashOut) != "" {
			return checkoutStateDirty
		}
	}

	headSHA, err := runGitGCReadOnlyCommandContext(ctx, repoDir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || headSHA == "" {
		return checkoutStateUnknown
	}
	headRef, _ := runGitGCReadOnlyCommandContext(ctx, repoDir, "symbolic-ref", "--quiet", "HEAD")
	branch := strings.TrimPrefix(headRef, "refs/heads/")

	baseRef := resolveCheckoutDefaultBaseRef(ctx, repoDir)
	if baseRef == "" {
		return checkoutStateUnknown
	}

	if removalRoot != "" {
		if state := verifyCheckoutHistory(ctx, repo, headSHA, branch, isIsolated, origins); state != checkoutStatePushedUnmerged {
			return state
		}
	} else if isIsolated {
		// Removing an isolated checkout also removes its other local branches.
		if state := isolatedOtherBranchesPushState(ctx, repoDir, branch); state != checkoutStatePushedUnmerged {
			return state
		}
	}

	aheadStr, err := runGitGCReadOnlyCommandContext(ctx, repoDir, "--no-replace-objects", "rev-list", "--count", baseRef+".."+headSHA)
	if err != nil {
		return checkoutStateUnknown
	}
	ahead, err := strconv.Atoi(strings.TrimSpace(aheadStr))
	if err != nil {
		return checkoutStateUnknown
	}

	if ahead == 0 {
		if checkoutHadLocalCommits(ctx, repoDir, branch, baseRef, headSHA) {
			return checkoutStateMerged
		}
		return checkoutStateUnchanged
	}

	if removalRoot != "" {
		return checkoutStatePushedUnmerged
	}
	return classifyOriginPushState(func(args ...string) (string, error) {
		return runGitGCReadOnlyCommandContext(ctx, repoDir, args...)
	}, headSHA)
}

// Git grafts override commit ancestry even when replacement refs are disabled.
func gitHistoryHasGrafts(commonDir string) bool {
	_, err := os.Lstat(filepath.Join(commonDir, "info", "grafts"))
	return !errors.Is(err, os.ErrNotExist)
}

func checkoutHasActiveOperationOrLock(gitDir string) bool {
	for _, name := range []string{
		"index.lock",
		"HEAD.lock",
		"MERGE_HEAD",
		"REBASE_HEAD",
		"CHERRY_PICK_HEAD",
		"REVERT_HEAD",
		"BISECT_LOG",
		"rebase-merge",
		"rebase-apply",
	} {
		if _, err := os.Lstat(filepath.Join(gitDir, name)); err == nil {
			return true
		}
	}
	return false
}

// resolveCheckoutDefaultBaseRef returns the remote-tracking default branch ref
// (e.g. "refs/remotes/origin/main") visible from repoDir, or "" if it cannot
// be determined reliably.
func resolveCheckoutDefaultBaseRef(ctx context.Context, repoDir string) string {
	if ref, err := runGitGCReadOnlyCommandContext(ctx, repoDir, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil && ref != "" {
		if _, verifyErr := runGitGCReadOnlyCommandContext(ctx, repoDir, "rev-parse", "--verify", ref+"^{commit}"); verifyErr == nil {
			return ref
		}
	}
	for _, candidate := range []string{"refs/remotes/origin/main", "refs/remotes/origin/master"} {
		if _, err := runGitGCReadOnlyCommandContext(ctx, repoDir, "rev-parse", "--verify", candidate+"^{commit}"); err == nil {
			return candidate
		}
	}
	if repo, err := gitguard.Resolve(repoDir); err == nil {
		if branch := repo.DefaultBranch(); branch != "" {
			candidate := "refs/remotes/origin/" + branch
			if _, verifyErr := runGitGCReadOnlyCommandContext(ctx, repoDir, "rev-parse", "--verify", candidate+"^{commit}"); verifyErr == nil {
				return candidate
			}
		}
	}
	return ""
}

func isolatedOtherBranchesPushState(ctx context.Context, repoDir, currentBranch string) checkoutGitState {
	out, err := runGitGCReadOnlyCommandContext(ctx, repoDir, "for-each-ref", "--format=%(refname)", "refs/heads/")
	if err != nil {
		return checkoutStateUnknown
	}
	for _, ref := range strings.Split(out, "\n") {
		if ref == "" || ref == "refs/heads/"+currentBranch {
			continue
		}
		state := classifyOriginPushState(func(args ...string) (string, error) {
			return runGitGCReadOnlyCommandContext(ctx, repoDir, args...)
		}, ref)
		if state != checkoutStatePushedUnmerged {
			return state
		}
	}
	return checkoutStatePushedUnmerged
}

// verifyCheckoutHistory treats only currently advertised refs as remote
// evidence. Local tracking refs can outlive a deletion or force push.
func verifyCheckoutHistory(ctx context.Context, repo gitguard.Repo, head, branch string, isolated bool, origins map[string]struct{}) checkoutGitState {
	dir := repo.WorkTree
	runGit := func(args ...string) (string, error) {
		return runGitGCReadOnlyCommandContext(ctx, dir, append([]string{"--no-replace-objects"}, args...)...)
	}
	pass, _ := ctx.Value(gcOriginPassKey{}).(*gcOriginPass)
	if pass == nil {
		pass = newGCOriginPass(nil)
		defer pass.close()
	}
	required, err := checkoutRemovalHistory(runGit, repo, head, isolated)
	if err != nil {
		return pass.record(dir, checkoutStateUnknown, "HEAD, reflog or ORIG_HEAD unreadable")
	}
	url, err := repo.NetworkRemoteURL("origin")
	if err != nil {
		return pass.record(dir, checkoutStateUnknown, "origin unavailable or unsafe")
	}
	if origins != nil {
		if _, allowed := origins[url]; !allowed {
			return checkoutStateUnknown
		}
	}
	snapshot := pass.snapshot(ctx, url, len(head))
	if snapshot.failure != "" {
		return pass.record(dir, checkoutStateUnknown, snapshot.failure)
	}

	args := []string{"for-each-ref", "--format=%(refname) %(objectname) %(symref)"}
	if !isolated {
		args = append(args, "refs/heads", "refs/tags", "refs/stash")
	}
	out, err := runGit(args...)
	if err != nil {
		return pass.record(dir, checkoutStateUnknown, "checkout refs unreadable")
	}
	inherited := map[string]string(nil)
	if isolated {
		if mode, _ := runGit("config", "--local", "--get", "multica.checkout-mode"); mode == "isolated" {
			inherited = pass.cacheRefs(ctx, dir, url)
		}
	}
	var refs, trackingRefs []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 2 {
			return pass.record(dir, checkoutStateUnknown, "checkout refs unreadable")
		}
		ref, oid := fields[0], fields[1]
		if ref == "refs/remotes/origin/HEAD" && len(fields) == 3 && strings.HasPrefix(fields[2], "refs/remotes/origin/") {
			continue // Its target is checked as its own ref.
		}
		if (strings.HasPrefix(ref, "refs/tags/") || strings.HasPrefix(ref, "refs/remotes/origin/")) && inherited[ref] == oid {
			continue // The same named ref and object still exist in the daemon cache.
		}
		if isolated && strings.HasPrefix(ref, "refs/tags/") && snapshot.refs[ref] != oid {
			return pass.record(dir, checkoutStateUnpushed, "unpublished tag")
		}
		if isolated && strings.HasPrefix(ref, "refs/remotes/origin/") {
			if snapshot.refs["refs/heads/"+strings.TrimPrefix(ref, "refs/remotes/origin/")] != oid {
				trackingRefs = append(trackingRefs, ref)
			}
		}
		refs = append(refs, ref)
	}
	if len(trackingRefs) != 0 {
		// Manual updates to remote-tracking refs can point at already published
		// commits. Preserve the ref itself when its reflog records a local update.
		// Fetch, pull and push can advance these refs. Their reflog messages
		// are not proof of publication; the commits still need ancestry proof.
		for _, ref := range trackingRefs {
			action, err := runGit("reflog", "show", "-1", "--format=%H %gs", ref)
			if err != nil {
				return pass.record(dir, checkoutStateUnknown, "tracking reflog unreadable")
			}
			if action == "" {
				continue
			}
			_, action, _ = strings.Cut(action, " ")
			if !strings.HasPrefix(action, "fetch ") && !strings.HasPrefix(action, "fetch:") &&
				!strings.HasPrefix(action, "pull ") && !strings.HasPrefix(action, "pull:") &&
				action != "update by push" && !strings.HasPrefix(action, "clone:") {
				return pass.record(dir, checkoutStateUnpushed, "unpublished tracking ref")
			}
		}
	}
	local := func(input string, args ...string) (string, error) {
		return runGitGCReadOnlyInput(ctx, dir, input, args...)
	}
	commits, err := peelCheckoutRefs(local, refs)
	if err != nil {
		return pass.record(dir, checkoutStateUnknown, "checkout refs unreadable")
	}
	var shared, sharedHead []string
	for i, commit := range commits {
		if isolated {
			if commit == "" {
				return pass.record(dir, checkoutStateUnknown, "ref does not point to a commit")
			}
			required = append(required, commit)
		} else if commit != "" {
			shared = append(shared, commit)
			if refs[i] != "refs/heads/"+branch {
				sharedHead = append(sharedHead, commit)
			}
		}
	}

	prove := func(run func(string, ...string) (string, error), tips []string) checkoutGitState {
		if len(tips) == 0 {
			return checkoutStateUnknown
		}
		if !isolated {
			// Another shared ref can protect HEAD. The current branch may
			// protect its ancestors in the reflog, once HEAD itself is safe.
			headProof := append(append([]string{}, tips...), sharedHead...)
			if state := checkoutHistoryReachability(run, []string{head}, headProof); state != checkoutStatePushedUnmerged {
				return state
			}
		}
		return checkoutHistoryReachability(run, required, append(tips, shared...))
	}

	known, missing, err := splitOriginCommitTips(local, snapshot.advertised)
	if err != nil {
		return pass.record(dir, checkoutStateUnknown, "origin refs unreadable in checkout")
	}
	state := prove(local, known)
	if state != checkoutStatePushedUnmerged && len(missing) != 0 {
		shallow, err := runGit("rev-parse", "--is-shallow-repository")
		if err != nil || shallow != "false" {
			return pass.record(dir, checkoutStateUnknown, "shallow or unreadable history")
		}
		if !snapshot.fetch(ctx, len(head)) {
			return pass.record(dir, checkoutStateUnknown, snapshot.fetchFailure)
		}
		// The snapshot holds the full history of every advertised tip. Without a
		// URL, reading it cannot download anything else. Local refs are no proof
		// here: a required commit that is missing counts as unpublished.
		fetched := func(input string, args ...string) (string, error) {
			return gcOriginProbe{dir: snapshot.dir}.git(ctx, input, args...)
		}
		tips, _, err := splitOriginCommitTips(fetched, snapshot.advertised)
		if err != nil {
			return pass.record(dir, checkoutStateUnknown, "fetched refs unreadable")
		}
		_, absent, err := splitOriginCommitTips(fetched, required)
		if err != nil {
			return pass.record(dir, checkoutStateUnknown, "fetched history unreadable")
		}
		state = checkoutStateUnpushed
		if len(absent) == 0 {
			state = checkoutHistoryReachability(fetched, required, tips)
		}
	}
	switch state {
	case checkoutStateUnknown:
		return pass.record(dir, state, "commit ancestry unavailable")
	case checkoutStateUnpushed:
		return pass.record(dir, state, "unpublished branch, tracking ref or reflog")
	default:
		return pass.record(dir, state, "")
	}
}

// checkoutRemovalHistory collects the private history of this worktree.
// Removing the common directory also destroys the other worktrees' HEAD logs.
func checkoutRemovalHistory(run func(...string) (string, error), repo gitguard.Repo, head string, isolated bool) ([]string, error) {
	required := []string{head}
	headRefs := []string{"HEAD"}
	if isolated {
		worktrees, err := os.ReadDir(filepath.Join(repo.CommonDir, "worktrees"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if repo.Linked {
			headRefs = append(headRefs, "main-worktree/HEAD")
		}
		for _, wt := range worktrees {
			if wt.IsDir() && filepath.Join(repo.CommonDir, "worktrees", wt.Name()) != repo.GitDir {
				headRefs = append(headRefs, "worktrees/"+wt.Name()+"/HEAD")
			}
		}
	}
	for _, ref := range headRefs {
		if ref != "HEAD" {
			tip, err := run("rev-parse", "--verify", ref+"^{commit}")
			if err != nil {
				return nil, err
			}
			required = append(required, tip)
		}
		reflog, err := run("reflog", "show", "--format=%H", ref)
		if err != nil {
			return nil, err
		}
		required = append(required, strings.Fields(reflog)...)
	}
	if isolated {
		branchLogs, err := run("reflog", "show", "--all", "--format=%gD %H")
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(branchLogs, "\n") {
			selector, oid, ok := strings.Cut(line, " ")
			if ok && strings.HasPrefix(selector, "refs/heads/") {
				required = append(required, oid)
			}
		}
	}
	if _, err := os.Lstat(filepath.Join(repo.GitDir, "ORIG_HEAD")); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return nil, err
		}
		origHead, err := run("rev-parse", "--verify", "ORIG_HEAD^{commit}")
		if err != nil {
			return nil, err
		}
		required = append(required, origHead)
	}
	return required, nil
}

// peelCheckoutRefs keeps the input ordering, with empty slots for refs that
// cannot be peeled to commits. Batch mode avoids one guarded Git per ref.
func peelCheckoutRefs(run func(string, ...string) (string, error), refs []string) ([]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	input := strings.Join(refs, "^{commit}\n") + "^{commit}\n"
	out, err := run(input, "--no-replace-objects", "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(out, "\n")
	if len(lines) != len(refs) {
		return nil, errors.New("unexpected checkout ref batch output")
	}
	for i, line := range lines {
		oid, ok := strings.CutSuffix(line, " commit")
		lines[i] = ""
		if ok {
			lines[i] = oid
		}
	}
	return lines, nil
}

func checkoutHistoryReachability(run func(string, ...string) (string, error), required, retained []string) checkoutGitState {
	var input strings.Builder
	for _, oid := range required {
		input.WriteString(oid)
		input.WriteByte('\n')
	}
	// Older Git accepts excluded revisions on stdin, but rejects --not there.
	for _, oid := range retained {
		input.WriteByte('^')
		input.WriteString(oid)
		input.WriteByte('\n')
	}
	out, err := run(input.String(), "--no-replace-objects", "rev-list", "--count", "--max-count=1", "--stdin")
	switch {
	case err != nil:
		return checkoutStateUnknown
	case out == "0":
		return checkoutStatePushedUnmerged
	case out == "1":
		return checkoutStateUnpushed
	default:
		return checkoutStateUnknown
	}
}

// checkoutHadLocalCommits distinguishes a branch whose commits were merged
// into baseRef from an unchanged read-only checkout sitting on an older
// commit of baseRef (or synchronized via pull/merge/rebase without authoring
// new commits).
func checkoutHadLocalCommits(ctx context.Context, repoDir, branch, baseRef, headSHA string) bool {
	// Only inspect the branch's own reflog (never HEAD, which also records
	// detached-HEAD review checkouts) and only match commit/cherry-pick
	// entries so read-only sync operations (pull/merge/rebase) are never
	// misclassified as authored commits.
	if branch != "" {
		out, err := runGitGCReadOnlyCommandContext(ctx, repoDir, "reflog", "show", "--format=%gs", "-n", "50", "refs/heads/"+branch)
		if err == nil && out != "" {
			for _, line := range strings.Split(out, "\n") {
				entry := strings.TrimSpace(line)
				if strings.HasPrefix(entry, "commit") || strings.HasPrefix(entry, "cherry-pick") {
					return true
				}
			}
		}
	}
	// If HEAD is reachable from baseRef (ahead == 0) but differs from baseRef
	// and is NOT on baseRef's first-parent lineage, it was merged as a side
	// branch via a merge commit.
	baseSHA, baseErr := runGitGCReadOnlyCommandContext(ctx, repoDir, "rev-parse", "--verify", baseRef+"^{commit}")
	if baseErr == nil && baseSHA != "" && baseSHA != headSHA {
		firstParentOut, err := runGitGCReadOnlyCommandContext(ctx, repoDir, "rev-list", "--first-parent", headSHA+"^.."+baseRef)
		if err == nil && firstParentOut != "" {
			onFirstParent := false
			for _, line := range strings.Split(firstParentOut, "\n") {
				if strings.TrimSpace(line) == headSHA {
					onFirstParent = true
					break
				}
			}
			if !onFirstParent {
				return true
			}
		}
	}
	return false
}

// classifyOriginPushState uses locally known origin refs as evidence of a
// push. Branch names, configured upstreams and equivalent patches cannot prove
// that a commit is on origin. Stop at the first commit missing from origin.
func classifyOriginPushState(runGit func(args ...string) (string, error), ref string) checkoutGitState {
	out, err := runGit("--no-replace-objects", "rev-list", "--count", "--max-count=1", ref, "--not", "--remotes=origin")
	if err != nil {
		return checkoutStateUnknown
	}
	switch out {
	case "0":
		return checkoutStatePushedUnmerged
	case "1":
		return checkoutStateUnpushed
	default:
		return checkoutStateUnknown
	}
}

func allCheckoutsMatch(checkouts []workdirCheckoutInfo, allowed func(checkoutGitState) bool) bool {
	if len(checkouts) == 0 {
		return false
	}
	for _, c := range checkouts {
		if !allowed(c.State) {
			return false
		}
	}
	return true
}

func anyCheckoutMatches(checkouts []workdirCheckoutInfo, pred func(checkoutGitState) bool) bool {
	for _, c := range checkouts {
		if pred(c.State) {
			return true
		}
	}
	return false
}

// cleanWorkdirCheckouts removes matching checkout directories inside
// `<taskDir>/workdir`, preserving envRoot metadata, logs/, and output/.
// The caller must hold the env-root reservation. Each checkout is re-inspected
// immediately before deletion so concurrent local edits fail closed.
func (d *Daemon) cleanWorkdirCheckouts(ctx context.Context, taskDir string, shouldRemove func(checkoutGitState) bool, dryRun bool) (removed []ManualGCItem, totalBytes int64) {
	if ctx.Err() != nil || taskDir == "" {
		return nil, 0
	}
	absWorkdir, err := filepath.Abs(filepath.Join(taskDir, "workdir"))
	if err != nil {
		return nil, 0
	}
	checkouts, _ := inspectTaskWorkdirCheckouts(ctx, taskDir)
	for _, c := range checkouts {
		if ctx.Err() != nil {
			break
		}
		if !shouldRemove(c.State) {
			continue
		}
		absCheckout, err := filepath.Abs(c.Path)
		if err != nil || !isPathWithin(absWorkdir, absCheckout) || absCheckout == absWorkdir {
			continue
		}
		info, statErr := os.Lstat(absCheckout)
		if statErr != nil || info.Mode()&linkedDirModes != 0 || !info.IsDir() {
			continue
		}
		size, sizeErr := dirSizeContext(ctx, absCheckout)
		if sizeErr != nil {
			continue
		}
		if state := verifyCheckoutGitState(ctx, absCheckout, absCheckout); !shouldRemove(state) {
			continue
		}
		if !dryRun {
			if rmErr := d.removeDirAsyncOrSync(absCheckout); rmErr != nil {
				d.logger.Warn("gc: remove workdir checkout failed", "path", absCheckout, "state", c.State.String(), "error", rmErr)
				continue
			}
			d.logger.Info("gc: removed workdir checkout", "path", absCheckout, "state", c.State.String(), "bytes_reclaimed", size)
		}
		totalBytes += size
		removed = append(removed, ManualGCItem{
			Path:   absCheckout,
			Action: "remove_checkout",
			Reason: "clean " + c.State.String() + " checkout",
			Bytes:  size,
		})
	}
	return removed, totalBytes
}

func taskDirIdleAt(taskDir string, meta *execenv.GCMeta) time.Time {
	if meta != nil && !meta.CompletedAt.IsZero() {
		return meta.CompletedAt
	}
	if info, err := os.Stat(filepath.Join(taskDir, ".gc_meta.json")); err == nil {
		return info.ModTime()
	}
	if info, err := os.Stat(taskDir); err == nil {
		return info.ModTime()
	}
	return time.Now()
}
