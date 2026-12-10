package kilerstack

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// MFA handles multi-factor authentication with TOTP apps.
type MFA struct{ a *Auth }

// EnrollParams are the fields of Enroll.
type EnrollParams struct {
	FriendlyName string
	Issuer       string
}

// EnrollResult is a new, not yet verified factor.
type EnrollResult struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	FriendlyName string `json:"friendly_name"`
	TOTP         struct {
		QRCode string `json:"qr_code"` // an SVG image as a data URL
		Secret string `json:"secret"`
		URI    string `json:"uri"`
	} `json:"totp"`
}

// Enroll starts a TOTP factor. Show the QR code, then call Challenge and Verify with the first code.
func (m *MFA) Enroll(ctx context.Context, p EnrollParams) (*EnrollResult, error) {
	s := m.a.CurrentSession()
	if s == nil {
		return nil, ErrNoSession
	}
	body := map[string]any{"factor_type": "totp"}
	if p.FriendlyName != "" {
		body["friendly_name"] = p.FriendlyName
	}
	if p.Issuer != "" {
		body["issuer"] = p.Issuer
	}
	var out EnrollResult
	if _, err := m.a.c.doJSON(ctx, ServiceAuth, http.MethodPost, m.a.url("/factors"), m.a.accessToken(ctx), body, &out, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

// Challenge is an open challenge of a factor.
type Challenge struct {
	ID        string `json:"id"`
	ExpiresAt int64  `json:"expires_at"`
}

// Expiry returns when the challenge ends.
func (c Challenge) Expiry() time.Time { return time.Unix(c.ExpiresAt, 0) }

// Challenge opens a challenge for a factor.
func (m *MFA) Challenge(ctx context.Context, factorID string) (*Challenge, error) {
	if m.a.CurrentSession() == nil {
		return nil, ErrNoSession
	}
	var out Challenge
	if _, err := m.a.c.doJSON(ctx, ServiceAuth, http.MethodPost, m.a.url("/factors/"+url.PathEscape(factorID)+"/challenge"), m.a.accessToken(ctx), map[string]any{}, &out, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

// Verify checks the code of an app. On success the session moves to assurance level aal2.
func (m *MFA) Verify(ctx context.Context, factorID, challengeID, code string) (*Session, error) {
	if m.a.CurrentSession() == nil {
		return nil, ErrNoSession
	}
	var s Session
	body := map[string]any{"challenge_id": challengeID, "code": code}
	if _, err := m.a.c.doJSON(ctx, ServiceAuth, http.MethodPost, m.a.url("/factors/"+url.PathEscape(factorID)+"/verify"), m.a.accessToken(ctx), body, &s, nil); err != nil {
		return nil, err
	}
	m.a.setSession(&s, EventMFAChallengeVerified)
	return &s, nil
}

// ChallengeAndVerify opens a challenge and verifies the code in one call.
func (m *MFA) ChallengeAndVerify(ctx context.Context, factorID, code string) (*Session, error) {
	ch, err := m.Challenge(ctx, factorID)
	if err != nil {
		return nil, err
	}
	return m.Verify(ctx, factorID, ch.ID, code)
}

// Unenroll removes a factor.
func (m *MFA) Unenroll(ctx context.Context, factorID string) error {
	if m.a.CurrentSession() == nil {
		return ErrNoSession
	}
	_, err := m.a.c.doJSON(ctx, ServiceAuth, http.MethodDelete, m.a.url("/factors/"+url.PathEscape(factorID)), m.a.accessToken(ctx), nil, nil, nil)
	return err
}

// ListFactors returns the factors of the signed-in user.
func (m *MFA) ListFactors(ctx context.Context) ([]Factor, error) {
	u, err := m.a.GetUser(ctx)
	if err != nil {
		return nil, err
	}
	return u.Factors, nil
}

// AssuranceLevel is the answer of GetAuthenticatorAssuranceLevel.
type AssuranceLevel struct {
	Current string // "aal1" or "aal2"
	Next    string // "aal2" when the user has a verified factor, else the current level
	AMR     []string
}

// GetAuthenticatorAssuranceLevel reads the level from the access token and the user's factors.
func (m *MFA) GetAuthenticatorAssuranceLevel(ctx context.Context) (*AssuranceLevel, error) {
	s := m.a.CurrentSession()
	if s == nil {
		return nil, ErrNoSession
	}
	claims, err := jwtClaims(s.AccessToken)
	if err != nil {
		return nil, err
	}
	lv := &AssuranceLevel{Current: "aal1"}
	if v, ok := claims["aal"].(string); ok && v != "" {
		lv.Current = v
	}
	if amr, ok := claims["amr"].([]any); ok {
		for _, e := range amr {
			if mm, ok := e.(map[string]any); ok {
				if method, ok := mm["method"].(string); ok {
					lv.AMR = append(lv.AMR, method)
				}
			}
		}
	}
	lv.Next = lv.Current
	factors, err := m.ListFactors(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range factors {
		if f.Status == "verified" {
			lv.Next = "aal2"
		}
	}
	return lv, nil
}
