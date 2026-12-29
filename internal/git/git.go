package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type Repo struct {
	Dir string
	env []string
}

func Open(ctx context.Context, dir string) (*Repo, error) {
	root, err := (&Repo{Dir: dir}).Run(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	return &Repo{Dir: root}, nil
}

func (r *Repo) In(dir string) *Repo {
	return &Repo{Dir: dir, env: r.env}
}

func (r *Repo) With(env ...string) *Repo {
	return &Repo{Dir: r.Dir, env: append(append([]string{}, r.env...), env...)}
}

func (r *Repo) Output(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.Dir
	cmd.Env = append(os.Environ(), r.env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return stdout.Bytes(), fmt.Errorf("git %s: %w: %s", args[0], err, detail)
	}
	return stdout.Bytes(), nil
}

func (r *Repo) Run(ctx context.Context, args ...string) (string, error) {
	out, err := r.Output(ctx, args...)
	return strings.TrimSpace(string(out)), err
}

func (r *Repo) Lines(ctx context.Context, args ...string) ([]string, error) {
	out, err := r.Run(ctx, args...)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

func (r *Repo) Test(ctx context.Context, args ...string) (bool, error) {
	_, err := r.Output(ctx, args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}
