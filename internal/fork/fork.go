package fork

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cli/go-gh/v2/pkg/repository"

	"github.com/bwees/spork/internal/git"
)

type GitHub interface {
	Parent(ctx context.Context, repo string) (string, error)
	LatestRelease(ctx context.Context, repo string) (string, error)
	Releases(ctx context.Context, repo string) ([]string, error)
	Dispatch(ctx context.Context, repo, workflow, ref string) error
	LastRunFailed(ctx context.Context, repo, workflow, ref string) (bool, error)
	HasPull(ctx context.Context, repo, branch string) (bool, error)
	OpenPull(ctx context.Context, repo, branch, base, title, body string) error
	ClosePull(ctx context.Context, repo, branch string) error
}

type Fork struct {
	repo   *git.Repo
	github GitHub
	log    io.Writer
}

type Status struct {
	Config  Config
	Lock    Lock
	Latest  Point
	Unsaved []string
}

func New(repo *git.Repo, github GitHub, log io.Writer) *Fork {
	return &Fork{repo: repo, github: github, log: log}
}

func (f *Fork) load() (Config, Lock, error) {
	config, err := read[Config](f.repo.Dir, configFile)
	if err != nil {
		return Config{}, Lock{}, err
	}
	lock, err := read[Lock](f.repo.Dir, lockFile)
	return config, lock, err
}

func (f *Fork) Status(ctx context.Context) (Status, error) {
	config, lock, err := f.load()
	if err != nil {
		return Status{}, err
	}
	if err := f.requireIdle(ctx); err != nil {
		return Status{}, err
	}
	latest, err := f.latest(ctx, config)
	if err != nil {
		return Status{}, err
	}
	stack, err := f.build(ctx, config, lock)
	if err != nil {
		return Status{}, err
	}
	defer f.removeWorktree(ctx)
	files, err := f.snapshot(ctx)
	if err != nil {
		return Status{}, err
	}
	unsaved, err := f.unsaved(ctx, stack, files)
	return Status{Config: config, Lock: lock, Latest: latest, Unsaved: unsaved}, err
}

func (f *Fork) unsaved(ctx context.Context, stack []string, files string) ([]string, error) {
	return f.repo.Lines(ctx, append([]string{"diff-tree", "-r", "--name-only", tip(stack), files}, sources()...)...)
}

func (f *Fork) snapshot(ctx context.Context) (string, error) {
	index, remove, err := f.scratchIndex(ctx, "HEAD")
	if err != nil {
		return "", err
	}
	defer remove()
	if _, err := index.Run(ctx, "add", "--all"); err != nil {
		return "", err
	}
	return index.Run(ctx, "write-tree")
}

func (f *Fork) scratchIndex(ctx context.Context, tree string) (*git.Repo, func(), error) {
	dir, err := os.MkdirTemp("", "spork-index-")
	if err != nil {
		return nil, nil, err
	}
	index := f.repo.With("GIT_INDEX_FILE=" + filepath.Join(dir, "index"))
	if _, err := index.Run(ctx, "read-tree", tree); err != nil {
		return nil, nil, err
	}
	return index, func() { _ = os.RemoveAll(dir) }, nil
}

func (f *Fork) latest(ctx context.Context, config Config) (Point, error) {
	ref, tag := "refs/heads/"+config.Follow, ""
	if !config.followsBranch() {
		var err error
		if tag, err = f.latestTag(ctx, config); err != nil {
			return Point{}, err
		}
		ref = "refs/tags/" + tag
	}
	commit, err := f.fetch(ctx, config, ref)
	return Point{Tag: tag, Commit: commit}, err
}

func (f *Fork) latestTag(ctx context.Context, config Config) (string, error) {
	if config.Follow == followReleases {
		tag, err := f.github.LatestRelease(ctx, config.Upstream)
		if err == nil && tag == "" {
			err = fmt.Errorf("%s has no releases: set `follow` to a branch", config.Upstream)
		}
		return tag, err
	}
	tags, err := f.github.Releases(ctx, config.Upstream)
	if err != nil {
		return "", err
	}
	for _, tag := range tags {
		if matches(config.Follow, tag) {
			return tag, nil
		}
	}
	return "", fmt.Errorf("%s has no recent release that matches %s", config.Upstream, config.Follow)
}

func matches(pattern, tag string) bool {
	parts := strings.Split(pattern, "*")
	rest, ok := strings.CutPrefix(tag, parts[0])
	if !ok {
		return false
	}
	last := len(parts) - 1
	for _, part := range parts[1:last] {
		_, after, found := strings.Cut(rest, part)
		if !found {
			return false
		}
		rest = after
	}
	return strings.HasSuffix(rest, parts[last])
}

func (f *Fork) fetch(ctx context.Context, config Config, ref string) (string, error) {
	const local = "refs/spork/upstream"
	if _, err := f.repo.Run(ctx, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", config.url(), "+"+ref+":"+local); err != nil {
		return "", err
	}
	return f.repo.Run(ctx, "rev-parse", local+"^{commit}")
}

func (f *Fork) originRepo(ctx context.Context) (string, error) {
	url, err := f.repo.Run(ctx, "remote", "get-url", "origin")
	if err != nil {
		return "", err
	}
	origin, err := repository.Parse(url)
	if err != nil {
		return "", err
	}
	return origin.Owner + "/" + origin.Name, nil
}

func (f *Fork) requireClean(ctx context.Context) error {
	changes, err := f.repo.Run(ctx, "status", "--porcelain")
	if err == nil && changes != "" {
		err = fmt.Errorf("commit or stash your changes first")
	}
	return err
}

func sources(paths ...string) []string {
	if len(paths) == 0 {
		paths = []string{":(top)"}
	}
	return slices.Concat([]string{"--"}, paths, []string{":(top,exclude)" + Dir, ":(top,exclude)" + workflowsDir})
}
