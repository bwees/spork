package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/cli/go-gh/v2/pkg/api"
)

type Client struct{}

type release struct {
	TagName string `json:"tag_name"`
	Draft   bool   `json:"draft"`
}

type issue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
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

func (Client) OpenIssue(ctx context.Context, repo, title, body string) error {
	open, err := findIssue(ctx, repo, title)
	if err != nil {
		return err
	}
	content := map[string]string{"title": title, "body": body}
	if open == nil {
		return call(ctx, http.MethodPost, "repos/"+repo+"/issues", content, nil)
	}
	if open.Body == body {
		return nil
	}
	return call(ctx, http.MethodPatch, issuePath(repo, open), content, nil)
}

func (Client) CloseIssue(ctx context.Context, repo, title string) error {
	open, err := findIssue(ctx, repo, title)
	if err != nil || open == nil {
		return err
	}
	return call(ctx, http.MethodPatch, issuePath(repo, open), map[string]string{"state": "closed"}, nil)
}

func issuePath(repo string, i *issue) string {
	return fmt.Sprintf("repos/%s/issues/%d", repo, i.Number)
}

func findIssue(ctx context.Context, repo, title string) (*issue, error) {
	var issues []issue
	if err := call(ctx, http.MethodGet, "repos/"+repo+"/issues?state=open&per_page=100", nil, &issues); err != nil {
		return nil, err
	}
	for _, i := range issues {
		if i.Title == title {
			return &i, nil
		}
	}
	return nil, nil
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
