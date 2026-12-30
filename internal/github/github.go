package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/cli/go-gh/v2/pkg/api"
)

type Client struct{}

type release struct {
	TagName string `json:"tag_name"`
	Draft   bool   `json:"draft"`
}

const failure = "failure"

type workflowRuns struct {
	Runs []struct {
		Conclusion string `json:"conclusion"`
	} `json:"workflow_runs"`
}

type pull struct {
	Number int `json:"number"`
}

func (Client) Parent(ctx context.Context, repo string) (string, error) {
	var found struct {
		Parent struct {
			FullName string `json:"full_name"`
		} `json:"parent"`
	}
	err := call(ctx, http.MethodGet, "repos/"+repo, nil, &found)
	return found.Parent.FullName, err
}

func (Client) LatestRelease(ctx context.Context, repo string) (string, error) {
	var latest release
	err := call(ctx, http.MethodGet, "repos/"+repo+"/releases/latest", nil, &latest)
	var failed *api.HTTPError
	if errors.As(err, &failed) && failed.StatusCode == http.StatusNotFound {
		return "", nil
	}
	return latest.TagName, err
}

func (Client) Releases(ctx context.Context, repo string) ([]string, error) {
	var releases []release
	err := call(ctx, http.MethodGet, "repos/"+repo+"/releases?per_page=100", nil, &releases)
	var tags []string
	for _, r := range releases {
		if !r.Draft {
			tags = append(tags, r.TagName)
		}
	}
	return tags, err
}

func (Client) Dispatch(ctx context.Context, repo, workflow, ref string) error {
	path := fmt.Sprintf("repos/%s/actions/workflows/%s/dispatches", repo, workflow)
	return call(ctx, http.MethodPost, path, map[string]string{"ref": ref}, nil)
}

func (Client) LastRunFailed(ctx context.Context, repo, workflow, ref string) (bool, error) {
	query := url.Values{"branch": {ref}, "per_page": {"1"}}
	path := fmt.Sprintf("repos/%s/actions/workflows/%s/runs?%s", repo, workflow, query.Encode())
	var last workflowRuns
	err := call(ctx, http.MethodGet, path, nil, &last)
	return len(last.Runs) > 0 && last.Runs[0].Conclusion == failure, err
}

func (Client) HasPull(ctx context.Context, repo, branch string) (bool, error) {
	open, err := findPull(ctx, repo, branch)
	return open != nil, err
}

func (Client) OpenPull(ctx context.Context, repo, branch, base, title, body string) error {
	open, err := findPull(ctx, repo, branch)
	if err != nil {
		return err
	}
	content := map[string]any{"title": title, "body": body, "base": base}
	if open != nil {
		return call(ctx, http.MethodPatch, pullPath(repo, open), content, nil)
	}
	content["head"], content["draft"] = branch, true
	return call(ctx, http.MethodPost, "repos/"+repo+"/pulls", content, nil)
}

func (Client) ClosePull(ctx context.Context, repo, branch string) error {
	open, err := findPull(ctx, repo, branch)
	if err != nil || open == nil {
		return err
	}
	return call(ctx, http.MethodPatch, pullPath(repo, open), map[string]string{"state": "closed"}, nil)
}

func pullPath(repo string, p *pull) string {
	return fmt.Sprintf("repos/%s/pulls/%d", repo, p.Number)
}

func findPull(ctx context.Context, repo, branch string) (*pull, error) {
	owner, _, _ := strings.Cut(repo, "/")
	query := url.Values{"state": {"open"}, "head": {owner + ":" + branch}}
	var pulls []pull
	if err := call(ctx, http.MethodGet, "repos/"+repo+"/pulls?"+query.Encode(), nil, &pulls); err != nil || len(pulls) == 0 {
		return nil, err
	}
	return &pulls[0], nil
}

func call(ctx context.Context, method, path string, body, into any) error {
	client, err := api.DefaultRESTClient()
	if err != nil {
		return err
	}
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(encoded)
	}
	return client.DoWithContext(ctx, method, path, payload, into)
}
