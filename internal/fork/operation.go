package fork

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bwees/spork/internal/git"
)

type kind string

const (
	kindSave kind = "save"
	kindSync kind = "sync"
	kindDrop kind = "drop"
)

const (
	operationFile  = "spork-operation.json"
	todoFile       = "spork-todo"
	conflictMarker = "<<<<<<< "
)

var secretEnv = []string{"GH_TOKEN=", "GITHUB_TOKEN=", "ACTIONS_", "GIT_CONFIG_"}

type operation struct {
	Kind    kind     `json:"kind"`
	Subject string   `json:"subject"`
	Head    string   `json:"head"`
	Target  Point    `json:"target"`
	Patches []string `json:"patches"`
	Want    string   `json:"want,omitempty"`

	KeepMarkers bool       `json:"keepMarkers,omitempty"`
	Conflicts   []Conflict `json:"conflicts,omitempty"`
}

type Conflict struct {
	Patch string   `json:"patch"`
	Files []string `json:"files"`
}

type Result struct {
	Point     Point
	Removed   []string
	Conflicts []Conflict
	Landed    bool
}

type ConflictError struct {
	Patch    string
	Point    Point
	Files    []string
	Worktree string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("%s conflicts on %s:\n  %s\n\nFix the files in %s\nThen run `spork continue`, or `spork abort` to stop.",
		e.Patch, e.Point, strings.Join(e.Files, "\n  "), e.Worktree)
}

type VerifyError struct {
	Point Point
	Cause error
}

func (e *VerifyError) Error() string {
	return fmt.Sprintf("verify failed on %s: %v\n\nRun `spork continue --no-verify` to land it. Then fix the code and run `spork save <patch>`.", e.Point, e.Cause)
}

func (e *VerifyError) Unwrap() error { return e.Cause }

func tip(stack []string) string { return stack[len(stack)-1] }

func (f *Fork) worktree() (*git.Repo, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256([]byte(f.repo.Dir))
	name := fmt.Sprintf("%s-%x", filepath.Base(f.repo.Dir), hash[:6])
	settings := map[string]string{
		"commit.gpgSign":     "false",
		"core.hooksPath":     os.DevNull,
		"submodule.recurse":  "false",
		"rebase.updateRefs":  "false",
		"rebase.autoSquash":  "false",
		"core.commentString": ";",
	}
	env := []string{
		"GIT_AUTHOR_NAME=spork", "GIT_AUTHOR_EMAIL=spork@localhost",
		"GIT_COMMITTER_NAME=spork", "GIT_COMMITTER_EMAIL=spork@localhost",
		"GIT_EDITOR=true",
		fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(settings)),
	}
	i := 0
	for key, value := range settings {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, value))
		i++
	}
	return f.repo.In(filepath.Join(cache, "spork", name)).With(env...), nil
}

func (f *Fork) removeWorktree(ctx context.Context) {
	if wt, err := f.worktree(); err == nil {
		_, _ = f.repo.Run(ctx, "worktree", "remove", "--force", wt.Dir)
		_ = os.RemoveAll(wt.Dir)
		_, _ = f.repo.Run(ctx, "worktree", "prune")
	}
}

func (f *Fork) build(ctx context.Context, config Config, lock Lock) ([]string, error) {
	if ok, _ := f.repo.Test(ctx, "cat-file", "-e", lock.Commit+"^{commit}"); !ok {
		if _, err := f.fetch(ctx, config, lock.Commit); err != nil {
			return nil, err
		}
	}
	f.removeWorktree(ctx)
	wt, err := f.worktree()
	if err != nil {
		return nil, err
	}
	if _, err := f.repo.Run(ctx, "worktree", "add", "--quiet", "--detach", wt.Dir, lock.Commit); err != nil {
		return nil, err
	}
	stack := []string{lock.Commit}
	for _, id := range lock.Patches {
		if _, err := wt.Run(ctx, "apply", "--index", "--whitespace=nowarn", patchFile(f.repo.Dir, id)); err != nil {
			return nil, fmt.Errorf("%s does not apply to its own base %s: %w", id, lock.Point, err)
		}
		if _, err := wt.Run(ctx, "commit", "--quiet", "--allow-empty", "--message", id); err != nil {
			return nil, err
		}
		commit, err := wt.Run(ctx, "rev-parse", "HEAD")
		if err != nil {
			return nil, err
		}
		stack = append(stack, commit)
	}
	return stack, nil
}

func picks(stack []string) []string {
	var todo []string
	for _, commit := range stack[1:] {
		todo = append(todo, "pick "+commit)
	}
	return todo
}

func (f *Fork) start(ctx context.Context, op operation, base string, todo []string, verify bool) (Result, error) {
	wt, err := f.worktree()
	if err != nil {
		return Result{}, err
	}
	if err := f.writeOperation(ctx, op); err != nil {
		return Result{}, err
	}
	if len(todo) == 0 {
		if _, err := wt.Run(ctx, "checkout", "--quiet", "--detach", op.Target.Commit); err != nil {
			return Result{}, err
		}
		return f.finish(ctx, op, verify)
	}
	path, err := f.gitPath(ctx, todoFile)
	if err != nil {
		return Result{}, err
	}
	if err := os.WriteFile(path, []byte(strings.Join(todo, "\n")+"\n"), 0o644); err != nil {
		return Result{}, err
	}
	editor := wt.With("GIT_SEQUENCE_EDITOR=cp " + shellQuote(path))
	_, err = editor.Run(ctx, "rebase", "--interactive", "--empty=keep", "--onto", op.Target.Commit, base)
	return f.advance(ctx, op, err, verify)
}

func (f *Fork) advance(ctx context.Context, op operation, rebase error, verify bool) (Result, error) {
	wt, err := f.worktree()
	if err != nil {
		return Result{}, err
	}
	active, err := rebasing(ctx, wt)
	if err != nil {
		return Result{}, err
	}
	if !active {
		if rebase != nil {
			return Result{}, errors.Join(rebase, f.Abort(ctx))
		}
		return f.finish(ctx, op, verify)
	}
	files, err := wt.Lines(ctx, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return Result{}, err
	}
	if len(files) == 0 {
		return Result{}, fmt.Errorf("the rebase in %s stopped: %w", wt.Dir, rebase)
	}
	patch, err := wt.Run(ctx, "log", "-1", "--format=%s", "REBASE_HEAD")
	if err != nil {
		return Result{}, err
	}
	if op.KeepMarkers {
		op.Conflicts = append(op.Conflicts, Conflict{Patch: patch, Files: files})
		if err := f.writeOperation(ctx, op); err != nil {
			return Result{}, err
		}
		return f.advance(ctx, op, resolved(ctx, wt), verify)
	}
	return Result{}, &ConflictError{Patch: patch, Point: op.Target, Files: files, Worktree: wt.Dir}
}

func (f *Fork) Continue(ctx context.Context, verify bool) (Result, error) {
	op, err := f.readOperation(ctx)
	if err != nil {
		return Result{}, err
	}
	wt, err := f.worktree()
	if err != nil {
		return Result{}, err
	}
	active, err := rebasing(ctx, wt)
	if err != nil {
		return Result{}, err
	}
	if !active {
		return f.finish(ctx, op, verify)
	}
	files, err := wt.Lines(ctx, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return Result{}, err
	}
	for _, file := range files {
		content, err := os.ReadFile(filepath.Join(wt.Dir, file))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Result{}, err
		}
		if strings.Contains("\n"+string(content), "\n"+conflictMarker) {
			return Result{}, fmt.Errorf("%s still has conflict markers", filepath.Join(wt.Dir, file))
		}
	}
	return f.advance(ctx, op, resolved(ctx, wt), verify)
}

func resolved(ctx context.Context, wt *git.Repo) error {
	if _, err := wt.Run(ctx, "add", "--all"); err != nil {
		return err
	}
	_, err := wt.Run(ctx, "rebase", "--continue")
	return err
}

func (f *Fork) Abort(ctx context.Context) error {
	f.removeWorktree(ctx)
	path, err := f.gitPath(ctx, operationFile)
	if err != nil {
		return err
	}
	return os.RemoveAll(path)
}

func (f *Fork) finish(ctx context.Context, op operation, verify bool) (Result, error) {
	wt, err := f.worktree()
	if err != nil {
		return Result{}, err
	}
	diffs, err := patchDiffs(ctx, wt, op)
	if err != nil {
		return Result{}, err
	}
	result := Result{Point: op.Target, Conflicts: op.Conflicts}
	lock := Lock{Point: op.Target, Patches: []string{}}
	for _, id := range op.Patches {
		if len(diffs[id]) > 0 {
			lock.Patches = append(lock.Patches, id)
		} else {
			result.Removed = append(result.Removed, id)
		}
	}
	if op.Kind == kindSave {
		files, err := wt.Lines(ctx, append([]string{"diff-tree", "-r", "--name-only", "HEAD", op.Want}, sources()...)...)
		if err != nil {
			return Result{}, err
		}
		if len(files) > 0 {
			return Result{}, fmt.Errorf("the resolved patches do not build your code, so nothing was saved:\n  %s\n\nRun `spork abort`, then save again", strings.Join(files, "\n  "))
		}
		if err := writePatches(f.repo.Dir, lock, diffs, result.Removed); err != nil {
			return Result{}, err
		}
		return result, f.Abort(ctx)
	}
	if err := f.land(ctx, wt, op, lock, diffs, result.Removed, verify && len(op.Conflicts) == 0); err != nil {
		return Result{}, err
	}
	result.Landed = true
	return result, f.Abort(ctx)
}

func patchDiffs(ctx context.Context, wt *git.Repo, op operation) (map[string][]byte, error) {
	commits, err := wt.Lines(ctx, "log", "--reverse", "--format=%H %s", op.Target.Commit+"..HEAD")
	if err != nil {
		return nil, err
	}
	diffs := map[string][]byte{}
	for _, line := range commits {
		commit, id, _ := strings.Cut(line, " ")
		if _, seen := diffs[id]; seen || !slices.Contains(op.Patches, id) {
			return nil, fmt.Errorf("unexpected commit %q in %s: keep one commit for each patch", line, wt.Dir)
		}
		diff, err := wt.Output(ctx, append([]string{"diff-tree", "--patch", "--binary", "--full-index", "--no-ext-diff", "--no-textconv", commit + "^", commit}, sources()...)...)
		if err != nil {
			return nil, err
		}
		diffs[id] = diff
	}
	return diffs, nil
}

func writePatches(root string, lock Lock, diffs map[string][]byte, removed []string) error {
	for _, id := range lock.Patches {
		if err := writeFile(patchFile(root, id), diffs[id]); err != nil {
			return err
		}
	}
	for _, id := range removed {
		if err := os.RemoveAll(filepath.Dir(patchFile(root, id))); err != nil {
			return err
		}
	}
	return write(root, lockFile, lock)
}

func (f *Fork) land(ctx context.Context, wt *git.Repo, op operation, lock Lock, diffs map[string][]byte, removed []string, verify bool) error {
	if err := f.requireClean(ctx); err != nil {
		return err
	}
	head, err := f.repo.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if head != op.Head {
		return fmt.Errorf("this branch moved after the %s started: run `spork abort`, then start again", op.Kind)
	}
	config, old, err := f.load()
	if err != nil {
		return err
	}
	for _, id := range old.Patches {
		if !slices.Contains(op.Patches, id) {
			removed = append(removed, id)
		}
	}
	tree, err := compose(ctx, wt, op.Head, lock, diffs, removed)
	if err != nil {
		return err
	}
	if verify && config.Verify != "" {
		if err := f.verify(ctx, wt.Dir, config.Verify); err != nil {
			return &VerifyError{Point: op.Target, Cause: err}
		}
	}
	return f.commit(ctx, op, tree)
}

func compose(ctx context.Context, wt *git.Repo, head string, lock Lock, diffs map[string][]byte, removed []string) (string, error) {
	for _, args := range [][]string{
		{"reset", "--quiet", "--hard"},
		{"clean", "--quiet", "--force", "-d"},
		{"rm", "-r", "--quiet", "--force", "--ignore-unmatch", "--", Dir, workflowsDir},
	} {
		if _, err := wt.Run(ctx, args...); err != nil {
			return "", err
		}
	}
	owned, err := wt.Lines(ctx, "ls-tree", "--name-only", head, "--", Dir, workflowsDir)
	if err != nil {
		return "", err
	}
	if _, err := wt.Run(ctx, append([]string{"checkout", "--quiet", head, "--"}, owned...)...); err != nil {
		return "", err
	}
	if err := writePatches(wt.Dir, lock, diffs, removed); err != nil {
		return "", err
	}
	if _, err := wt.Run(ctx, "add", "--all", "--force", "--", Dir); err != nil {
		return "", err
	}
	return wt.Run(ctx, "write-tree")
}

func (f *Fork) verify(ctx context.Context, dir, command string) error {
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = f.log, f.log
	cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return slices.ContainsFunc(secretEnv, func(prefix string) bool { return strings.HasPrefix(entry, prefix) })
	})
	return cmd.Run()
}

func (f *Fork) commit(ctx context.Context, op operation, tree string) error {
	args := []string{"commit-tree", tree, "-p", op.Head, "-m", op.Subject}
	known, err := f.repo.Test(ctx, "merge-base", "--is-ancestor", op.Target.Commit, op.Head)
	if err != nil {
		return err
	}
	if !known {
		args = append(args, "-p", op.Target.Commit)
	}
	if sign, _ := f.repo.Run(ctx, "config", "--type=bool", "commit.gpgSign"); sign == "true" {
		args = append(args, "-S")
	}
	commit, err := f.repo.Run(ctx, args...)
	if err != nil {
		return err
	}
	_, err = f.repo.Run(ctx, "merge", "--quiet", "--ff-only", commit)
	return err
}

func (f *Fork) gitPath(ctx context.Context, name string) (string, error) {
	dir, err := f.repo.Run(ctx, "rev-parse", "--absolute-git-dir")
	return filepath.Join(dir, name), err
}

func (f *Fork) writeOperation(ctx context.Context, op operation) error {
	path, err := f.gitPath(ctx, operationFile)
	if err != nil {
		return err
	}
	content, err := json.Marshal(op)
	if err != nil {
		return err
	}
	return os.WriteFile(path, content, 0o644)
}

func (f *Fork) readOperation(ctx context.Context) (operation, error) {
	path, err := f.gitPath(ctx, operationFile)
	if err != nil {
		return operation{}, err
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return operation{}, errors.New("there is nothing to continue")
	}
	if err != nil {
		return operation{}, err
	}
	var op operation
	return op, json.Unmarshal(content, &op)
}

func (f *Fork) requireIdle(ctx context.Context) error {
	path, err := f.gitPath(ctx, operationFile)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return errors.New("an operation is in progress: run `spork continue` or `spork abort`")
	}
	return nil
}

func rebasing(ctx context.Context, wt *git.Repo) (bool, error) {
	dir, err := wt.Run(ctx, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return false, err
	}
	_, err = os.Stat(filepath.Join(dir, "rebase-merge"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
