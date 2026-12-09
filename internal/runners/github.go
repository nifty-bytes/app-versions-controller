package runners

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Repo is the part of a GitHub repository the reconciler needs.
type Repo struct {
	Name     string   `json:"name"`
	FullName string   `json:"full_name"`
	Archived bool     `json:"archived"`
	Disabled bool     `json:"disabled"`
	Topics   []string `json:"topics"`
	Owner    struct {
		Login string `json:"login"`
	} `json:"owner"`
}

// GitHub lists an account's repositories with the REST API.
type GitHub struct {
	// BaseURL defaults to https://api.github.com.
	BaseURL string
	// Token is optional. Without one only public repositories are listed (and
	// the unauthenticated rate limit of 60 requests an hour applies). With one,
	// /user/repos is used, so private repositories of the token's owner are
	// included; a fine-grained token with only "Metadata: read" is enough.
	Token string
	HTTP  *http.Client
}

// ListRepos returns every repository owned by owner.
func (g *GitHub) ListRepos(ctx context.Context, owner string) ([]Repo, error) {
	base := strings.TrimSuffix(g.BaseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	var path string
	if g.Token != "" {
		path = "/user/repos?affiliation=owner"
	} else {
		path = "/users/" + url.PathEscape(owner) + "/repos?type=owner"
	}
	var all []Repo
	for page := 1; page <= 50; page++ {
		var batch []Repo
		if err := g.get(ctx, fmt.Sprintf("%s%s&per_page=100&page=%d", base, path, page), &batch); err != nil {
			return nil, err
		}
		for _, r := range batch {
			if strings.EqualFold(r.Owner.Login, owner) {
				all = append(all, r)
			}
		}
		if len(batch) < 100 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("github: more than 5000 repositories for %s", owner)
}

func (g *GitHub) get(ctx context.Context, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	c := g.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("github: list repositories: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out); err != nil {
		return fmt.Errorf("github: decode repositories: %w", err)
	}
	return nil
}
