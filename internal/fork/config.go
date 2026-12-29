package fork

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/goccy/go-yaml"
)

const (
	Dir            = ".spork"
	workflowsDir   = ".github/workflows"
	configFile     = "config.yaml"
	lockFile       = "lock.yaml"
	intentFile     = "PATCH.md"
	followReleases = "releases"
)

var (
	githubRepo = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
	patchID    = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

type Config struct {
	Upstream string   `yaml:"upstream"`
	Follow   string   `yaml:"follow"`
	Verify   string   `yaml:"verify,omitempty"`
	Release  *Release `yaml:"release,omitempty"`
}

type Release struct {
	Prefix   string `yaml:"prefix,omitempty"`
	Exact    bool   `yaml:"exact,omitempty"`
	Workflow string `yaml:"workflow,omitempty"`
}

type Point struct {
	Tag    string `yaml:"tag,omitempty" json:"tag,omitempty"`
	Commit string `yaml:"commit" json:"commit"`
}

func (p Point) String() string {
	if p.Tag != "" {
		return p.Tag
	}
	return p.Commit[:min(len(p.Commit), 9)]
}

type Lock struct {
	Point   `yaml:",inline"`
	Patches []string `yaml:"patches"`
}

func (c Config) url() string {
	if githubRepo.MatchString(c.Upstream) {
		return "https://github.com/" + c.Upstream + ".git"
	}
	return c.Upstream
}

func (c Config) followsBranch() bool {
	return c.Follow != followReleases && !strings.Contains(c.Follow, "*")
}

func patchFile(root, id string) string {
	return filepath.Join(root, Dir, id, id+".patch")
}

func intentPath(root, id string) string {
	return filepath.Join(root, Dir, id, intentFile)
}

func read[T any](root, name string) (T, error) {
	var value T
	content, err := os.ReadFile(filepath.Join(root, Dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return value, fmt.Errorf("%s/%s does not exist: run `spork init` first", Dir, name)
	}
	if err != nil {
		return value, err
	}
	if err := yaml.UnmarshalWithOptions(content, &value, yaml.Strict()); err != nil {
		return value, fmt.Errorf("%s/%s: %w", Dir, name, err)
	}
	return value, nil
}

func write(root, name string, value any) error {
	content, err := yaml.Marshal(value)
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(root, Dir, name), content)
}

func writeFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, content, 0o644)
}
