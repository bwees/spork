package fork

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bwees/spork/internal/git"
)

const baseCode = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\n"

type fakeGitHub struct {
	latest     string
	pulls      map[string]string
	dispatched []string
	failed     bool
}

func (g *fakeGitHub) Parent(context.Context, string) (string, error)        { return "", nil }
func (g *fakeGitHub) LatestRelease(context.Context, string) (string, error) { return g.latest, nil }
func (g *fakeGitHub) Releases(context.Context, string) ([]string, error) {
	return []string{"v2-beta1", g.latest}, nil
}
func (g *fakeGitHub) Dispatch(_ context.Context, _, workflow, ref string) error {
	g.dispatched = append(g.dispatched, workflow+"@"+ref)
	return nil
}
func (g *fakeGitHub) LastRunFailed(context.Context, string, string, string) (bool, error) {
	return g.failed, nil
}
func (g *fakeGitHub) HasPull(_ context.Context, _, branch string) (bool, error) {
	_, open := g.pulls[branch]
	return open, nil
}
func (g *fakeGitHub) OpenPull(_ context.Context, _, branch, _, title, body string) error {
	g.pulls[branch] = title + "\n" + body
	return nil
}
func (g *fakeGitHub) ClosePull(_ context.Context, _, branch string) error {
	delete(g.pulls, branch)
	return nil
}

type world struct {
	*testing.T
	upstream string
	dir      string
	fork     *Fork
	github   *fakeGitHub
}

func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "spork-test-")
	if err != nil {
		panic(err)
	}
	for key, value := range map[string]string{
		"HOME":                home,
		"XDG_CACHE_HOME":      filepath.Join(home, "cache"),
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_SYSTEM":   os.DevNull,
		"GIT_AUTHOR_NAME":     "Test",
		"GIT_AUTHOR_EMAIL":    "test@example.com",
		"GIT_COMMITTER_NAME":  "Test",
		"GIT_COMMITTER_EMAIL": "test@example.com",
		"GH_TOKEN":            "secret",
	} {
		if err := os.Setenv(key, value); err != nil {
			panic(err)
		}
	}
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}

func newWorld(t *testing.T) *world {
	t.Helper()
	t.Parallel()
	home := t.TempDir()
	w := &world{T: t, upstream: filepath.Join(home, "upstream"), dir: filepath.Join(home, "my fork"), github: &fakeGitHub{pulls: map[string]string{}}}

	w.git(home, "init", "--quiet", "--initial-branch=main", w.upstream)
	w.write(w.upstream, "code.txt", baseCode)
	w.write(w.upstream, "other.txt", "other\n")
	w.write(w.upstream, ".gitignore", "*.patch\n")
	w.write(w.upstream, ".github/workflows/ci.yml", "upstream: 1\n")
	w.release("v1")

	origin := filepath.Join(home, "origin.git")
	w.git(home, "clone", "--quiet", "--bare", w.upstream, origin)
	w.git(home, "clone", "--quiet", origin, w.dir)
	repo, err := git.Open(t.Context(), w.dir)
	w.ok(err)
	w.fork = New(repo, w.github, t.Output())
	w.ok(w.fork.Init(t.Context(), InitOptions{Upstream: w.upstream, Version: "v0"}))
	w.commitAll()
	return w
}

func (w *world) ok(err error) {
	w.Helper()
	if err != nil {
		w.Fatal(err)
	}
}

func (w *world) git(dir string, args ...string) string {
	w.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *world) write(dir, name, content string) {
	w.Helper()
	w.ok(writeFile(filepath.Join(dir, name), []byte(content)))
}

func (w *world) edit(dir, from, to string) {
	w.Helper()
	w.write(dir, "code.txt", strings.Replace(w.read(dir, "code.txt"), from, to, 1))
}

func (w *world) read(dir, name string) string {
	w.Helper()
	content, err := os.ReadFile(filepath.Join(dir, name))
	w.ok(err)
	return string(content)
}

func (w *world) release(tag string) {
	w.Helper()
	w.git(w.upstream, "add", "--all")
	w.git(w.upstream, "commit", "--quiet", "--allow-empty", "--message", tag)
	w.git(w.upstream, "tag", tag)
	w.github.latest = tag
}

func (w *world) commitAll() {
	w.Helper()
	w.git(w.dir, "add", "--all", "--force")
	w.git(w.dir, "commit", "--quiet", "--message", "fork change")
}

func (w *world) save(id string, options SaveOptions) {
	w.Helper()
	options.Intent = "why " + id
	w.ok(w.fork.Save(w.Context(), id, options))
	w.commitAll()
}

func (w *world) lock() Lock {
	w.Helper()
	_, lock, err := w.fork.load()
	w.ok(err)
	return lock
}

func (w *world) wantCode(want string) {
	w.Helper()
	if got := w.read(w.dir, "code.txt"); got != want {
		w.Fatalf("code.txt:\n%s\nwant:\n%s", got, want)
	}
}

func (w *world) wantPatches(want ...string) {
	w.Helper()
	if got := w.lock().Patches; !slices.Equal(got, want) {
		w.Fatalf("patches %v, want %v", got, want)
	}
}

func (w *world) wantConflict(err error, patch string) *ConflictError {
	w.Helper()
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Patch != patch {
		w.Fatalf("error %v, want a conflict in %s", err, patch)
	}
	return conflict
}

func (w *world) configure(change func(*Config)) {
	w.Helper()
	config, _, err := w.fork.load()
	w.ok(err)
	change(&config)
	w.ok(write(w.dir, configFile, config))
	w.commitAll()
}

func TestSyncMovesPatchesToTheLatestRelease(t *testing.T) {
	w := newWorld(t)
	w.edit(w.dir, "two\n", "two mine\n")
	w.save("second-line", SaveOptions{})
	w.write(w.dir, ".github/workflows/ci.yml", "mine: 1\n")
	w.commitAll()
	w.configure(func(c *Config) {
		c.Verify = `test -z "$GH_TOKEN" && grep -q "two mine" code.txt && grep -q NINE code.txt`
	})

	w.edit(w.upstream, "nine", "NINE")
	w.write(w.upstream, ".github/workflows/ci.yml", "upstream: 2\n")
	w.release("v2")
	result, err := w.fork.Sync(t.Context(), true)
	w.ok(err)

	if !result.Landed || w.lock().Tag != "v2" {
		t.Fatalf("result %+v, lock %+v", result, w.lock())
	}
	w.wantCode(strings.NewReplacer("two", "two mine", "nine", "NINE").Replace(baseCode))
	if got := w.read(w.dir, ".github/workflows/ci.yml"); got != "mine: 1\n" {
		t.Fatalf("the fork's workflow changed: %s", got)
	}
	if got := w.git(w.dir, "status", "--porcelain"); got != "" {
		t.Fatalf("the fork is not clean: %s", got)
	}
	w.git(w.dir, "merge-base", "--is-ancestor", w.lock().Commit, "HEAD")

	result, err = w.fork.Sync(t.Context(), true)
	if err != nil || result.Landed {
		t.Fatalf("second sync: %+v, %v", result, err)
	}
}

func TestSyncStopsOnAConflictAndContinues(t *testing.T) {
	w := newWorld(t)
	w.edit(w.dir, "two\n", "two mine\n")
	w.save("second-line", SaveOptions{})
	w.edit(w.upstream, "two\n", "two theirs\n")
	w.release("v2")

	_, err := w.fork.Sync(t.Context(), true)
	conflict := w.wantConflict(err, "second-line")
	if !slices.Equal(conflict.Files, []string{"code.txt"}) {
		t.Fatalf("files %v", conflict.Files)
	}
	if _, err := w.fork.Continue(t.Context(), true); err == nil || !strings.Contains(err.Error(), "conflict markers") {
		t.Fatalf("continue accepted conflict markers: %v", err)
	}
	merged := strings.Replace(baseCode, "two", "two theirs and mine", 1)
	w.write(conflict.Worktree, "code.txt", merged)
	_, err = w.fork.Continue(t.Context(), true)
	w.ok(err)
	w.wantCode(merged)

	_, err = w.fork.Status(t.Context())
	w.ok(err)
}

func TestSyncRemovesAPatchThatUpstreamHas(t *testing.T) {
	w := newWorld(t)
	w.edit(w.dir, "two\n", "two mine\n")
	w.save("second-line", SaveOptions{})
	w.edit(w.dir, "nine\n", "nine mine\n")
	w.save("last-line", SaveOptions{})
	w.edit(w.upstream, "two\n", "two mine\n")
	w.release("v2")

	result, err := w.fork.Sync(t.Context(), true)
	w.ok(err)
	if !slices.Equal(result.Removed, []string{"second-line"}) {
		t.Fatalf("removed %v", result.Removed)
	}
	w.wantPatches("last-line")
	if _, err := os.Stat(filepath.Join(w.dir, Dir, "second-line")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the removed patch still has a folder: %v", err)
	}
}

func TestSyncRefusesChangesThatNoPatchHas(t *testing.T) {
	w := newWorld(t)
	w.edit(w.dir, "two\n", "two mine\n")
	w.commitAll()
	w.edit(w.upstream, "nine\n", "NINE\n")
	w.release("v2")

	_, err := w.fork.Sync(t.Context(), true)
	if err == nil || !strings.Contains(err.Error(), "code.txt") {
		t.Fatalf("error %v", err)
	}
	w.wantCode(strings.Replace(baseCode, "two", "two mine", 1))
}

func TestAFailedVerifyDoesNotLandUntilNoVerify(t *testing.T) {
	w := newWorld(t)
	w.configure(func(c *Config) { c.Verify = "touch junk && false" })
	w.edit(w.upstream, "nine\n", "NINE\n")
	w.release("v2")

	_, err := w.fork.Sync(t.Context(), true)
	var failed *VerifyError
	if !errors.As(err, &failed) || w.lock().Tag != "v1" {
		t.Fatalf("error %v, lock %+v", err, w.lock())
	}
	_, err = w.fork.Continue(t.Context(), false)
	w.ok(err)
	w.wantCode(strings.Replace(baseCode, "nine", "NINE", 1))
	if _, err := os.Stat(filepath.Join(w.dir, "junk")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a file that verify wrote was committed")
	}
}

func TestSavePutsAnEditInAnEarlierPatch(t *testing.T) {
	w := newWorld(t)
	w.edit(w.dir, "two\n", "two mine\n")
	w.save("second-line", SaveOptions{})
	w.edit(w.dir, "two mine\n", "two mine, later\n")
	w.save("later", SaveOptions{})

	w.edit(w.dir, "nine\n", "nine mine\n")
	w.save("second-line", SaveOptions{})
	if patch := w.read(w.dir, ".spork/second-line/second-line.patch"); !strings.Contains(patch, "+nine mine") || strings.Contains(patch, "later") {
		t.Fatalf("patch:\n%s", patch)
	}

	edited := strings.Replace(w.read(w.dir, "code.txt"), "two mine, later", "2 mine, later", 1)
	w.write(w.dir, "code.txt", edited)
	conflict := w.wantConflict(w.fork.Save(t.Context(), "second-line", SaveOptions{}), "second-line")
	w.write(conflict.Worktree, "code.txt", strings.Replace(edited, ", later", "", 1))
	_, err := w.fork.Continue(t.Context(), true)
	conflict = w.wantConflict(err, "later")
	w.write(conflict.Worktree, "code.txt", edited)
	_, err = w.fork.Continue(t.Context(), true)
	w.ok(err)
	w.wantPatches("second-line", "later")
	w.wantCode(edited)
}

func TestSaveSplitsChangesByCommitAndByPath(t *testing.T) {
	w := newWorld(t)
	w.edit(w.dir, "two\n", "two mine\n")
	w.commitAll()
	w.edit(w.dir, "nine\n", "nine mine\n")
	w.commitAll()
	w.write(w.dir, "other.txt", "other mine\n")
	w.write(w.dir, "new.bin", "\x00\x01")

	w.ok(w.fork.Save(t.Context(), "first", SaveOptions{Intent: "why", Commits: "HEAD~1"}))
	w.ok(w.fork.Save(t.Context(), "other", SaveOptions{Intent: "why", Paths: []string{"other.txt"}}))
	status, err := w.fork.Status(t.Context())
	w.ok(err)
	if !slices.Equal(status.Unsaved, []string{"code.txt", "new.bin"}) {
		t.Fatalf("unsaved %v", status.Unsaved)
	}
	w.save("rest", SaveOptions{})
	w.wantPatches("first", "other", "rest")
	if patch := w.read(w.dir, ".spork/first/first.patch"); strings.Contains(patch, "+nine mine") {
		t.Fatalf("the first patch has the second commit:\n%s", patch)
	}
}

func TestDropRemovesThePatchAndItsChanges(t *testing.T) {
	w := newWorld(t)
	w.edit(w.dir, "two\n", "two mine\n")
	w.save("second-line", SaveOptions{})
	w.edit(w.dir, "nine\n", "nine mine\n")
	w.save("last-line", SaveOptions{})

	_, err := w.fork.Drop(t.Context(), "second-line", true)
	w.ok(err)
	w.wantPatches("last-line")
	w.wantCode(strings.Replace(baseCode, "nine", "nine mine", 1))
	if _, err := os.Stat(filepath.Join(w.dir, Dir, "second-line")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the dropped patch still has a folder: %v", err)
	}
}

func (w *world) ci() {
	w.Helper()
	w.ok(w.fork.CI(w.Context(), Runner{Repo: "me/fork", Branch: "main", Token: "token"}))
}

func (w *world) remote(branch string) string {
	w.Helper()
	commit, _, _ := strings.Cut(w.git(w.dir, "ls-remote", "origin", "refs/heads/"+branch), "\t")
	return commit
}

func TestCIPushesACleanSyncAndReleasesEachChangeOnce(t *testing.T) {
	w := newWorld(t)
	w.configure(func(c *Config) { c.Release = &Release{Prefix: "mac-", Workflow: "release.yml"} })
	w.edit(w.dir, "two\n", "two mine\n")
	w.save("second-line", SaveOptions{})
	w.git(w.dir, "push", "--quiet", "origin", "main")

	w.ci()
	w.ci()
	w.edit(w.dir, "two mine\n", "two mine again\n")
	w.save("second-line", SaveOptions{})
	w.ci()
	w.edit(w.upstream, "nine\n", "NINE\n")
	w.release("v2")
	w.ci()
	want := []string{"release.yml@mac-v1.1", "release.yml@mac-v1.2", "release.yml@mac-v2.1"}
	if !slices.Equal(w.github.dispatched, want) {
		t.Fatalf("dispatched %v", w.github.dispatched)
	}
	if w.git(w.dir, "rev-parse", "HEAD") != w.remote("main") {
		t.Fatal("the sync was not pushed")
	}
}

func TestCIStartsAFailedReleaseWorkflowAgain(t *testing.T) {
	w := newWorld(t)
	w.configure(func(c *Config) { c.Release = &Release{Workflow: "release.yml"} })
	w.edit(w.dir, "two\n", "two mine\n")
	w.save("second-line", SaveOptions{})
	w.git(w.dir, "push", "--quiet", "origin", "main")

	w.ci()
	w.github.failed = true
	w.ci()
	want := []string{"release.yml@v1.1", "release.yml@v1.1"}
	if !slices.Equal(w.github.dispatched, want) {
		t.Fatalf("dispatched %v", w.github.dispatched)
	}
}

func TestAnExactReleaseUsesTheUpstreamTagOnce(t *testing.T) {
	w := newWorld(t)
	w.configure(func(c *Config) { c.Release = &Release{Exact: true} })
	if _, _, err := w.fork.Release(t.Context()); err == nil || !strings.Contains(err.Error(), "upstream tag v1") {
		t.Fatalf("error %v, want a refusal to use the tag of upstream", err)
	}
	w.git(w.dir, "push", "--quiet", "origin", ":refs/tags/v1")

	for _, want := range []bool{true, false} {
		tag, created, err := w.fork.Release(t.Context())
		if err != nil || tag != "v1" || created != want {
			t.Fatalf("released %s, created %v, error %v, want created %v", tag, created, err, want)
		}
		if created {
			w.edit(w.dir, "two\n", "two mine\n")
			w.save("second-line", SaveOptions{})
		}
	}
}

func TestCIProposesAConflictAsAPullRequest(t *testing.T) {
	w := newWorld(t)
	w.edit(w.dir, "two\n", "two mine\n")
	w.save("second-line", SaveOptions{})
	w.git(w.dir, "push", "--quiet", "origin", "main")
	main := w.remote("main")
	w.edit(w.upstream, "two\n", "two theirs\n")
	w.release("v2")

	w.ci()
	if body := w.github.pulls[syncBranch]; !strings.Contains(body, "to v2") || !strings.Contains(body, "- `code.txt`") {
		t.Fatalf("pull request %q", body)
	}
	if w.remote("main") != main || w.git(w.dir, "rev-parse", "HEAD") != main {
		t.Fatal("the conflict reached main")
	}
	w.release("v3-empty")
	w.ci()
	if !strings.Contains(w.github.pulls[syncBranch], "to v3-empty") {
		t.Fatal("the pull request did not move to the new release")
	}

	w.git(w.dir, "fetch", "--quiet", "origin")
	w.git(w.dir, "switch", "--quiet", syncBranch)
	if _, _, err := w.fork.Release(t.Context()); err == nil || !strings.Contains(err.Error(), "conflict markers") {
		t.Fatalf("released conflict markers: %v", err)
	}
	merged := strings.Replace(baseCode, "two", "two theirs and mine", 1)
	w.write(w.dir, "code.txt", merged)
	w.save("second-line", SaveOptions{})
	w.git(w.dir, "push", "--quiet")
	fixed := w.remote(syncBranch)
	w.git(w.dir, "switch", "--quiet", "main")
	w.ci()
	if w.remote(syncBranch) != fixed {
		t.Fatal("the fix was overwritten")
	}

	w.git(w.dir, "merge", "--quiet", "--squash", "origin/"+syncBranch)
	w.commitAll()
	w.ci()
	w.wantCode(merged)
	if len(w.github.pulls) != 0 {
		t.Fatal("the pull request is still open")
	}
}

func TestCIProposesAFailedVerifyAsAPullRequest(t *testing.T) {
	w := newWorld(t)
	w.configure(func(c *Config) { c.Verify = "false" })
	w.edit(w.upstream, "nine\n", "NINE\n")
	w.release("v2")

	w.ci()
	if body := w.github.pulls[syncBranch]; !strings.Contains(body, "`verify` failed") {
		t.Fatalf("pull request %q", body)
	}
}

func TestInitFindsTheReleaseThatTheForkIsBuiltOn(t *testing.T) {
	w := newWorld(t)
	w.git(w.upstream, "checkout", "--quiet", "-b", "release-1")
	w.edit(w.upstream, "nine\n", "NINE\n")
	w.release("v1.1")
	w.git(w.dir, "fetch", "--quiet", w.upstream, "refs/tags/v1.1")
	w.git(w.dir, "checkout", "--quiet", "-B", "setup", "FETCH_HEAD")
	w.git(w.upstream, "checkout", "--quiet", "main")

	w.ok(w.fork.Init(t.Context(), InitOptions{Upstream: w.upstream, Version: "v0"}))
	if got := w.read(w.dir, workflowFile); !strings.Contains(got, "branches: [main]") {
		t.Fatalf("workflow:\n%s", got)
	}
	if got := w.lock().Tag; got != "v1.1" {
		t.Fatalf("base %s, want v1.1", got)
	}
}

func TestMatches(t *testing.T) {
	for _, c := range []struct {
		pattern, tag string
		want         bool
	}{
		{"v*-beta*", "v1.2-beta3", true},
		{"v*-beta*", "v1.2", false},
		{"v*", "mac-v1", false},
		{"*-lts", "v2-lts", true},
	} {
		if got := matches(c.pattern, c.tag); got != c.want {
			t.Errorf("matches(%q, %q) = %v", c.pattern, c.tag, got)
		}
	}
}
