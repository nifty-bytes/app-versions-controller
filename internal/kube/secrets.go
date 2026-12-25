package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/nifty-bytes/app-versions-controller/internal/models"
)

type secretMeta struct {
	Name            string            `json:"name,omitempty"`
	ResourceVersion string            `json:"resourceVersion,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
	Annotations     map[string]any    `json:"annotations,omitempty"`
}

// secretBody is a Secret on the wire; encoding/json does the base64 of data.
type secretBody struct {
	APIVersion string            `json:"apiVersion,omitempty"`
	Kind       string            `json:"kind,omitempty"`
	Metadata   secretMeta        `json:"metadata"`
	Data       map[string][]byte `json:"data,omitempty"`
}

func secretsPath(namespace string) string {
	return "/api/v1/namespaces/" + url.PathEscape(namespace) + "/secrets"
}

// GetSecret returns nil when the Secret doesn't exist.
func (c *Client) GetSecret(ctx context.Context, namespace, name string) (*models.Secret, error) {
	resp, err := c.do(ctx, http.MethodGet, secretsPath(namespace)+"/"+url.PathEscape(name), "application/json", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, nil
	default:
		return nil, secretError("get secret", resp)
	}
	var b secretBody
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&b); err != nil {
		return nil, fmt.Errorf("kube: decode secret: %w", err)
	}
	s := &models.Secret{ResourceVersion: b.Metadata.ResourceVersion, Labels: b.Metadata.Labels, Data: b.Data,
		Annotations: map[string]string{}}
	for k, v := range b.Metadata.Annotations {
		s.Annotations[k], _ = v.(string)
	}
	return s, nil
}

// CreateSecret creates an Opaque Secret.
func (c *Client) CreateSecret(ctx context.Context, namespace, name string, s models.Secret) error {
	return c.writeSecret(ctx, "create secret", http.MethodPost, secretsPath(namespace), "application/json", secretBody{
		APIVersion: "v1", Kind: "Secret", Data: s.Data,
		Metadata: secretMeta{Name: name, Labels: s.Labels, Annotations: annotations(s)},
	})
}

// UpdateSecret merges annotations (an empty one is removed) and data into the
// Secret, unless it changed since s.ResourceVersion.
func (c *Client) UpdateSecret(ctx context.Context, namespace, name string, s models.Secret) error {
	return c.writeSecret(ctx, "update secret", http.MethodPatch, secretsPath(namespace)+"/"+url.PathEscape(name),
		"application/merge-patch+json", secretBody{
			Data:     s.Data,
			Metadata: secretMeta{ResourceVersion: s.ResourceVersion, Annotations: annotations(s)},
		})
}

func (c *Client) writeSecret(ctx context.Context, op, method, path, contentType string, b secretBody) error {
	body, err := json.Marshal(b)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, method, path+"?fieldManager="+fieldManager, contentType, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return secretError(op, resp)
	}
	return nil
}

func annotations(s models.Secret) map[string]any {
	out := map[string]any{}
	for k, v := range s.Annotations {
		if out[k] = v; v == "" {
			out[k] = nil // null removes it in a merge patch
		}
	}
	return out
}

// secretError marks a missing namespace or missing rights: the app-umbrella
// chart creates both, some time after the first deploy.
func secretError(op string, resp *http.Response) error {
	err := apiError(op, resp)
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %w", models.ErrSecretAccess, err)
	}
	return err
}
