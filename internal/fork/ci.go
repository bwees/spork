package fork

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/bwees/spork/internal/git"
)

const (
	issueTitle = "spork needs your help"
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

	result, err := f.Sync(ctx, true)
	if err != nil {
		if issue := f.github.OpenIssue(ctx, runner.Repo, issueTitle, issueBody(err)); issue != nil {
			return errors.Join(err, fmt.Errorf("open an issue: %w", issue))
		}
		_, _ = fmt.Fprintf(f.log, "%v\n\nopened an issue on %s\n", err, runner.Repo)
		return nil
	}
	origin := authenticated(f.repo, runner.Token)
	if result.Landed {
		if _, err := origin.Run(ctx, "push", "--quiet", "origin", "HEAD:refs/heads/"+runner.Branch); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(f.log, "synced to %s\n", result.Point)
	}
	if err := f.github.CloseIssue(ctx, runner.Repo, issueTitle); err != nil {
		_, _ = fmt.Fprintf(f.log, "could not close the issue: %v\n", err)
	}
	config, _, err := f.load()
	if err != nil || config.Release == nil {
		return err
	}
	tag, created, err := f.release(ctx, origin)
	if err != nil || !created {
		return err
	}
	_, _ = fmt.Fprintf(f.log, "released %s\n", tag)
	if config.Release.Workflow == "" {
		return nil
	}
	return f.github.Dispatch(ctx, runner.Repo, config.Release.Workflow, tag)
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
	prefix := lock.Tag + "."
	if config.Release != nil {
		prefix = config.Release.Prefix + prefix
	}
	refs, err := origin.Lines(ctx, "ls-remote", "--refs", "--tags", "origin", "refs/tags/"+prefix+"*")
	if err != nil {
		return "", false, err
	}
	last := 0
	for _, ref := range refs {
		_, name, _ := strings.Cut(ref, "refs/tags/"+prefix)
		if n, err := strconv.Atoi(name); err == nil {
			last = max(last, n)
		}
	}
	if last > 0 {
		tag := prefix + strconv.Itoa(last)
		if _, err := origin.Run(ctx, "fetch", "--quiet", "--no-tags", "origin", "+refs/tags/"+tag+":refs/spork/released"); err != nil {
			return "", false, err
		}
		same, err := f.repo.Test(ctx, "diff", "--quiet", "refs/spork/released", "HEAD", "--", Dir, ":(exclude)"+Dir+"/"+configFile, ":(exclude,glob)"+Dir+"/**/"+intentFile)
		if err != nil || same {
			return tag, false, err
		}
	}
	tag := prefix + strconv.Itoa(last+1)
	_, err = origin.Run(ctx, "push", "--quiet", "origin", "HEAD:refs/tags/"+tag)
	return tag, err == nil, err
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

func issueBody(err error) string {
	var conflict *ConflictError
	var verify *VerifyError
	switch {
	case errors.As(err, &conflict):
		return fmt.Sprintf("`%s` conflicts with upstream %s:\n\n- `%s`\n\n```sh\ngit pull\nspork sync\n# fix the files that spork names\nspork continue\ngit push\n```",
			conflict.Patch, conflict.Point, strings.Join(conflict.Files, "`\n- `"))
	case errors.As(err, &verify):
		return fmt.Sprintf("The patches apply to upstream %s, but `verify` failed.\n\n```sh\ngit pull\nspork sync\nspork continue --no-verify\n# fix the code\nspork save <patch>\ngit commit -a\ngit push\n```", verify.Point)
	default:
		return fmt.Sprintf("The sync failed:\n\n```\n%v\n```", err)
	}
}
