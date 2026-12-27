package client

import (
	"context"
	"net/http"
)

// ---- inquiry settings (SpaceMan ADR-0130) ----

// InquiryLimits bound a space's inquiries.
type InquiryLimits struct {
	Running        int64 `json:"running"`
	Unfinished     int64 `json:"unfinished"`
	Held           int64 `json:"held"`
	HeldPerToken   int64 `json:"held_per_token"`
	HourlyPerToken int64 `json:"hourly_per_token"`
	Daily          int64 `json:"daily"`
	RunMinutes     int64 `json:"run_minutes"`
	OpenMinutes    int64 `json:"open_minutes"`
	ReviewHours    int64 `json:"review_hours"`
	Reads          int64 `json:"reads"`
	ReadBytes      int64 `json:"read_bytes"`
	DailyTokens    int64 `json:"daily_tokens"`
}

// InquiryRepository is a repository inquiries may read.
type InquiryRepository struct {
	RepositoryID string   `json:"repository_id"`
	Branch       string   `json:"branch"`
	PublicLabel  string   `json:"public_label"`
	SummaryPaths []string `json:"summary_paths"`
}

// InquirySettings are a space's inquiry settings; a PUT replaces all of them. Version 0: never set.
type InquirySettings struct {
	Enabled      bool                `json:"enabled"`
	MaxLevel     string              `json:"max_level"`
	ReviewMode   string              `json:"review_mode"`
	Limits       InquiryLimits       `json:"limits"`
	Repositories []InquiryRepository `json:"repositories"`
	ExtraText    string              `json:"extra_text"`
	DeniedPaths  []string            `json:"denied_paths"`
	PublicNames  []string            `json:"public_names"`
	LinkHosts    []string            `json:"link_hosts"`
	Model        string              `json:"model"`
	Version      int64               `json:"version,omitempty"`
}

// InquiryAccount is the part of GET /spaces/{id}/inquiry-account the provider reports: why inquiries can't run now.
type InquiryAccount struct {
	Problem string `json:"problem"`
}

func inquirySettingsPath(spaceID string) string {
	return "/spaces/" + esc(spaceID) + "/inquiry-settings"
}

// GetInquirySettings is GET /spaces/{id}/inquiry-settings.
func (c *Client) GetInquirySettings(ctx context.Context, spaceID string) (*InquirySettings, error) {
	var out InquirySettings
	return &out, c.get(ctx, inquirySettingsPath(spaceID), &out)
}

// SetInquirySettings is PUT /spaces/{id}/inquiry-settings with If-Match, "0" when never set.
func (c *Client) SetInquirySettings(ctx context.Context, spaceID string, version int64, in InquirySettings) (*InquirySettings, error) {
	in.Version = 0 // not part of the body
	var out InquirySettings
	_, err := c.do(ctx, request{method: http.MethodPut, path: inquirySettingsPath(spaceID), body: in, ifMatch: version, ifMatchZero: true}, &out)
	return &out, err
}

// GetInquiryAccount is GET /spaces/{id}/inquiry-account.
func (c *Client) GetInquiryAccount(ctx context.Context, spaceID string) (*InquiryAccount, error) {
	var out InquiryAccount
	return &out, c.get(ctx, "/spaces/"+esc(spaceID)+"/inquiry-account", &out)
}
