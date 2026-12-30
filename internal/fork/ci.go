package fork

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bwees/spork/internal/git"
)

const (
	syncBranch = "spork/sync"
	botName    = "github-actions[bot]"
	botEmail   = "41898282+github-actions[bot]@users.noreply.github.com"
)

type Runner struct {
	Repo   string
	Branch string
	Token  string
}

func (f *Fork) CI(ctx context.Context, runner Runner) error {
	local := f.repo
	f.repo = local.With(
		"GIT_AUTHOR_NAME="+botName, "GIT_AUTHOR_EMAIL="+botEmail,
		"GIT_COMMITTER_NAME="+botName, "GIT_COMMITTER_EMAIL="+botEmail,
	)
	defer func() { f.repo = local }()

	origin := authenticated(f.repo, runner.Token)
	head, err := f.repo.Run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	result, err := f.sync(ctx, true, true)
	var unverified *VerifyError
	if errors.As(err, &unverified) {
		result, err = f.Continue(ctx, false)
	}
	if err != nil {
		return err
	}
	switch {
	case len(result.Conflicts) > 0 || unverified != nil:
		if err := f.propose(ctx, origin, runner, head, result); err != nil {
			return err
		}
		if _, err := f.repo.Run(ctx, "reset", "--quiet", "--keep", head); err != nil {
			return err
		}
	case result.Landed:
		if _, err := origin.Run(ctx, "push", "--quiet", "origin", "HEAD:refs/heads/"+runner.Branch); err != nil {
			return err
		}
		f.logf("synced to %s", result.Point)
		fallthrough
	default:
		if err := f.github.ClosePull(ctx, runner.Repo, syncBranch); err != nil {
			return err
		}
	}
	return f.publish(ctx, origin, runner)
}

func (f *Fork) propose(ctx context.Context, origin *git.Repo, runner Runner, head string, result Result) error {
	config, _, err := f.load()
	if err != nil {
		return err
	}
	open, err := f.github.HasPull(ctx, runner.Repo, syncBranch)
	if err != nil {
		return err
	}
	if open {
		const local = "refs/spork/proposed"
		if _, err := origin.Run(ctx, "fetch", "--quiet", "--no-tags", "origin", "+refs/heads/"+syncBranch+":"+local); err != nil {
			return err
		}
		proposed, err := f.repo.Run(ctx, "log", "-1", "--format=%an %P", local)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(proposed, botName+" "+head) {
			f.logf("left the open pull request as it is, because it has other commits")
			return nil
		}
	}
	if _, err := origin.Run(ctx, "push", "--quiet", "--force", "origin", "HEAD:refs/heads/"+syncBranch); err != nil {
		return err
	}
	title := syncSubject(config, result.Point)
	if err := f.github.OpenPull(ctx, runner.Repo, syncBranch, runner.Branch, title, pullBody(result)); err != nil {
		return err
	}
	f.logf("opened a pull request: %s", title)
	return nil
}

func (f *Fork) publish(ctx context.Context, origin *git.Repo, runner Runner) error {
	config, _, err := f.load()
	if err != nil || config.Release == nil {
		return err
	}
	tag, created, err := f.release(ctx, origin)
	if err != nil {
		return err
	}
	if created {
		f.logf("released %s", tag)
	}
	workflow := config.Release.Workflow
	if workflow == "" {
		return nil
	}
	if !created {
		failed, err := f.github.LastRunFailed(ctx, runner.Repo, workflow, tag)
		if err != nil || !failed {
			return err
		}
		f.logf("started %s again, because it failed on %s", workflow, tag)
	}
	return f.github.Dispatch(ctx, runner.Repo, workflow, tag)
}

func (f *Fork) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(f.log, format+"\n", args...)
}

func (f *Fork) Release(ctx context.Context) (string, bool, error) {
	if err := f.requireClean(ctx); err != nil {
		return "", false, err
	}
	return f.release(ctx, f.repo)
}

func (f *Fork) release(ctx context.Context, origin *git.Repo) (string, bool, error) {
	config, lock, err := f.load()
	if err != nil {
		return "", false, err
	}
	if lock.Tag == "" {
		return "", false, errors.New("a release needs an upstream tag: set `follow` to releases or a tag pattern")
	}
	var settings Release
	if config.Release != nil {
		settings = *config.Release
	}
	patches, err := f.repo.Lines(ctx, "ls-files", "--", Dir+"/**.patch")
	if err != nil {
		return "", false, err
	}
	for _, file := range patches {
		patch, err := os.ReadFile(filepath.Join(f.repo.Dir, file))
		if err != nil {
			return "", false, err
		}
		if strings.Contains(string(patch), "\n+"+conflictMarker) {
			return "", false, fmt.Errorf("%s has conflict markers, so there is no release", file)
		}
	}
	last, next, err := releaseTags(ctx, origin, settings, lock.Tag)
	if err != nil {
		return "", false, err
	}
	if last != "" {
		const released = "refs/spork/released"
		if _, err := origin.Run(ctx, "fetch", "--quiet", "--no-tags", "origin", "+refs/tags/"+last+":"+released); err != nil {
			return "", false, err
		}
		if settings.Exact {
			if _, err := f.repo.Run(ctx, "cat-file", "-e", released+":"+Dir+"/"+lockFile); err != nil {
				return "", false, fmt.Errorf("origin has the upstream tag %s: delete it there, or set `release.prefix`", last)
			}
			return last, false, nil
		}
		same, err := f.repo.Test(ctx, "diff", "--quiet", released, "HEAD", "--", Dir, ":(exclude)"+Dir+"/"+configFile, ":(exclude,glob)"+Dir+"/**/"+intentFile)
		if err != nil || same {
			return last, false, err
		}
	}
	_, err = origin.Run(ctx, "push", "--quiet", "origin", "HEAD:refs/tags/"+next)
	return next, err == nil, err
}

func releaseTags(ctx context.Context, origin *git.Repo, settings Release, upstream string) (last, next string, err error) {
	name := settings.Prefix + upstream
	pattern := name + ".*"
	if settings.Exact {
		pattern = name
	}
	refs, err := origin.Lines(ctx, "ls-remote", "--refs", "--tags", "origin", "refs/tags/"+pattern)
	if err != nil {
		return "", "", err
	}
	if settings.Exact {
		if len(refs) > 0 {
			last = name
		}
		return last, name, nil
	}
	highest := 0
	for _, ref := range refs {
		_, suffix, _ := strings.Cut(ref, "refs/tags/"+name+".")
		if n, err := strconv.Atoi(suffix); err == nil && n > highest {
			highest, last = n, name+"."+suffix
		}
	}
	return last, name + "." + strconv.Itoa(highest+1), nil
}

func authenticated(repo *git.Repo, token string) *git.Repo {
	const header = "http.https://github.com/.extraheader"
	credential := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return repo.With(
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0="+header, "GIT_CONFIG_VALUE_0=",
		"GIT_CONFIG_KEY_1="+header, "GIT_CONFIG_VALUE_1=AUTHORIZATION: basic "+credential,
	)
}

func pullBody(result Result) string {
	var body, saves strings.Builder
	if len(result.Conflicts) == 0 {
		body.WriteString("The patches apply, but `verify` failed. Fix the code on this branch, then save it in the correct patch.\n")
		saves.WriteString("spork save <patch>\n")
	} else {
		body.WriteString("Fix the conflict markers on this branch, then save each patch.\n")
	}
	for _, conflict := range result.Conflicts {
		fmt.Fprintf(&body, "\n`%s` conflicts in:\n\n- `%s`\n", conflict.Patch, strings.Join(conflict.Files, "`\n- `"))
		saves.WriteString("spork save " + conflict.Patch)
		if len(result.Conflicts) > 1 {
			for _, file := range conflict.Files {
				saves.WriteString(" " + shellQuote(file))
			}
		}
		saves.WriteString("\n")
	}
	fmt.Fprintf(&body, "\n```sh\ngit fetch && git switch %s\n# fix the files\n%sgit add -A && git commit -m \"fix: resolve the conflicts\" && git push\n```\n", syncBranch, saves.String())
	return body.String()
}
