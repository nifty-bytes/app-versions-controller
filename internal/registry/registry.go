// Package registry checks that an image tag exists in an OCI registry (Zot)
// using the distribution API: HEAD /v2/<name>/manifests/<tag>.
package registry

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Client checks tags in one registry.
type Client struct {
	baseURL  string
	username string
	password string
	http     *http.Client
}

// New returns a client for baseURL, e.g. http://zot.zot.svc.cluster.local:5000.
func New(baseURL, username, password string, transport http.RoundTripper) *Client {
	return &Client{
		baseURL:  strings.TrimSuffix(baseURL, "/"),
		username: username,
		password: password,
		http:     &http.Client{Transport: transport, Timeout: 15 * time.Second},
	}
}

var manifestTypes = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// TagExists reports whether image:tag exists.
func (c *Client) TagExists(ctx context.Context, image, tag string) (bool, error) {
	url := fmt.Sprintf("%s/v2/%s/manifests/%s", c.baseURL, image, tag)
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", manifestTypes)
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false, fmt.Errorf("registry: %w", err)
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, fmt.Errorf("registry: HEAD %s: HTTP %d", url, resp.StatusCode)
	}
}
