package client

import (
	"context"
	"net/http"
)

// ---- GitLab webhook sources (SpaceMan ADR-0129) ----

const webhookSourcesPath = "/webhook-sources"

func webhookSourcePath(id string) string { return webhookSourcesPath + "/" + esc(id) }

// WebhookSource is a webhook source. No read returns its secret.
type WebhookSource struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	SpaceID          string   `json:"space_id"`
	GitLabURL        string   `json:"gitlab_url"`
	HookID           string   `json:"hook_id"`
	URL              *string  `json:"url"`
	SourceKey        string   `json:"source_key"`
	AuthMode         string   `json:"auth_mode"`
	Enabled          bool     `json:"enabled"`
	DisabledReason   string   `json:"disabled_reason"` // why SpaceMan itself disabled it; empty when it did not
	AllowedProjects  []string `json:"allowed_projects"`
	AllowedAddresses []string `json:"allowed_addresses"`
	SecretSetAt      string   `json:"secret_set_at"`
	Version          int64    `json:"version"`
}

// WebhookSecret is the answer to a call that sets a secret. Secret is the one SpaceMan generated, in this answer only;
// it is empty when a signing token was sent.
type WebhookSecret struct {
	Source  WebhookSource `json:"source"`
	Secret  string        `json:"secret"`
	Warning string        `json:"warning"`
}

// WebhookSourceInput creates a webhook source.
type WebhookSourceInput struct {
	Name             string   `json:"name"`
	SpaceID          string   `json:"space_id,omitempty"`
	GitLabURL        string   `json:"gitlab_url"`
	AuthMode         string   `json:"auth_mode,omitempty"`
	SigningToken     string   `json:"signing_token,omitempty"`
	Enabled          *bool    `json:"enabled,omitempty"`
	AllowedProjects  []string `json:"allowed_projects,omitempty"`
	AllowedAddresses []string `json:"allowed_addresses,omitempty"`
}

// WebhookSourcePatch changes a source: every field is the new value.
type WebhookSourcePatch struct {
	Name             string   `json:"name"`
	GitLabURL        string   `json:"gitlab_url"`
	Enabled          bool     `json:"enabled"`
	AllowedProjects  []string `json:"allowed_projects"`
	AllowedAddresses []string `json:"allowed_addresses"`
}

// WebhookRotationInput replaces a source's secret within its mode.
type WebhookRotationInput struct {
	SigningToken   string `json:"signing_token,omitempty"`
	OverlapSeconds *int64 `json:"overlap_seconds,omitempty"`
}

// WebhookModeInput moves a source to the other authentication mode.
type WebhookModeInput struct {
	AuthMode     string `json:"auth_mode"`
	SigningToken string `json:"signing_token,omitempty"`
}

// WebhookGrant gives a space a project or group of an installation source.
type WebhookGrant struct {
	ID        string `json:"id"`
	SourceID  string `json:"source_id"`
	SpaceID   string `json:"space_id"`
	Path      string `json:"path"`
	ProjectID int64  `json:"project_id"`
	CreatedAt string `json:"created_at"`
	CreatedBy string `json:"created_by"`
}

// WebhookGrantInput creates a grant.
type WebhookGrantInput struct {
	SpaceID   string `json:"space_id"`
	Path      string `json:"path"`
	ProjectID int64  `json:"project_id,omitempty"`
}

// ListWebhookSources is GET /webhook-sources (404 on a SpaceMan without webhook sources).
func (c *Client) ListWebhookSources(ctx context.Context) ([]WebhookSource, error) {
	var out struct {
		Items []WebhookSource `json:"items"`
	}
	return out.Items, c.get(ctx, webhookSourcesPath, &out)
}

// GetWebhookSource is GET /webhook-sources/{id}.
func (c *Client) GetWebhookSource(ctx context.Context, id string) (*WebhookSource, error) {
	var out WebhookSource
	return &out, c.get(ctx, webhookSourcePath(id), &out)
}

// CreateWebhookSource is POST /webhook-sources. It is never retried: the operation takes no Idempotency-Key.
func (c *Client) CreateWebhookSource(ctx context.Context, in WebhookSourceInput) (*WebhookSecret, error) {
	var out WebhookSecret
	return &out, c.do2(ctx, http.MethodPost, webhookSourcesPath, 0, in, &out)
}

// UpdateWebhookSource is PUT /webhook-sources/{id} (If-Match).
func (c *Client) UpdateWebhookSource(ctx context.Context, id string, version int64, in WebhookSourcePatch) (*WebhookSource, error) {
	var out WebhookSource
	return &out, c.put(ctx, webhookSourcePath(id), version, in, &out)
}

// RotateWebhookSecret is POST /webhook-sources/{id}/rotate-secret (If-Match).
func (c *Client) RotateWebhookSecret(ctx context.Context, id string, version int64, in WebhookRotationInput) (*WebhookSecret, error) {
	var out WebhookSecret
	return &out, c.post(ctx, webhookSourcePath(id)+"/rotate-secret", version, in, &out)
}

// ChangeWebhookAuthMode is POST /webhook-sources/{id}/auth-mode (If-Match).
func (c *Client) ChangeWebhookAuthMode(ctx context.Context, id string, version int64, in WebhookModeInput) (*WebhookSecret, error) {
	var out WebhookSecret
	return &out, c.post(ctx, webhookSourcePath(id)+"/auth-mode", version, in, &out)
}

// DeleteWebhookSource is DELETE /webhook-sources/{id} (If-Match); a 404 counts as success.
func (c *Client) DeleteWebhookSource(ctx context.Context, id string, version int64) error {
	err := c.do2(ctx, http.MethodDelete, webhookSourcePath(id), version, nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// ListWebhookGrants is GET /webhook-sources/{id}/grants.
func (c *Client) ListWebhookGrants(ctx context.Context, sourceID string) ([]WebhookGrant, error) {
	var out struct {
		Items []WebhookGrant `json:"items"`
	}
	return out.Items, c.get(ctx, webhookSourcePath(sourceID)+"/grants", &out)
}

// AddWebhookGrant is POST /webhook-sources/{id}/grants, never retried.
func (c *Client) AddWebhookGrant(ctx context.Context, sourceID string, in WebhookGrantInput) (*WebhookGrant, error) {
	var out WebhookGrant
	return &out, c.do2(ctx, http.MethodPost, webhookSourcePath(sourceID)+"/grants", 0, in, &out)
}

// DeleteWebhookGrant is DELETE /webhook-sources/{id}/grants/{grant_id}; a 404 counts as success.
func (c *Client) DeleteWebhookGrant(ctx context.Context, sourceID, grantID string) error {
	return c.del(ctx, webhookSourcePath(sourceID)+"/grants/"+esc(grantID))
}
