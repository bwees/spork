package fork

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const workflowFile = workflowsDir + "/spork.yml"

//go:embed workflow.yml
var workflowTemplate string

type InitOptions struct {
	Upstream string
	Follow   string
	Base     string
	Verify   string
	Version  string
}

func (f *Fork) Init(ctx context.Context, options InitOptions) error {
	if _, err := os.Stat(filepath.Join(f.repo.Dir, Dir, configFile)); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s/%s exists already", Dir, configFile)
	}
	config := Config{Upstream: options.Upstream, Follow: options.Follow, Verify: options.Verify}
	if err := f.detect(ctx, &config); err != nil {
		return err
	}
	base, err := f.findBase(ctx, config, options.Base)
	if err != nil {
		return err
	}
	branch, err := f.repo.Run(ctx, "branch", "--show-current")
	if err != nil {
		return err
	}
	if err := write(f.repo.Dir, configFile, config); err != nil {
		return err
	}
	if err := write(f.repo.Dir, lockFile, Lock{Point: base, Patches: []string{}}); err != nil {
		return err
	}
	workflow := strings.NewReplacer("{{branch}}", branch, "{{version}}", options.Version).Replace(workflowTemplate)
	return writeFile(filepath.Join(f.repo.Dir, workflowFile), []byte(workflow))
}

func (f *Fork) detect(ctx context.Context, config *Config) error {
	if config.Upstream == "" {
		origin, err := f.originRepo(ctx)
		if err != nil {
			return err
		}
		if config.Upstream, err = f.github.Parent(ctx, origin); err != nil {
			return err
		}
		if config.Upstream == "" {
			return fmt.Errorf("%s is not a GitHub fork: name its upstream with `spork init <owner/repo>`", origin)
		}
	}
	if config.Follow != "" {
		return nil
	}
	latest, err := f.github.LatestRelease(ctx, config.Upstream)
	if err != nil {
		return err
	}
	if latest != "" {
		config.Follow = followReleases
		return nil
	}
	config.Follow, err = f.defaultBranch(ctx, *config)
	return err
}

func (f *Fork) defaultBranch(ctx context.Context, config Config) (string, error) {
	head, err := f.repo.Run(ctx, "ls-remote", "--symref", config.url(), "HEAD")
	if err != nil {
		return "", err
	}
	ref, _, _ := strings.Cut(strings.TrimPrefix(head, "ref: refs/heads/"), "\t")
	return ref, nil
}

func (f *Fork) findBase(ctx context.Context, config Config, ref string) (Point, error) {
	const localTags = "refs/spork/tags/"
	if _, err := f.repo.Run(ctx, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", config.url(), "+refs/tags/*:"+localTags+"*"); err != nil {
		return Point{}, err
	}
	if ref != "" {
		if commit, err := f.repo.Run(ctx, "rev-parse", "--verify", "--quiet", localTags+ref+"^{commit}"); err == nil {
			return Point{Tag: ref, Commit: commit}, nil
		}
		commit, err := f.repo.Run(ctx, "rev-parse", ref+"^{commit}")
		return Point{Commit: commit}, err
	}
	branch, err := f.defaultBranch(ctx, config)
	if err != nil {
		return Point{}, err
	}
	head, err := f.fetch(ctx, config, "refs/heads/"+branch)
	if err != nil {
		return Point{}, err
	}
	shared, err := f.repo.Run(ctx, "merge-base", "HEAD", head)
	if err != nil {
		return Point{}, fmt.Errorf("this branch shares no history with %s: %w", config.Upstream, err)
	}
	tag, err := f.repo.Run(ctx, "for-each-ref", "--merged=HEAD", "--sort=-creatordate", "--count=1", "--format=%(refname)", localTags)
	if err != nil || tag == "" {
		return Point{Commit: shared}, err
	}
	fromTag, err := f.commitsSince(ctx, tag)
	if err != nil {
		return Point{}, err
	}
	fromShared, err := f.commitsSince(ctx, shared)
	if err != nil || fromShared < fromTag {
		return Point{Commit: shared}, err
	}
	commit, err := f.repo.Run(ctx, "rev-parse", tag+"^{commit}")
	return Point{Tag: strings.TrimPrefix(tag, localTags), Commit: commit}, err
}

func (f *Fork) commitsSince(ctx context.Context, ref string) (int, error) {
	count, err := f.repo.Run(ctx, "rev-list", "--count", ref+"..HEAD")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(count)
}
