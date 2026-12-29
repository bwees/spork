package fork

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

type SaveOptions struct {
	Intent  string
	Commits string
	Paths   []string
}

func (f *Fork) Save(ctx context.Context, id string, options SaveOptions) error {
	if !patchID.MatchString(id) {
		return fmt.Errorf("%q is not a patch name: use lowercase words with hyphens, such as fix-login", id)
	}
	config, lock, err := f.load()
	if err != nil {
		return err
	}
	if err := f.requireIdle(ctx); err != nil {
		return err
	}
	if err := f.requireIntent(id, options.Intent); err != nil {
		return err
	}
	stack, err := f.build(ctx, config, lock)
	if err != nil {
		return err
	}
	want, err := f.edited(ctx, stack, options)
	if err != nil {
		f.removeWorktree(ctx)
		return err
	}
	wt, err := f.worktree()
	if err != nil {
		return err
	}
	edit, err := wt.Run(ctx, "commit-tree", want, "-p", tip(stack), "-m", id)
	if err != nil {
		return err
	}
	if _, err := wt.Run(ctx, "checkout", "--quiet", "--detach", edit); err != nil {
		return err
	}
	if options.Intent != "" {
		if err := writeFile(intentPath(f.repo.Dir, id), []byte(options.Intent+"\n")); err != nil {
			return err
		}
	}
	op := operation{Kind: kindSave, Target: lock.Point, Patches: lock.Patches, Want: want}
	todo := picks(stack)
	if position := slices.Index(lock.Patches, id); position >= 0 {
		todo = slices.Insert(todo, position+1, "fixup "+edit)
	} else {
		op.Patches = append(op.Patches, id)
		todo = append(todo, "pick "+edit)
	}
	_, err = f.start(ctx, op, lock.Commit, todo, false)
	return err
}

func (f *Fork) requireIntent(id, intent string) error {
	if intent != "" {
		return nil
	}
	content, err := os.ReadFile(intentPath(f.repo.Dir, id))
	if err != nil || strings.TrimSpace(string(content)) == "" {
		return fmt.Errorf("say what %s is for with --message, or write %s/%s/%s", id, Dir, id, intentFile)
	}
	return nil
}

func (f *Fork) edited(ctx context.Context, stack []string, options SaveOptions) (string, error) {
	files, err := f.changedTree(ctx, stack, options.Commits)
	if err != nil {
		return "", err
	}
	diff, err := f.repo.Output(ctx, append([]string{"diff-tree", "--patch", "--binary", "--full-index", "--no-ext-diff", "--no-textconv", tip(stack), files}, sources(options.Paths...)...)...)
	if err != nil {
		return "", err
	}
	if len(diff) == 0 {
		return "", errors.New("there is nothing to save")
	}
	index, remove, err := f.scratchIndex(ctx, tip(stack))
	if err != nil {
		return "", err
	}
	defer remove()
	patch, err := os.CreateTemp("", "spork-*.patch")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(patch.Name()) }()
	if _, err := patch.Write(diff); err != nil {
		return "", err
	}
	if err := patch.Close(); err != nil {
		return "", err
	}
	if _, err := index.Run(ctx, "apply", "--cached", "--whitespace=nowarn", patch.Name()); err != nil {
		return "", err
	}
	return index.Run(ctx, "write-tree")
}

func (f *Fork) changedTree(ctx context.Context, stack []string, commits string) (string, error) {
	if commits == "" {
		return f.snapshot(ctx)
	}
	from, to, isRange := strings.Cut(commits, "..")
	if !isRange {
		from, to = commits+"^", commits
	}
	tree, err := f.repo.Run(ctx, "merge-tree", "--write-tree", "--no-messages", "--merge-base="+from, tip(stack), to)
	if err != nil {
		return "", fmt.Errorf("%s does not apply on top of the saved patches: save your commits from oldest to newest: %w", commits, err)
	}
	return tree, nil
}

func (f *Fork) Drop(ctx context.Context, id string, verify bool) (Result, error) {
	config, lock, stack, err := f.prepare(ctx)
	if err != nil {
		return Result{}, err
	}
	position := slices.Index(lock.Patches, id)
	if position < 0 {
		f.removeWorktree(ctx)
		return Result{}, fmt.Errorf("there is no patch %s", id)
	}
	return f.replay(ctx, operation{
		Kind:    kindDrop,
		Subject: fmt.Sprintf("chore: drop %s from %s", id, config.Upstream),
		Target:  lock.Point,
		Patches: slices.Delete(slices.Clone(lock.Patches), position, position+1),
	}, lock, slices.Delete(stack, position+1, position+2), verify)
}

func (f *Fork) Sync(ctx context.Context, verify bool) (Result, error) {
	return f.sync(ctx, verify, false)
}

func (f *Fork) sync(ctx context.Context, verify, keepMarkers bool) (Result, error) {
	config, lock, stack, err := f.prepare(ctx)
	if err != nil {
		return Result{}, err
	}
	latest, err := f.latest(ctx, config)
	if err != nil {
		return Result{}, err
	}
	behind, err := f.repo.Test(ctx, "merge-base", "--is-ancestor", latest.Commit, lock.Commit)
	if err != nil {
		return Result{}, err
	}
	if behind {
		f.removeWorktree(ctx)
		return Result{Point: lock.Point}, nil
	}
	return f.replay(ctx, operation{
		Kind:    kindSync,
		Subject: syncSubject(config, latest),
		Target:  latest,
		Patches: lock.Patches,

		KeepMarkers: keepMarkers,
	}, lock, stack, verify)
}

func syncSubject(config Config, point Point) string {
	return fmt.Sprintf("chore: sync %s to %s", config.Upstream, point)
}

func (f *Fork) prepare(ctx context.Context) (Config, Lock, []string, error) {
	config, lock, err := f.load()
	if err != nil {
		return config, lock, nil, err
	}
	if err := errors.Join(f.requireIdle(ctx), f.requireClean(ctx)); err != nil {
		return config, lock, nil, err
	}
	stack, err := f.build(ctx, config, lock)
	if err != nil {
		return config, lock, nil, err
	}
	unsaved, err := f.unsaved(ctx, stack, "HEAD")
	if err == nil && len(unsaved) > 0 {
		err = fmt.Errorf("no patch has the changes in these files, so nothing was done:\n  %s\n\nSave them with `spork save <patch>`", strings.Join(unsaved, "\n  "))
	}
	if err != nil {
		f.removeWorktree(ctx)
	}
	return config, lock, stack, err
}

func (f *Fork) replay(ctx context.Context, op operation, lock Lock, stack []string, verify bool) (Result, error) {
	head, err := f.repo.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return Result{}, err
	}
	op.Head = head
	return f.start(ctx, op, lock.Commit, picks(stack), verify)
}
