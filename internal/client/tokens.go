package client

import (
	"context"
	"net/http"
	"time"
)

// ---- API tokens (SpaceMan ADR-0019; managed by Terraform since ADR-0116) ----

// TokenGrant is one grant of an API token (ADR-0117): a role in a domain, optionally narrowed to some permissions of the
// role. SpaceMan echoes Permissions sorted and de-duplicated, and omits them for a whole-role grant.
type TokenGrant struct {
	Role        string   `json:"role"`
	Domain      string   `json:"domain"`
	Permissions []string `json:"permissions,omitempty"`
}

// APIToken describes an API token. SpaceMan never returns the secret here: only CreateAPIToken does, once.
type APIToken struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	UserID    string       `json:"user_id"`
	Grants    []TokenGrant `json:"grants"`
	Hint      string       `json:"hint"`
	CreatedAt time.Time    `json:"created_at"`
	// ExpiresAt is nil when the token never expires.
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	NeverExpires  bool       `json:"never_expires"`
	RevokedAt     *time.Time `json:"revoked_at,omitempty"`
	ParentTokenID string     `json:"parent_token_id,omitempty"`
	// Purpose is set for SpaceMan's internal tokens (ADR-0063), which have no secret.
	Purpose string `json:"purpose,omitempty"`
}

// Usable reports whether SpaceMan still accepts the token at now: not revoked and not expired.
func (t *APIToken) Usable(now time.Time) bool {
	if t.RevokedAt != nil {
		return false
	}
	return t.ExpiresAt == nil || now.Before(*t.ExpiresAt)
}

// CreateAPITokenInput is POST /tokens. Exactly one of ExpiresInDays (1-366) and NeverExpires is set.
type CreateAPITokenInput struct {
	Name          string       `json:"name"`
	Grants        []TokenGrant `json:"grants"`
	ExpiresInDays int64        `json:"expires_in_days,omitempty"`
	NeverExpires  bool         `json:"never_expires,omitempty"`
}

// CreatedAPIToken is the answer of POST /tokens: the token and its secret, which SpaceMan shows only this once.
type CreatedAPIToken struct {
	Token  *APIToken `json:"token"`
	Secret string    `json:"secret"`
}

// Me is GET /auth/me: the principal the provider's token authenticates as. For an API token, SessionID is the
// token's ID.
type Me struct {
	User *struct {
		ID     string  `json:"id"`
		Grants []Grant `json:"grants"`
	} `json:"user,omitempty"`
	Root      bool   `json:"root"`
	Method    string `json:"method"`
	SessionID string `json:"session_id"`
}

// GetMe is GET /auth/me.
func (c *Client) GetMe(ctx context.Context) (*Me, error) {
	var out Me
	return &out, c.get(ctx, "/auth/me", &out)
}

// CreateAPIToken is POST /tokens (with an Idempotency-Key). The token belongs to the calling user and, when the caller
// is an API token, is issued by it (its parent_token_id; revoking that token revokes this one too). The secret is in the result
// only; the client never logs it.
func (c *Client) CreateAPIToken(ctx context.Context, in CreateAPITokenInput) (*CreatedAPIToken, error) {
	if in.Grants == nil {
		in.Grants = []TokenGrant{}
	}
	var out CreatedAPIToken
	return &out, c.create(ctx, "/tokens", in, &out)
}

// ListMyAPITokens is GET /tokens: the calling user's tokens.
func (c *Client) ListMyAPITokens(ctx context.Context) ([]*APIToken, error) {
	var out items[*APIToken]
	return out.Items, c.get(ctx, "/tokens", &out)
}

// ListAllAPITokens is GET /admin/tokens (needs token:admin).
func (c *Client) ListAllAPITokens(ctx context.Context) ([]*APIToken, error) {
	var out items[*APIToken]
	return out.Items, c.get(ctx, "/admin/tokens", &out)
}

// RevokeAnyAPIToken is DELETE /admin/tokens/{id} (needs token:admin): it revokes any user's token.
func (c *Client) RevokeAnyAPIToken(ctx context.Context, id string) (*APIToken, error) {
	var out APIToken
	_, err := c.do(ctx, request{method: http.MethodDelete, path: "/admin/tokens/" + esc(id)}, &out)
	return &out, err
}

// RevokeMyAPIToken is DELETE /tokens/{id}: it revokes one of the calling user's tokens (and the tokens it issued).
// Revoking a revoked token is a no-op; a token that is not the caller's is 404.
func (c *Client) RevokeMyAPIToken(ctx context.Context, id string) (*APIToken, error) {
	var out APIToken
	_, err := c.do(ctx, request{method: http.MethodDelete, path: "/tokens/" + esc(id)}, &out)
	return &out, err
}
