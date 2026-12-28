// Package kube is a tiny Kubernetes API client using the pod's service account:
// it applies a ConfigMap with server-side apply, reviews bearer tokens and
// reads and writes generated Secrets.
package kube

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	saDir        = "/var/run/secrets/kubernetes.io/serviceaccount"
	fieldManager = "app-versions-controller"
)

// Client calls the API server.
type Client struct {
	base      string
	tokenFile string
	http      *http.Client
}

// NewInCluster builds a client from the pod environment. wrap may add
// instrumentation around the TLS transport.
func NewInCluster(wrap func(http.RoundTripper) http.RoundTripper) (*Client, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, fmt.Errorf("kube: not running in a cluster (KUBERNETES_SERVICE_HOST unset)")
	}
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("kube: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("kube: no certificates in ca.crt")
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	var rt http.RoundTripper = t
	if wrap != nil {
		rt = wrap(rt)
	}
	return &Client{
		base:      "https://" + net.JoinHostPort(host, port),
		tokenFile: saDir + "/token",
		http:      &http.Client{Transport: rt, Timeout: 30 * time.Second},
	}, nil
}

// ApplyConfigMap creates or updates a ConfigMap with server-side apply.
func (c *Client) ApplyConfigMap(ctx context.Context, namespace, name string, labels, data map[string]string) error {
	body, _ := json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": name, "namespace": namespace, "labels": labels},
		"data":       data,
	})
	path := fmt.Sprintf("/api/v1/namespaces/%s/configmaps/%s?fieldManager=%s&force=true",
		url.PathEscape(namespace), url.PathEscape(name), fieldManager)
	resp, err := c.do(ctx, http.MethodPatch, path, "application/apply-patch+yaml", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return apiError("apply configmap", resp)
	}
	return nil
}

// ReviewToken validates a bearer token with the TokenReview API and returns
// the authenticated username, e.g. system:serviceaccount:ns:name.
func (c *Client) ReviewToken(ctx context.Context, token string) (string, bool, error) {
	body, _ := json.Marshal(map[string]any{
		"apiVersion": "authentication.k8s.io/v1",
		"kind":       "TokenReview",
		"spec":       map[string]any{"token": token},
	})
	resp, err := c.do(ctx, http.MethodPost, "/apis/authentication.k8s.io/v1/tokenreviews", "application/json", body)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", false, apiError("token review", resp)
	}
	var out struct {
		Status struct {
			Authenticated bool `json:"authenticated"`
			User          struct {
				Username string `json:"username"`
			} `json:"user"`
		} `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", false, fmt.Errorf("kube: decode token review: %w", err)
	}
	return out.Status.User.Username, out.Status.Authenticated, nil
}

func (c *Client) do(ctx context.Context, method, path, contentType string, body []byte) (*http.Response, error) {
	token, err := os.ReadFile(c.tokenFile) // re-read: projected tokens rotate
	if err != nil {
		return nil, fmt.Errorf("kube: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	return c.http.Do(req)
}

func apiError(op string, resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var st struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &st) == nil && st.Message != "" {
		return fmt.Errorf("kube: %s: %s (HTTP %d)", op, st.Message, resp.StatusCode)
	}
	return fmt.Errorf("kube: %s: HTTP %d", op, resp.StatusCode)
}
