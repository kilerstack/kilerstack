package kilerstack

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type authSrv struct {
	rec      *recorder
	tokens   atomic.Int32
	failNext atomic.Bool
}

func newAuthClient(t *testing.T, opts ...Option) (*Client, *authSrv) {
	as := &authSrv{}
	as.rec = &recorder{h: func(w http.ResponseWriter, r *http.Request, rec recorded) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth/v1/token"):
			n := as.tokens.Add(1)
			if as.failNext.Load() {
				writeJSON(w, 400, map[string]any{"error": "invalid_grant", "error_description": "Invalid Refresh Token: Already Used"})
				return
			}
			g := r.URL.Query().Get("grant_type")
			exp := int64(3600)
			if g == "password" || g == "refresh_token" {
				writeJSON(w, 200, sessionJSON(tokenExpiringIn(time.Duration(exp)*time.Second), "refresh-"+string(rune('0'+n)), exp))
				return
			}
			writeJSON(w, 200, sessionJSON(tokenExpiringIn(time.Hour), "r-id", exp))
		case strings.HasSuffix(r.URL.Path, "/auth/v1/signup"):
			if strings.Contains(string(rec.Body), `"confirm"`) {
				writeJSON(w, 200, map[string]any{"id": "u2", "email": "x@y.z", "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"})
				return
			}
			writeJSON(w, 200, sessionJSON(tokenExpiringIn(time.Hour), "r0", 3600))
		case strings.HasSuffix(r.URL.Path, "/auth/v1/user") && r.Method == http.MethodGet:
			writeJSON(w, 200, map[string]any{"id": "u1", "email": "a@b.c", "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"})
		case strings.HasSuffix(r.URL.Path, "/auth/v1/user") && r.Method == http.MethodPut:
			writeJSON(w, 200, map[string]any{"id": "u1", "email": "a@b.c", "user_metadata": map[string]any{"n": "v"}, "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"})
		case strings.HasSuffix(r.URL.Path, "/auth/v1/logout"):
			w.WriteHeader(204)
		default:
			writeJSON(w, 200, map[string]any{})
		}
	}}
	c, _ := newTestClient(t, as.rec, opts...)
	return c, as
}

func signIn(t *testing.T, c *Client) *AuthResult {
	t.Helper()
	res, err := c.Auth.SignInWithPassword(context.Background(), Credentials{Email: "a@b.c", Password: "pw"})
	mustNoErr(t, err)
	return res
}

func TestSignInWithPasswordStoresSessionAndSendsToken(t *testing.T) {
	c, as := newAuthClient(t)
	var events []AuthEvent
	c.Auth.OnAuthStateChange(func(e AuthEvent, s *Session) {
		events = append(events, e)
		if s == nil {
			t.Error("SIGNED_IN needs a session")
		}
	})
	res := signIn(t, c)
	if res.Session == nil || res.User == nil || res.User.ID != "u1" {
		t.Fatalf("result: %+v", res)
	}
	r := as.rec.last()
	mustEq(t, "path", r.Path, "/p/abc/auth/v1/token")
	mustEq(t, "query", r.Query, "grant_type=password")
	mustEq(t, "body email", r.json(t)["email"], any("a@b.c"))
	mustEq(t, "auth header before sign-in", r.Header.Get("Authorization"), "Bearer anon-key")
	mustEq(t, "events", len(events), 1)
	mustEq(t, "event", events[0], EventSignedIn)

	s := c.Auth.CurrentSession()
	if s == nil || s.ExpiresAt == 0 || s.TokenType != "bearer" {
		t.Fatalf("session: %+v", s)
	}
	_, err := c.Auth.GetUser(context.Background())
	mustNoErr(t, err)
	mustEq(t, "bearer after sign-in", as.rec.last().Header.Get("Authorization"), "Bearer "+s.AccessToken)
}

func TestSignInRequiresOneIdentifier(t *testing.T) {
	c, _ := newAuthClient(t)
	ctx := context.Background()
	if _, err := c.Auth.SignInWithPassword(ctx, Credentials{Password: "x"}); err == nil {
		t.Fatal("no identifier must fail")
	}
	if _, err := c.Auth.SignInWithPassword(ctx, Credentials{Email: "a", Phone: "b", Password: "x"}); err == nil {
		t.Fatal("two identifiers must fail")
	}
	if _, err := c.Auth.SignUp(ctx, SignUpParams{Password: "x"}); err == nil {
		t.Fatal("sign-up without identifier must fail")
	}
	if err := c.Auth.SignInWithOTP(ctx, OTPParams{}); err == nil {
		t.Fatal("otp without identifier must fail")
	}
}

func TestSignUpWithAndWithoutSession(t *testing.T) {
	c, as := newAuthClient(t)
	ctx := context.Background()
	res, err := c.Auth.SignUp(ctx, SignUpParams{Email: "a@b.c", Password: "pw", Data: map[string]any{"n": 1}, RedirectTo: "myapp://x", CaptchaToken: "cap"})
	mustNoErr(t, err)
	if res.Session == nil {
		t.Fatal("expected a session")
	}
	r := as.rec.last()
	mustEq(t, "redirect", r.Query, "redirect_to=myapp%3A%2F%2Fx")
	body := r.json(t)
	mustEq(t, "captcha", body["gotrue_meta_security"].(map[string]any)["captcha_token"], any("cap"))
	mustEq(t, "data", body["data"].(map[string]any)["n"], any(float64(1)))

	c2, _ := newAuthClient(t)
	res, err = c2.Auth.SignUp(ctx, SignUpParams{Email: "confirm@b.c", Password: "pw", Data: map[string]any{"confirm": true}})
	mustNoErr(t, err)
	if res.Session != nil || res.User == nil || res.User.ID != "u2" {
		t.Fatalf("user only: %+v", res)
	}
	if c2.Auth.CurrentSession() != nil {
		t.Fatal("no session must be stored")
	}
}

func TestOTPVerifyResendRecover(t *testing.T) {
	c, as := newAuthClient(t)
	ctx := context.Background()
	no := false
	mustNoErr(t, c.Auth.SignInWithOTP(ctx, OTPParams{Email: "a@b.c", CreateUser: &no, RedirectTo: "https://app/cb"}))
	r := as.rec.last()
	mustEq(t, "otp path", r.Path, "/p/abc/auth/v1/otp")
	mustEq(t, "create_user", r.json(t)["create_user"], any(false))
	mustEq(t, "otp redirect", r.Query, "redirect_to=https%3A%2F%2Fapp%2Fcb")

	mustNoErr(t, c.Auth.SignInWithOTP(ctx, OTPParams{Phone: "+15550001", Channel: "whatsapp"}))
	mustEq(t, "phone channel", as.rec.last().json(t)["channel"], any("whatsapp"))

	_, err := c.Auth.VerifyOTP(ctx, VerifyParams{Email: "a@b.c", Token: "123456", Type: "email"})
	mustNoErr(t, err)
	r = as.rec.last()
	mustEq(t, "verify path", r.Path, "/p/abc/auth/v1/verify")
	mustEq(t, "verify token", r.json(t)["token"], any("123456"))
	_, err = c.Auth.VerifyOTP(ctx, VerifyParams{TokenHash: "h", Type: "recovery"})
	mustNoErr(t, err)
	mustEq(t, "token hash", as.rec.last().json(t)["token_hash"], any("h"))
	if _, err := c.Auth.VerifyOTP(ctx, VerifyParams{Type: "email"}); err == nil {
		t.Fatal("verify without identifier must fail")
	}

	mustNoErr(t, c.Auth.Resend(ctx, ResendParams{Type: "signup", Email: "a@b.c"}))
	mustEq(t, "resend path", as.rec.last().Path, "/p/abc/auth/v1/resend")
	mustNoErr(t, c.Auth.ResetPasswordForEmail(ctx, "a@b.c", "https://app/reset"))
	r = as.rec.last()
	mustEq(t, "recover path", r.Path, "/p/abc/auth/v1/recover")
	mustEq(t, "recover query", r.Query, "redirect_to=https%3A%2F%2Fapp%2Freset")
}

func TestSignInWithIDToken(t *testing.T) {
	c, as := newAuthClient(t)
	_, err := c.Auth.SignInWithIDToken(context.Background(), IDTokenParams{Provider: "google", Token: "idt", Nonce: "n"})
	mustNoErr(t, err)
	r := as.rec.last()
	mustEq(t, "query", r.Query, "grant_type=id_token")
	mustEq(t, "provider", r.json(t)["provider"], any("google"))
	mustEq(t, "id_token", r.json(t)["id_token"], any("idt"))
}

func TestOAuthURLAndSessionFromURL(t *testing.T) {
	c, as := newAuthClient(t)
	u, err := url.Parse(c.Auth.OAuthURL("github", OAuthOptions{RedirectTo: "myapp://cb", Scopes: "repo", QueryParams: map[string]string{"prompt": "consent"}}))
	mustNoErr(t, err)
	mustEq(t, "path", u.Path, "/p/abc/auth/v1/authorize")
	q := u.Query()
	mustEq(t, "provider", q.Get("provider"), "github")
	mustEq(t, "redirect_to", q.Get("redirect_to"), "myapp://cb")
	mustEq(t, "scopes", q.Get("scopes"), "repo")
	mustEq(t, "extra", q.Get("prompt"), "consent")

	ctx := context.Background()
	access := tokenExpiringIn(time.Hour)
	s, err := c.Auth.SessionFromURL(ctx, "myapp://cb#access_token="+access+"&refresh_token=rr&expires_in=3600&token_type=bearer")
	mustNoErr(t, err)
	mustEq(t, "refresh", s.RefreshToken, "rr")
	mustEq(t, "user fetched", as.rec.last().Path, "/p/abc/auth/v1/user")
	if s.User == nil || s.User.ID != "u1" {
		t.Fatalf("user: %+v", s.User)
	}
	_, err = c.Auth.SessionFromURL(ctx, "myapp://cb#error=access_denied&error_code=bad&error_description=Nope")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Message != "Nope" || ae.Code != "bad" {
		t.Fatalf("error redirect: %v", err)
	}
	if _, err := c.Auth.SessionFromURL(ctx, "myapp://cb"); err == nil {
		t.Fatal("a URL without tokens must fail")
	}
}

func TestSetSessionRefreshesAnExpiredToken(t *testing.T) {
	c, as := newAuthClient(t)
	expired := tokenExpiringIn(-time.Hour)
	s, err := c.Auth.SetSession(context.Background(), expired, "rt")
	mustNoErr(t, err)
	mustEq(t, "grant", as.rec.last().Query, "grant_type=refresh_token")
	if s.AccessToken == expired {
		t.Fatal("the expired token must be replaced")
	}
	if _, err := c.Auth.SetSession(context.Background(), "not-a-jwt", "rt"); err == nil {
		t.Fatal("garbage must fail")
	}
	c2, _ := newAuthClient(t)
	if _, err := c2.Auth.SetSession(context.Background(), expired, ""); err == nil {
		t.Fatal("expired without refresh token must fail")
	}
}

func TestLazyRefreshAndAutoRefreshOff(t *testing.T) {
	ctx := context.Background()
	for _, auto := range []bool{true, false} {
		c, as := newAuthClient(t, WithAutoRefresh(auto))
		// A session that ends in 5 seconds counts as expiring.
		c.Auth.setSession(&Session{AccessToken: tokenExpiringIn(5 * time.Second), RefreshToken: "rt", ExpiresAt: time.Now().Add(5 * time.Second).Unix()}, EventSignedIn)
		_, err := c.From("t").Select("*").Execute(ctx)
		mustNoErr(t, err)
		refreshed := as.tokens.Load() == 1
		mustEq(t, "refreshed when auto="+map[bool]string{true: "on", false: "off"}[auto], refreshed, auto)
	}
}

func TestRefreshIsSingleFlight(t *testing.T) {
	c, as := newAuthClient(t)
	c.Auth.setSession(&Session{AccessToken: tokenExpiringIn(2 * time.Second), RefreshToken: "rt", ExpiresAt: time.Now().Add(2 * time.Second).Unix()}, EventSignedIn)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.From("t").Select("*").Execute(context.Background())
		}()
	}
	wg.Wait()
	mustEq(t, "token requests", as.tokens.Load(), int32(1))
}

func TestBackgroundRefreshTimer(t *testing.T) {
	c, as := newAuthClient(t)
	c.Auth.margin = 700 * time.Millisecond
	var got sync.Mutex
	var events []AuthEvent
	c.Auth.OnAuthStateChange(func(e AuthEvent, _ *Session) { got.Lock(); events = append(events, e); got.Unlock() })
	c.Auth.setSession(&Session{AccessToken: tokenExpiringIn(time.Second), RefreshToken: "rt", ExpiresAt: time.Now().Add(1100 * time.Millisecond).Unix(), ExpiresIn: 1}, EventSignedIn)
	eventually(t, "the timer refresh", func() bool { return as.tokens.Load() >= 1 })
	eventually(t, "TOKEN_REFRESHED", func() bool {
		got.Lock()
		defer got.Unlock()
		return len(events) >= 2 && events[1] == EventTokenRefreshed
	})
}

func TestAutoRefreshOffNeverRunsTheTimer(t *testing.T) {
	c, as := newAuthClient(t, WithAutoRefresh(false))
	c.Auth.margin = 900 * time.Millisecond
	c.Auth.setSession(&Session{AccessToken: tokenExpiringIn(time.Second), RefreshToken: "rt", ExpiresAt: time.Now().Add(1 * time.Second).Unix()}, EventSignedIn)
	time.Sleep(1500 * time.Millisecond)
	mustEq(t, "token requests", as.tokens.Load(), int32(0))
}

func TestFailedRefreshSignsOut(t *testing.T) {
	c, as := newAuthClient(t)
	signIn(t, c)
	as.failNext.Store(true)
	var events []AuthEvent
	var mu sync.Mutex
	c.Auth.OnAuthStateChange(func(e AuthEvent, _ *Session) { mu.Lock(); events = append(events, e); mu.Unlock() })
	_, err := c.Auth.RefreshSession(context.Background())
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("refresh error: %v", err)
	}
	// The explicit call returns the error. The background path signs out on a 4xx answer.
	c.Auth.backgroundRefresh(c.Auth.CurrentSession().RefreshToken)
	if c.Auth.CurrentSession() != nil {
		t.Fatal("the session must be gone")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 1 || events[0] != EventSignedOut {
		t.Fatalf("events: %v", events)
	}
}

func TestSignOutScopesAndClearing(t *testing.T) {
	c, as := newAuthClient(t)
	ctx := context.Background()
	signIn(t, c)
	tok := c.Auth.CurrentSession().AccessToken
	mustNoErr(t, c.Auth.SignOut(ctx, ScopeOthers))
	r := as.rec.last()
	mustEq(t, "scope others", r.Query, "scope=others")
	mustEq(t, "token used", r.Header.Get("Authorization"), "Bearer "+tok)
	if c.Auth.CurrentSession() == nil {
		t.Fatal("scope others keeps the session")
	}
	mustNoErr(t, c.Auth.SignOut(ctx, ""))
	mustEq(t, "default scope", as.rec.last().Query, "scope=global")
	if c.Auth.CurrentSession() != nil {
		t.Fatal("the session must be gone")
	}
	mustNoErr(t, c.Auth.SignOut(ctx, ScopeLocal)) // nobody signed in: nothing to do
	if _, err := c.Auth.GetUser(ctx); !errors.Is(err, ErrNoSession) {
		t.Fatalf("GetUser without session: %v", err)
	}
	// A 401 from the server is not an error: the session was gone already.
	c2, as2 := newAuthClient(t)
	signIn(t, c2)
	as2.rec.h = func(w http.ResponseWriter, r *http.Request, _ recorded) {
		writeJSON(w, 401, map[string]any{"msg": "bad jwt"})
	}
	mustNoErr(t, c2.Auth.SignOut(ctx, ScopeGlobal))
	if c2.Auth.CurrentSession() != nil {
		t.Fatal("session must be cleared even after a 401")
	}
}

func TestUpdateUserEmitsEvent(t *testing.T) {
	c, as := newAuthClient(t)
	signIn(t, c)
	var got []AuthEvent
	c.Auth.OnAuthStateChange(func(e AuthEvent, s *Session) {
		got = append(got, e)
		if s.User.UserMetadata["n"] != "v" {
			t.Errorf("session user not updated: %+v", s.User)
		}
	})
	u, err := c.Auth.UpdateUser(context.Background(), UserAttributes{Password: "new", Data: map[string]any{"n": "v"}, EmailRedirectTo: "https://app"})
	mustNoErr(t, err)
	mustEq(t, "metadata", u.UserMetadata["n"], any("v"))
	r := as.rec.last()
	mustEq(t, "method", r.Method, "PUT")
	mustEq(t, "query", r.Query, "redirect_to=https%3A%2F%2Fapp")
	mustEq(t, "password", r.json(t)["password"], any("new"))
	if len(got) != 1 || got[0] != EventUserUpdated {
		t.Fatalf("events: %v", got)
	}
	c2, _ := newAuthClient(t)
	if _, err := c2.Auth.UpdateUser(context.Background(), UserAttributes{Password: "x"}); !errors.Is(err, ErrNoSession) {
		t.Fatalf("no session: %v", err)
	}
}

func TestUnsubscribe(t *testing.T) {
	c, _ := newAuthClient(t)
	n := 0
	off := c.Auth.OnAuthStateChange(func(AuthEvent, *Session) { n++ })
	signIn(t, c)
	off()
	signIn(t, c)
	mustEq(t, "calls", n, 1)
}

type countingStore struct {
	mu          sync.Mutex
	s           *Session
	sets, rmovs int
}

func (c *countingStore) Get() (*Session, error) { c.mu.Lock(); defer c.mu.Unlock(); return c.s, nil }
func (c *countingStore) Set(s *Session) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := *s
	c.s = &cp
	c.sets++
	return nil
}
func (c *countingStore) Remove() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.s = nil
	c.rmovs++
	return nil
}

func TestCustomSessionStorage(t *testing.T) {
	st := &countingStore{s: &Session{AccessToken: tokenExpiringIn(time.Hour), RefreshToken: "stored", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	c, as := newAuthClient(t, WithSessionStorage(st))
	if s := c.Auth.CurrentSession(); s == nil || s.RefreshToken != "stored" {
		t.Fatalf("the stored session must load: %+v", s)
	}
	_, _ = c.From("t").Select("*").Execute(context.Background())
	mustEq(t, "stored token is used", as.rec.last().Header.Get("Authorization"), "Bearer "+st.s.AccessToken)
	signIn(t, c)
	mustEq(t, "sets", st.sets, 1)
	mustNoErr(t, c.Auth.SignOut(context.Background(), ScopeLocal))
	mustEq(t, "removes", st.rmovs, 1)
}

func TestAdminUsesKeyAndParsesLists(t *testing.T) {
	rec := &recorder{h: func(w http.ResponseWriter, r *http.Request, _ recorded) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/admin/users") && r.Method == http.MethodGet:
			w.Header().Set("X-Total-Count", "25")
			w.Header().Set("Link", `<http://x/admin/users?page=3&per_page=10>; rel="next", <http://x/admin/users?page=3&per_page=10>; rel="last"`)
			writeJSON(w, 200, map[string]any{"users": []any{map[string]any{"id": "a"}, map[string]any{"id": "b"}}, "aud": "authenticated"})
		case strings.HasSuffix(r.URL.Path, "/admin/generate_link"):
			writeJSON(w, 200, map[string]any{"action_link": "http://x/verify?token=t", "email_otp": "123456", "hashed_token": "h", "redirect_to": "http://app", "verification_type": "magiclink", "id": "u9", "email": "e@x.y"})
		default:
			writeJSON(w, 200, map[string]any{"id": "u1", "email": "e@x.y"})
		}
	}}
	c, _ := newTestClient(t, rec)
	ctx := context.Background()
	// A signed-in user must not change what the admin API sends.
	c.Auth.setSession(&Session{AccessToken: tokenExpiringIn(time.Hour), ExpiresAt: time.Now().Add(time.Hour).Unix()}, EventSignedIn)

	l, err := c.Auth.Admin.ListUsers(ctx, 2, 10)
	mustNoErr(t, err)
	mustEq(t, "auth header", rec.last().Header.Get("Authorization"), "Bearer anon-key")
	mustEq(t, "query", rec.last().Query, "page=2&per_page=10")
	if len(l.Users) != 2 || l.Total != 25 || l.NextPage != 3 || l.LastPage != 3 {
		t.Fatalf("list: %+v", l)
	}
	yes := true
	_, err = c.Auth.Admin.CreateUser(ctx, AdminUserAttributes{Email: "e@x.y", Password: "pw", EmailConfirm: &yes, UserMetadata: map[string]any{"a": 1}})
	mustNoErr(t, err)
	b := rec.last().json(t)
	mustEq(t, "email_confirm", b["email_confirm"], any(true))
	if _, has := b["phone"]; has {
		t.Fatal("empty fields must be left out")
	}
	_, err = c.Auth.Admin.UpdateUserByID(ctx, "u1", AdminUserAttributes{BanDuration: "24h"})
	mustNoErr(t, err)
	mustEq(t, "update", rec.last().Method+" "+rec.last().Path, "PUT /p/abc/auth/v1/admin/users/u1")
	mustNoErr(t, c.Auth.Admin.DeleteUser(ctx, "u1", true))
	mustEq(t, "delete body", rec.last().json(t)["should_soft_delete"], any(true))
	_, err = c.Auth.Admin.InviteUserByEmail(ctx, "i@x.y", nil, "https://app")
	mustNoErr(t, err)
	mustEq(t, "invite", rec.last().Path+"?"+rec.last().Query, "/p/abc/auth/v1/invite?redirect_to=https%3A%2F%2Fapp")
	g, err := c.Auth.Admin.GenerateLink(ctx, GenerateLinkParams{Type: "magiclink", Email: "e@x.y"})
	mustNoErr(t, err)
	if g.ActionLink == "" || g.EmailOTP != "123456" || g.HashedToken != "h" || g.User.ID != "u9" {
		t.Fatalf("link: %+v", g)
	}
}

func TestMFAFlow(t *testing.T) {
	var verified atomic.Bool
	rec := &recorder{h: func(w http.ResponseWriter, r *http.Request, rec recorded) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/factors") && r.Method == http.MethodPost:
			writeJSON(w, 200, map[string]any{"id": "f1", "type": "totp", "friendly_name": "phone", "totp": map[string]any{"qr_code": "data:image/svg+xml;utf-8,<svg/>", "secret": "JBSWY3DP", "uri": "otpauth://totp/x"}})
		case strings.HasSuffix(r.URL.Path, "/challenge"):
			writeJSON(w, 200, map[string]any{"id": "c1", "expires_at": time.Now().Add(time.Minute).Unix()})
		case strings.HasSuffix(r.URL.Path, "/verify"):
			verified.Store(true)
			s := sessionJSON(fakeJWT(map[string]any{"role": "authenticated", "aal": "aal2", "amr": []any{map[string]any{"method": "totp"}}, "exp": time.Now().Add(time.Hour).Unix()}), "r2", 3600)
			writeJSON(w, 200, s)
		case strings.HasSuffix(r.URL.Path, "/user"):
			st := "unverified"
			if verified.Load() {
				st = "verified"
			}
			writeJSON(w, 200, map[string]any{"id": "u1", "factors": []any{map[string]any{"id": "f1", "factor_type": "totp", "status": st}}})
		default:
			w.WriteHeader(204)
		}
	}}
	c, _ := newTestClient(t, rec)
	ctx := context.Background()
	if _, err := c.Auth.MFA.Enroll(ctx, EnrollParams{}); !errors.Is(err, ErrNoSession) {
		t.Fatalf("enroll without session: %v", err)
	}
	c.Auth.setSession(&Session{AccessToken: tokenExpiringIn(time.Hour), ExpiresAt: time.Now().Add(time.Hour).Unix()}, EventSignedIn)
	var events []AuthEvent
	c.Auth.OnAuthStateChange(func(e AuthEvent, _ *Session) { events = append(events, e) })

	f, err := c.Auth.MFA.Enroll(ctx, EnrollParams{FriendlyName: "phone", Issuer: "app"})
	mustNoErr(t, err)
	mustEq(t, "enroll body", rec.last().json(t)["factor_type"], any("totp"))
	mustEq(t, "secret", f.TOTP.Secret, "JBSWY3DP")

	lv, err := c.Auth.MFA.GetAuthenticatorAssuranceLevel(ctx)
	mustNoErr(t, err)
	mustEq(t, "level before", lv.Current+"/"+lv.Next, "aal1/aal1")

	s, err := c.Auth.MFA.ChallengeAndVerify(ctx, f.ID, "123456")
	mustNoErr(t, err)
	mustEq(t, "verify body", rec.last().json(t)["challenge_id"], any("c1"))
	mustEq(t, "verify path", rec.last().Path, "/p/abc/auth/v1/factors/f1/verify")
	mustEq(t, "new refresh token", s.RefreshToken, "r2")
	if len(events) != 1 || events[0] != EventMFAChallengeVerified {
		t.Fatalf("events: %v", events)
	}
	lv, err = c.Auth.MFA.GetAuthenticatorAssuranceLevel(ctx)
	mustNoErr(t, err)
	mustEq(t, "level after", lv.Current+"/"+lv.Next, "aal2/aal2")
	mustEq(t, "amr", strings.Join(lv.AMR, ","), "totp")
	mustNoErr(t, c.Auth.MFA.Unenroll(ctx, "f1"))
	mustEq(t, "unenroll", rec.last().Method+" "+rec.last().Path, "DELETE /p/abc/auth/v1/factors/f1")
}
