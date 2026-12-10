package kilerstack

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// AuthEvent tells why the auth state changed.
type AuthEvent string

// Auth events.
const (
	EventSignedIn             AuthEvent = "SIGNED_IN"
	EventSignedOut            AuthEvent = "SIGNED_OUT"
	EventTokenRefreshed       AuthEvent = "TOKEN_REFRESHED"
	EventUserUpdated          AuthEvent = "USER_UPDATED"
	EventMFAChallengeVerified AuthEvent = "MFA_CHALLENGE_VERIFIED"
)

// Session is a signed-in session.
type Session struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	ExpiresAt    int64  `json:"expires_at"` // Unix seconds
	RefreshToken string `json:"refresh_token"`
	User         *User  `json:"user,omitempty"`
}

// Expiry returns when the access token ends.
func (s *Session) Expiry() time.Time { return time.Unix(s.ExpiresAt, 0) }

func (s *Session) expiringWithin(d time.Duration) bool {
	return s.ExpiresAt != 0 && time.Until(s.Expiry()) < d
}

// User is an Auth user.
type User struct {
	ID               string         `json:"id"`
	Aud              string         `json:"aud"`
	Role             string         `json:"role"`
	Email            string         `json:"email"`
	Phone            string         `json:"phone"`
	EmailConfirmedAt *time.Time     `json:"email_confirmed_at,omitempty"`
	PhoneConfirmedAt *time.Time     `json:"phone_confirmed_at,omitempty"`
	ConfirmedAt      *time.Time     `json:"confirmed_at,omitempty"`
	LastSignInAt     *time.Time     `json:"last_sign_in_at,omitempty"`
	BannedUntil      *time.Time     `json:"banned_until,omitempty"`
	AppMetadata      map[string]any `json:"app_metadata"`
	UserMetadata     map[string]any `json:"user_metadata"`
	Identities       []Identity     `json:"identities,omitempty"`
	Factors          []Factor       `json:"factors,omitempty"`
	IsAnonymous      bool           `json:"is_anonymous"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
}

// Identity links a user to a sign-in provider.
type Identity struct {
	ID           string         `json:"id"`
	UserID       string         `json:"user_id"`
	IdentityData map[string]any `json:"identity_data"`
	Provider     string         `json:"provider"`
	CreatedAt    *time.Time     `json:"created_at,omitempty"`
	LastSignInAt *time.Time     `json:"last_sign_in_at,omitempty"`
}

// Factor is an MFA factor.
type Factor struct {
	ID           string `json:"id"`
	FriendlyName string `json:"friendly_name"`
	FactorType   string `json:"factor_type"`
	Status       string `json:"status"`
}

// AuthResult is the answer of sign-up and sign-in calls. Session is nil when the user must confirm an e-mail first.
type AuthResult struct {
	User    *User
	Session *Session
}

// SessionStorage keeps the session between calls. NewMemoryStorage is the default.
type SessionStorage interface {
	Get() (*Session, error) // return nil, nil when there is no session
	Set(*Session) error
	Remove() error
}

type memoryStorage struct {
	mu sync.Mutex
	s  *Session
}

// NewMemoryStorage returns a SessionStorage that lives in memory.
func NewMemoryStorage() SessionStorage { return &memoryStorage{} }

func (m *memoryStorage) Get() (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.s == nil {
		return nil, nil
	}
	c := *m.s
	return &c, nil
}
func (m *memoryStorage) Set(s *Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *s
	m.s = &c
	return nil
}
func (m *memoryStorage) Remove() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.s = nil
	return nil
}

// Auth is the client of /auth/v1.
type Auth struct {
	c     *Client
	Admin *AuthAdmin
	MFA   *MFA

	store       SessionStorage
	autoRefresh bool
	margin      time.Duration
	onToken     func(string) // set by NewClient: tells Realtime about a new token

	mu       sync.Mutex
	session  *Session
	loaded   bool
	timer    *time.Timer
	stopped  bool
	subs     map[int]func(AuthEvent, *Session)
	nextSub  int
	refreshM sync.Mutex
}

func newAuth(c *Client, store SessionStorage, auto bool) *Auth {
	a := &Auth{c: c, store: store, autoRefresh: auto, margin: 60 * time.Second, subs: map[int]func(AuthEvent, *Session){}}
	a.Admin = &AuthAdmin{a: a}
	a.MFA = &MFA{a: a}
	return a
}

func (a *Auth) url(path string) string { return a.c.baseURL + "/auth/v1" + path }

// ---- session state ----

func (a *Auth) load() {
	if a.loaded {
		return
	}
	a.loaded = true
	if s, err := a.store.Get(); err == nil && s != nil {
		a.session = s
		a.scheduleLocked()
	}
}

// CurrentSession returns the stored session without any network call. It is nil when nobody is signed in.
func (a *Auth) CurrentSession() *Session {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.load()
	if a.session == nil {
		return nil
	}
	c := *a.session
	return &c
}

// GetSession returns the session. With auto refresh on, it refreshes a token that is about to end.
func (a *Auth) GetSession(ctx context.Context) (*Session, error) {
	s := a.CurrentSession()
	if s == nil {
		return nil, nil
	}
	if a.autoRefresh && s.expiringWithin(10*time.Second) && s.RefreshToken != "" {
		return a.refresh(ctx, s.RefreshToken)
	}
	return s, nil
}

func (a *Auth) accessToken(ctx context.Context) string {
	s := a.CurrentSession()
	if s == nil {
		return ""
	}
	if a.autoRefresh && s.expiringWithin(10*time.Second) && s.RefreshToken != "" {
		if ns, err := a.refresh(ctx, s.RefreshToken); err == nil {
			return ns.AccessToken
		}
	}
	return s.AccessToken
}

func (a *Auth) setSession(s *Session, ev AuthEvent) {
	if s.ExpiresAt == 0 && s.ExpiresIn > 0 {
		s.ExpiresAt = time.Now().Unix() + s.ExpiresIn
	}
	if s.TokenType == "" {
		s.TokenType = "bearer"
	}
	cp := *s
	a.mu.Lock()
	a.loaded = true
	a.session = &cp
	_ = a.store.Set(&cp)
	a.scheduleLocked()
	a.mu.Unlock()
	if a.onToken != nil {
		a.onToken(cp.AccessToken)
	}
	a.emit(ev, &cp)
}

func (a *Auth) clearSession(ev AuthEvent) {
	a.mu.Lock()
	a.loaded = true
	had := a.session != nil
	a.session = nil
	_ = a.store.Remove()
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	a.mu.Unlock()
	if a.onToken != nil {
		a.onToken(a.c.key)
	}
	if had {
		a.emit(ev, nil)
	}
}

func (a *Auth) emit(ev AuthEvent, s *Session) {
	a.mu.Lock()
	fns := make([]func(AuthEvent, *Session), 0, len(a.subs))
	ids := make([]int, 0, len(a.subs))
	for id := range a.subs {
		ids = append(ids, id)
	}
	sortInts(ids)
	for _, id := range ids {
		fns = append(fns, a.subs[id])
	}
	a.mu.Unlock()
	for _, f := range fns {
		var cp *Session
		if s != nil {
			c := *s
			cp = &c
		}
		f(ev, cp)
	}
}

func sortInts(v []int) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// OnAuthStateChange registers fn for SIGNED_IN, SIGNED_OUT, TOKEN_REFRESHED, USER_UPDATED and
// MFA_CHALLENGE_VERIFIED events. fn runs in the goroutine that caused the change, with no lock held.
// The returned function removes the callback.
func (a *Auth) OnAuthStateChange(fn func(AuthEvent, *Session)) (unsubscribe func()) {
	a.mu.Lock()
	id := a.nextSub
	a.nextSub++
	a.subs[id] = fn
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		delete(a.subs, id)
		a.mu.Unlock()
	}
}

func (a *Auth) scheduleLocked() {
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	if !a.autoRefresh || a.stopped || a.session == nil || a.session.RefreshToken == "" || a.session.ExpiresAt == 0 {
		return
	}
	d := time.Until(a.session.Expiry()) - a.margin
	if d < time.Second {
		d = time.Second
	}
	rt := a.session.RefreshToken
	a.timer = time.AfterFunc(d, func() { a.backgroundRefresh(rt) })
}

func (a *Auth) backgroundRefresh(rt string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := a.refresh(ctx, rt)
	if err == nil {
		return
	}
	var ae *APIError
	if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != 429 {
		a.clearSession(EventSignedOut) // the refresh token is no good
		return
	}
	a.mu.Lock()
	if !a.stopped && a.autoRefresh && a.session != nil && a.session.RefreshToken == rt {
		a.timer = time.AfterFunc(5*time.Second, func() { a.backgroundRefresh(rt) })
	}
	a.mu.Unlock()
}

func (a *Auth) stop() {
	a.mu.Lock()
	a.stopped = true
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	a.mu.Unlock()
}

// ---- calls ----

type authBody = map[string]any

func (a *Auth) post(ctx context.Context, path string, query url.Values, token string, in, out any) error {
	u := a.url(path)
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	_, err := a.c.doJSON(ctx, ServiceAuth, http.MethodPost, u, token, in, out, nil)
	return err
}

// parseResult reads a sign-up or sign-in answer: a session with a user, or only a user.
func parseResult(b json.RawMessage) (*AuthResult, error) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil, fmt.Errorf("kilerstack auth: decode answer: %w", err)
	}
	res := &AuthResult{}
	if _, ok := probe["access_token"]; ok {
		var s Session
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, err
		}
		res.Session = &s
		res.User = s.User
		return res, nil
	}
	var u User
	if err := json.Unmarshal(b, &u); err != nil {
		return nil, err
	}
	if u.ID != "" {
		res.User = &u
	}
	return res, nil
}

func (a *Auth) postResult(ctx context.Context, path string, query url.Values, token string, in any) (*AuthResult, error) {
	var raw json.RawMessage
	if err := a.post(ctx, path, query, token, in, &raw); err != nil {
		return nil, err
	}
	res, err := parseResult(raw)
	if err != nil {
		return nil, err
	}
	if res.Session != nil {
		a.setSession(res.Session, EventSignedIn)
	}
	return res, nil
}

func captcha(tok string) authBody {
	if tok == "" {
		return nil
	}
	return authBody{"captcha_token": tok}
}

// SignUpParams are the fields of SignUp.
type SignUpParams struct {
	Email        string
	Phone        string
	Password     string
	Data         map[string]any // user_metadata
	RedirectTo   string
	CaptchaToken string
	Channel      string // "sms" (default) or "whatsapp", for phone sign-up
}

// SignUp creates a user. With e-mail confirmation on, the result has a user and no session.
func (a *Auth) SignUp(ctx context.Context, p SignUpParams) (*AuthResult, error) {
	if (p.Email == "") == (p.Phone == "") {
		return nil, errors.New("kilerstack auth: give an e-mail or a phone, not both and not none")
	}
	body := authBody{"password": p.Password, "data": p.Data}
	if p.Email != "" {
		body["email"] = p.Email
	} else {
		body["phone"] = p.Phone
		if p.Channel != "" {
			body["channel"] = p.Channel
		}
	}
	if g := captcha(p.CaptchaToken); g != nil {
		body["gotrue_meta_security"] = g
	}
	q := url.Values{}
	if p.RedirectTo != "" {
		q.Set("redirect_to", p.RedirectTo)
	}
	return a.postResult(ctx, "/signup", q, a.c.key, body)
}

// SignInAnonymously creates an anonymous user. The server must allow anonymous sign-ins.
func (a *Auth) SignInAnonymously(ctx context.Context, data map[string]any) (*AuthResult, error) {
	return a.postResult(ctx, "/signup", nil, a.c.key, authBody{"data": data})
}

// Credentials are the fields of SignInWithPassword.
type Credentials struct {
	Email        string
	Phone        string
	Password     string
	CaptchaToken string
}

// SignInWithPassword signs in with an e-mail (or phone) and a password.
func (a *Auth) SignInWithPassword(ctx context.Context, cr Credentials) (*AuthResult, error) {
	if (cr.Email == "") == (cr.Phone == "") {
		return nil, errors.New("kilerstack auth: give an e-mail or a phone, not both and not none")
	}
	body := authBody{"password": cr.Password}
	if cr.Email != "" {
		body["email"] = cr.Email
	} else {
		body["phone"] = cr.Phone
	}
	if g := captcha(cr.CaptchaToken); g != nil {
		body["gotrue_meta_security"] = g
	}
	return a.postResult(ctx, "/token", url.Values{"grant_type": {"password"}}, a.c.key, body)
}

// IDTokenParams are the fields of SignInWithIDToken.
type IDTokenParams struct {
	Provider    string // "google", "apple", ...
	Token       string
	Nonce       string
	AccessToken string
}

// SignInWithIDToken signs in with an ID token from a native provider SDK.
func (a *Auth) SignInWithIDToken(ctx context.Context, p IDTokenParams) (*AuthResult, error) {
	body := authBody{"provider": p.Provider, "id_token": p.Token, "nonce": p.Nonce, "access_token": p.AccessToken}
	return a.postResult(ctx, "/token", url.Values{"grant_type": {"id_token"}}, a.c.key, body)
}

// OTPParams are the fields of SignInWithOTP.
type OTPParams struct {
	Email        string
	Phone        string
	CreateUser   *bool // default true
	Data         map[string]any
	RedirectTo   string
	CaptchaToken string
	Channel      string
}

// SignInWithOTP sends a magic link or a one-time code. Finish with VerifyOTP (when a code was sent).
func (a *Auth) SignInWithOTP(ctx context.Context, p OTPParams) error {
	if (p.Email == "") == (p.Phone == "") {
		return errors.New("kilerstack auth: give an e-mail or a phone, not both and not none")
	}
	body := authBody{"data": p.Data}
	if p.CreateUser != nil {
		body["create_user"] = *p.CreateUser
	}
	if p.Email != "" {
		body["email"] = p.Email
	} else {
		body["phone"] = p.Phone
		if p.Channel != "" {
			body["channel"] = p.Channel
		}
	}
	if g := captcha(p.CaptchaToken); g != nil {
		body["gotrue_meta_security"] = g
	}
	q := url.Values{}
	if p.RedirectTo != "" {
		q.Set("redirect_to", p.RedirectTo)
	}
	return a.post(ctx, "/otp", q, a.c.key, body, nil)
}

// VerifyParams are the fields of VerifyOTP. Give Email or Phone with Token, or give TokenHash.
type VerifyParams struct {
	Email      string
	Phone      string
	Token      string
	TokenHash  string
	Type       string // "email", "sms", "magiclink", "signup", "recovery", "invite", "email_change", "phone_change"
	RedirectTo string
}

// VerifyOTP checks a code or token hash and signs the user in.
func (a *Auth) VerifyOTP(ctx context.Context, p VerifyParams) (*AuthResult, error) {
	body := authBody{"type": p.Type}
	switch {
	case p.TokenHash != "":
		body["token_hash"] = p.TokenHash
	case p.Email != "":
		body["email"], body["token"] = p.Email, p.Token
	case p.Phone != "":
		body["phone"], body["token"] = p.Phone, p.Token
	default:
		return nil, errors.New("kilerstack auth: give an e-mail, a phone or a token hash")
	}
	if p.RedirectTo != "" {
		body["redirect_to"] = p.RedirectTo
	}
	return a.postResult(ctx, "/verify", nil, a.c.key, body)
}

// ResendParams are the fields of Resend.
type ResendParams struct {
	Type       string // "signup", "email_change", "sms", "phone_change"
	Email      string
	Phone      string
	RedirectTo string
}

// Resend sends a confirmation mail or code again.
func (a *Auth) Resend(ctx context.Context, p ResendParams) error {
	body := authBody{"type": p.Type}
	if p.Email != "" {
		body["email"] = p.Email
	}
	if p.Phone != "" {
		body["phone"] = p.Phone
	}
	q := url.Values{}
	if p.RedirectTo != "" {
		q.Set("redirect_to", p.RedirectTo)
	}
	return a.post(ctx, "/resend", q, a.c.key, body, nil)
}

// OAuthOptions are the options of OAuthURL.
type OAuthOptions struct {
	RedirectTo  string
	Scopes      string
	QueryParams map[string]string
}

// OAuthURL returns the address that starts an OAuth sign-in. Open it in a browser. The user comes back to
// RedirectTo with the tokens in the URL fragment: pass that URL to SessionFromURL.
func (a *Auth) OAuthURL(provider string, o OAuthOptions) string {
	q := url.Values{"provider": {provider}}
	if o.RedirectTo != "" {
		q.Set("redirect_to", o.RedirectTo)
	}
	if o.Scopes != "" {
		q.Set("scopes", o.Scopes)
	}
	for k, v := range o.QueryParams {
		q.Set(k, v)
	}
	return a.url("/authorize") + "?" + q.Encode()
}

// SessionFromURL reads the tokens from the URL an OAuth or magic-link redirect returned and signs the user in.
func (a *Auth) SessionFromURL(ctx context.Context, rawURL string) (*Session, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	vals := u.Query()
	if u.Fragment != "" {
		if f, err := url.ParseQuery(u.Fragment); err == nil {
			for k, v := range f {
				vals[k] = v
			}
		}
	}
	if d := vals.Get("error_description"); d != "" {
		return nil, &APIError{Service: ServiceAuth, Status: 400, Code: vals.Get("error_code"), Message: d}
	}
	if vals.Get("access_token") == "" || vals.Get("refresh_token") == "" {
		return nil, errors.New("kilerstack auth: the URL has no access_token and refresh_token")
	}
	return a.SetSession(ctx, vals.Get("access_token"), vals.Get("refresh_token"))
}

// SignOutScope says which sessions SignOut ends.
type SignOutScope string

// Sign-out scopes.
const (
	ScopeGlobal SignOutScope = "global" // every session of the user
	ScopeLocal  SignOutScope = "local"  // this session only
	ScopeOthers SignOutScope = "others" // every session except this one
)

// SignOut ends the session. The local session goes away even when the server cannot be reached.
func (a *Auth) SignOut(ctx context.Context, scope SignOutScope) error {
	if scope == "" {
		scope = ScopeGlobal
	}
	s := a.CurrentSession()
	if s == nil {
		return nil
	}
	err := a.post(ctx, "/logout", url.Values{"scope": {string(scope)}}, s.AccessToken, nil, nil)
	var ae *APIError
	if errors.As(err, &ae) && (ae.Status == 401 || ae.Status == 403 || ae.Status == 404) {
		err = nil // the session is gone on the server already
	}
	if scope != ScopeOthers {
		a.clearSession(EventSignedOut)
	}
	return err
}

// GetUser asks the server for the signed-in user.
func (a *Auth) GetUser(ctx context.Context) (*User, error) {
	tok := a.accessToken(ctx)
	if tok == "" {
		return nil, ErrNoSession
	}
	var u User
	if _, err := a.c.doJSON(ctx, ServiceAuth, http.MethodGet, a.url("/user"), tok, nil, &u, nil); err != nil {
		return nil, err
	}
	return &u, nil
}

// UserAttributes are the fields UpdateUser changes. Empty fields stay as they are.
type UserAttributes struct {
	Email           string
	Phone           string
	Password        string
	Nonce           string // from Reauthenticate-style flows
	Data            map[string]any
	EmailRedirectTo string
}

// UpdateUser changes the signed-in user.
func (a *Auth) UpdateUser(ctx context.Context, at UserAttributes) (*User, error) {
	s := a.CurrentSession()
	if s == nil {
		return nil, ErrNoSession
	}
	body := authBody{}
	if at.Email != "" {
		body["email"] = at.Email
	}
	if at.Phone != "" {
		body["phone"] = at.Phone
	}
	if at.Password != "" {
		body["password"] = at.Password
	}
	if at.Nonce != "" {
		body["nonce"] = at.Nonce
	}
	if at.Data != nil {
		body["data"] = at.Data
	}
	u := a.url("/user")
	if at.EmailRedirectTo != "" {
		u += "?redirect_to=" + url.QueryEscape(at.EmailRedirectTo)
	}
	var user User
	if _, err := a.c.doJSON(ctx, ServiceAuth, http.MethodPut, u, a.accessToken(ctx), body, &user, nil); err != nil {
		return nil, err
	}
	if cur := a.CurrentSession(); cur != nil {
		cur.User = &user
		a.setSession(cur, EventUserUpdated)
	}
	return &user, nil
}

// ResetPasswordForEmail sends a password recovery mail.
func (a *Auth) ResetPasswordForEmail(ctx context.Context, email, redirectTo string) error {
	q := url.Values{}
	if redirectTo != "" {
		q.Set("redirect_to", redirectTo)
	}
	return a.post(ctx, "/recover", q, a.c.key, authBody{"email": email}, nil)
}

// RefreshSession gets a new access token with the stored refresh token.
func (a *Auth) RefreshSession(ctx context.Context) (*Session, error) {
	s := a.CurrentSession()
	if s == nil || s.RefreshToken == "" {
		return nil, ErrNoSession
	}
	return a.refresh(ctx, s.RefreshToken)
}

func (a *Auth) refresh(ctx context.Context, refreshToken string) (*Session, error) {
	a.refreshM.Lock()
	defer a.refreshM.Unlock()
	// Another caller may have refreshed while this one waited.
	if cur := a.CurrentSession(); cur != nil && cur.RefreshToken != refreshToken && !cur.expiringWithin(10*time.Second) {
		return cur, nil
	}
	var s Session
	if err := a.post(ctx, "/token", url.Values{"grant_type": {"refresh_token"}}, a.c.key, authBody{"refresh_token": refreshToken}, &s); err != nil {
		return nil, err
	}
	a.setSession(&s, EventTokenRefreshed)
	return &s, nil
}

// SetSession signs in with tokens you got elsewhere. An expired access token is refreshed.
func (a *Auth) SetSession(ctx context.Context, accessToken, refreshToken string) (*Session, error) {
	claims, err := jwtClaims(accessToken)
	if err != nil {
		return nil, err
	}
	exp, _ := claims["exp"].(float64)
	if exp > 0 && time.Until(time.Unix(int64(exp), 0)) < 0 {
		if refreshToken == "" {
			return nil, errors.New("kilerstack auth: the access token has expired and there is no refresh token")
		}
		a.refreshM.Lock()
		var s Session
		err := a.post(ctx, "/token", url.Values{"grant_type": {"refresh_token"}}, a.c.key, authBody{"refresh_token": refreshToken}, &s)
		a.refreshM.Unlock()
		if err != nil {
			return nil, err
		}
		a.setSession(&s, EventSignedIn)
		return &s, nil
	}
	var u User
	if _, err := a.c.doJSON(ctx, ServiceAuth, http.MethodGet, a.url("/user"), accessToken, nil, &u, nil); err != nil {
		return nil, err
	}
	s := &Session{AccessToken: accessToken, RefreshToken: refreshToken, TokenType: "bearer", ExpiresAt: int64(exp), User: &u}
	if exp > 0 {
		s.ExpiresIn = int64(exp) - time.Now().Unix()
	}
	a.setSession(s, EventSignedIn)
	return s, nil
}

// jwtClaims decodes the payload of a JWT. It does not check the signature.
func jwtClaims(tok string) (map[string]any, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return nil, errors.New("kilerstack auth: the access token is not a JWT")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("kilerstack auth: the access token is not a JWT")
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, errors.New("kilerstack auth: the access token is not a JWT")
	}
	return m, nil
}
