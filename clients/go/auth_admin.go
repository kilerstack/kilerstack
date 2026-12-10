package kilerstack

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
)

// AuthAdmin calls the Auth admin API. It needs the service_role key. Never use it in an app.
type AuthAdmin struct{ a *Auth }

// UserList is one page of users.
type UserList struct {
	Users    []User
	Total    int // from the X-Total-Count header; 0 when the server sends none
	NextPage int // 0 when there is no next page
	LastPage int
}

var linkRe = regexp.MustCompile(`[?&]page=(\d+)[^>]*>;\s*rel="(next|last)"`)

// ListUsers returns one page of users. Pages start at 1. perPage 0 uses the server default.
func (ad *AuthAdmin) ListUsers(ctx context.Context, page, perPage int) (*UserList, error) {
	q := url.Values{}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	if perPage > 0 {
		q.Set("per_page", strconv.Itoa(perPage))
	}
	u := ad.a.url("/admin/users")
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var out struct {
		Users []User `json:"users"`
	}
	h, err := ad.a.c.doJSON(ctx, ServiceAuth, http.MethodGet, u, ad.a.c.key, nil, &out, nil)
	if err != nil {
		return nil, err
	}
	l := &UserList{Users: out.Users}
	l.Total, _ = strconv.Atoi(h.Get("X-Total-Count"))
	for _, m := range linkRe.FindAllStringSubmatch(h.Get("Link"), -1) {
		n, _ := strconv.Atoi(m[1])
		if m[2] == "next" {
			l.NextPage = n
		} else {
			l.LastPage = n
		}
	}
	return l, nil
}

// GetUserByID returns one user.
func (ad *AuthAdmin) GetUserByID(ctx context.Context, id string) (*User, error) {
	var u User
	if _, err := ad.a.c.doJSON(ctx, ServiceAuth, http.MethodGet, ad.a.url("/admin/users/"+url.PathEscape(id)), ad.a.c.key, nil, &u, nil); err != nil {
		return nil, err
	}
	return &u, nil
}

// AdminUserAttributes are the fields of CreateUser and UpdateUserByID. Empty fields are left out.
type AdminUserAttributes struct {
	Email        string         `json:"email,omitempty"`
	Phone        string         `json:"phone,omitempty"`
	Password     string         `json:"password,omitempty"`
	EmailConfirm *bool          `json:"email_confirm,omitempty"`
	PhoneConfirm *bool          `json:"phone_confirm,omitempty"`
	UserMetadata map[string]any `json:"user_metadata,omitempty"`
	AppMetadata  map[string]any `json:"app_metadata,omitempty"`
	BanDuration  string         `json:"ban_duration,omitempty"` // "24h", or "none" to lift a ban
	Role         string         `json:"role,omitempty"`
}

// CreateUser creates a user. Set EmailConfirm to true to skip the confirmation mail.
func (ad *AuthAdmin) CreateUser(ctx context.Context, at AdminUserAttributes) (*User, error) {
	var u User
	if _, err := ad.a.c.doJSON(ctx, ServiceAuth, http.MethodPost, ad.a.url("/admin/users"), ad.a.c.key, at, &u, nil); err != nil {
		return nil, err
	}
	return &u, nil
}

// UpdateUserByID changes a user.
func (ad *AuthAdmin) UpdateUserByID(ctx context.Context, id string, at AdminUserAttributes) (*User, error) {
	var u User
	if _, err := ad.a.c.doJSON(ctx, ServiceAuth, http.MethodPut, ad.a.url("/admin/users/"+url.PathEscape(id)), ad.a.c.key, at, &u, nil); err != nil {
		return nil, err
	}
	return &u, nil
}

// DeleteUser deletes a user. With softDelete the row stays and the user cannot sign in.
func (ad *AuthAdmin) DeleteUser(ctx context.Context, id string, softDelete bool) error {
	_, err := ad.a.c.doJSON(ctx, ServiceAuth, http.MethodDelete, ad.a.url("/admin/users/"+url.PathEscape(id)), ad.a.c.key,
		map[string]any{"should_soft_delete": softDelete}, nil, nil)
	return err
}

// InviteUserByEmail creates the user and sends an invitation mail.
func (ad *AuthAdmin) InviteUserByEmail(ctx context.Context, email string, data map[string]any, redirectTo string) (*User, error) {
	u := ad.a.url("/invite")
	if redirectTo != "" {
		u += "?redirect_to=" + url.QueryEscape(redirectTo)
	}
	var out User
	if _, err := ad.a.c.doJSON(ctx, ServiceAuth, http.MethodPost, u, ad.a.c.key, map[string]any{"email": email, "data": data}, &out, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

// GenerateLinkParams are the fields of GenerateLink.
type GenerateLinkParams struct {
	Type       string // "signup", "magiclink", "invite", "recovery", "email_change_current", "email_change_new"
	Email      string
	Password   string // for "signup"
	NewEmail   string // for "email_change_*"
	Data       map[string]any
	RedirectTo string
}

// GenerateLinkResult is the answer of GenerateLink.
type GenerateLinkResult struct {
	ActionLink       string `json:"action_link"`
	EmailOTP         string `json:"email_otp"`
	HashedToken      string `json:"hashed_token"`
	RedirectTo       string `json:"redirect_to"`
	VerificationType string `json:"verification_type"`
	User             User   `json:"-"`
}

// GenerateLink makes a sign-in, recovery or invite link without sending a mail.
func (ad *AuthAdmin) GenerateLink(ctx context.Context, p GenerateLinkParams) (*GenerateLinkResult, error) {
	body := map[string]any{"type": p.Type, "email": p.Email}
	if p.Password != "" {
		body["password"] = p.Password
	}
	if p.NewEmail != "" {
		body["new_email"] = p.NewEmail
	}
	if p.Data != nil {
		body["data"] = p.Data
	}
	if p.RedirectTo != "" {
		body["redirect_to"] = p.RedirectTo
	}
	var raw json.RawMessage
	if _, err := ad.a.c.doJSON(ctx, ServiceAuth, http.MethodPost, ad.a.url("/admin/generate_link"), ad.a.c.key, body, &raw, nil); err != nil {
		return nil, err
	}
	var r GenerateLinkResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(raw, &r.User)
	return &r, nil
}
