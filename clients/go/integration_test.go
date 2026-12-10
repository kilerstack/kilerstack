//go:build integration

// These tests run against a real kilerstack project. scripts/integration.sh starts one and sets
// KILERSTACK_TEST_URL, KILERSTACK_TEST_ANON_KEY and KILERSTACK_TEST_SERVICE_KEY.
package kilerstack_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	ks "github.com/kilerstack/kilerstack/clients/go"
)

func env(t *testing.T, k string) string {
	t.Helper()
	v := os.Getenv(k)
	if v == "" {
		t.Skipf("%s is not set: run scripts/integration.sh", k)
	}
	return v
}

func newClient(t *testing.T, service bool, opts ...ks.Option) *ks.Client {
	t.Helper()
	key := env(t, "KILERSTACK_TEST_ANON_KEY")
	if service {
		key = env(t, "KILERSTACK_TEST_SERVICE_KEY")
	}
	c, err := ks.NewClient(env(t, "KILERSTACK_TEST_URL"), key, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

var stamp = time.Now().UnixNano()

func uniq(prefix string) string { return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano()) }

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// signedInUser creates a user through the admin API and signs a fresh client in.
func signedInUser(t *testing.T) (*ks.Client, *ks.User) {
	t.Helper()
	ctx := ctxT(t)
	admin := newClient(t, true)
	yes := true
	email := uniq("u") + "@example.com"
	u, err := admin.Auth.Admin.CreateUser(ctx, ks.AdminUserAttributes{Email: email, Password: "a-long-password-1", EmailConfirm: &yes})
	noErr(t, err)
	t.Cleanup(func() { _ = admin.Auth.Admin.DeleteUser(context.Background(), u.ID, false) })
	c := newClient(t, false)
	res, err := c.Auth.SignInWithPassword(ctx, ks.Credentials{Email: email, Password: "a-long-password-1"})
	noErr(t, err)
	if res.Session == nil || res.User == nil || res.User.ID != u.ID {
		t.Fatalf("sign in result: %+v", res)
	}
	return c, u
}

// ---- auth ----

func TestAuthFlow(t *testing.T) {
	ctx := ctxT(t)
	c := newClient(t, false)
	var mu sync.Mutex
	var events []ks.AuthEvent
	c.Auth.OnAuthStateChange(func(e ks.AuthEvent, _ *ks.Session) { mu.Lock(); events = append(events, e); mu.Unlock() })

	email := uniq("flow") + "@example.com"
	res, err := c.Auth.SignUp(ctx, ks.SignUpParams{Email: email, Password: "a-long-password-1", Data: map[string]any{"nick": "ann"}})
	noErr(t, err)
	if res.Session == nil {
		t.Skip("the project asks for e-mail confirmation: no session after sign-up")
	}
	if res.User.UserMetadata["nick"] != "ann" {
		t.Fatalf("metadata: %v", res.User.UserMetadata)
	}
	u, err := c.Auth.GetUser(ctx)
	noErr(t, err)
	if u.Email != email {
		t.Fatalf("user: %+v", u)
	}

	u, err = c.Auth.UpdateUser(ctx, ks.UserAttributes{Data: map[string]any{"nick": "bob"}})
	noErr(t, err)
	if u.UserMetadata["nick"] != "bob" {
		t.Fatalf("update: %v", u.UserMetadata)
	}

	old := c.Auth.CurrentSession().RefreshToken
	s, err := c.Auth.RefreshSession(ctx)
	noErr(t, err)
	if s.RefreshToken == old || s.AccessToken == "" {
		t.Fatal("refresh gave no new tokens")
	}

	noErr(t, c.Auth.SignOut(ctx, ks.ScopeLocal))
	if c.Auth.CurrentSession() != nil {
		t.Fatal("the session must be gone")
	}
	_, err = c.Auth.SignInWithPassword(ctx, ks.Credentials{Email: email, Password: "wrong-password"})
	var ae *ks.APIError
	if !errors.As(err, &ae) || ae.Status != 400 || ae.Code != "invalid_credentials" {
		t.Fatalf("wrong password: %v", err)
	}
	_, err = c.Auth.SignInWithPassword(ctx, ks.Credentials{Email: email, Password: "a-long-password-1"})
	noErr(t, err)

	mu.Lock()
	defer mu.Unlock()
	want := []ks.AuthEvent{ks.EventSignedIn, ks.EventUserUpdated, ks.EventTokenRefreshed, ks.EventSignedOut, ks.EventSignedIn}
	if fmt.Sprint(events) != fmt.Sprint(want) {
		t.Fatalf("events %v, want %v", events, want)
	}
}

func TestAuthAdminAndOTP(t *testing.T) {
	ctx := ctxT(t)
	admin := newClient(t, true)
	email := uniq("adm") + "@example.com"
	yes := true
	u, err := admin.Auth.Admin.CreateUser(ctx, ks.AdminUserAttributes{Email: email, Password: "a-long-password-1", EmailConfirm: &yes, UserMetadata: map[string]any{"k": "v"}})
	noErr(t, err)
	defer admin.Auth.Admin.DeleteUser(context.Background(), u.ID, false)

	got, err := admin.Auth.Admin.GetUserByID(ctx, u.ID)
	noErr(t, err)
	if got.Email != email {
		t.Fatalf("get: %+v", got)
	}
	list, err := admin.Auth.Admin.ListUsers(ctx, 1, 1)
	noErr(t, err)
	if len(list.Users) != 1 {
		t.Fatalf("list: %+v", list)
	}
	t.Logf("list: total=%d next=%d last=%d", list.Total, list.NextPage, list.LastPage)
	_, err = admin.Auth.Admin.UpdateUserByID(ctx, u.ID, ks.AdminUserAttributes{UserMetadata: map[string]any{"k": "w"}})
	noErr(t, err)

	link, err := admin.Auth.Admin.GenerateLink(ctx, ks.GenerateLinkParams{Type: "magiclink", Email: email})
	noErr(t, err)
	if link.ActionLink == "" || link.EmailOTP == "" || link.User.ID != u.ID {
		t.Fatalf("link: %+v", link)
	}
	c := newClient(t, false)
	res, err := c.Auth.VerifyOTP(ctx, ks.VerifyParams{Email: email, Token: link.EmailOTP, Type: "email"})
	noErr(t, err)
	if res.Session == nil || res.User.ID != u.ID {
		t.Fatalf("verify: %+v", res)
	}
	noErr(t, c.Auth.SignOut(ctx, ks.ScopeLocal))

	// A hashed token works too.
	link, err = admin.Auth.Admin.GenerateLink(ctx, ks.GenerateLinkParams{Type: "magiclink", Email: email})
	noErr(t, err)
	res, err = c.Auth.VerifyOTP(ctx, ks.VerifyParams{TokenHash: link.HashedToken, Type: "magiclink"})
	noErr(t, err)
	if res.Session == nil {
		t.Fatal("no session from the token hash")
	}

	noErr(t, admin.Auth.Admin.DeleteUser(ctx, u.ID, false))
	_, err = admin.Auth.Admin.GetUserByID(ctx, u.ID)
	var ae *ks.APIError
	if !errors.As(err, &ae) || ae.Status != 404 {
		t.Fatalf("deleted user: %v", err)
	}
}

func TestAuthSetSessionAndSessionStorage(t *testing.T) {
	ctx := ctxT(t)
	c1, _ := signedInUser(t)
	s := c1.Auth.CurrentSession()
	c2 := newClient(t, false)
	got, err := c2.Auth.SetSession(ctx, s.AccessToken, s.RefreshToken)
	noErr(t, err)
	if got.User == nil || got.User.ID != s.User.ID {
		t.Fatalf("set session: %+v", got)
	}
	u, err := c2.Auth.GetUser(ctx)
	noErr(t, err)
	if u.ID != s.User.ID {
		t.Fatal("wrong user")
	}
	// The same storage gives a second client the session.
	st := ks.NewMemoryStorage()
	_ = st.Set(s)
	c3 := newClient(t, false, ks.WithSessionStorage(st), ks.WithAutoRefresh(false))
	if c3.Auth.CurrentSession() == nil || c3.Auth.CurrentSession().AccessToken != s.AccessToken {
		t.Fatal("the stored session was not loaded")
	}
}

func totp(secret string, at time.Time) string {
	key, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.ReplaceAll(secret, " ", "")))
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(at.Unix()/30))
	m := hmac.New(sha1.New, key)
	m.Write(b[:])
	h := m.Sum(nil)
	o := h[len(h)-1] & 0x0f
	n := (uint32(h[o])&0x7f)<<24 | uint32(h[o+1])<<16 | uint32(h[o+2])<<8 | uint32(h[o+3])
	return fmt.Sprintf("%06d", n%1000000)
}

func TestAuthMFA(t *testing.T) {
	ctx := ctxT(t)
	c, _ := signedInUser(t)
	f, err := c.Auth.MFA.Enroll(ctx, ks.EnrollParams{FriendlyName: "phone"})
	noErr(t, err)
	if f.ID == "" || f.TOTP.Secret == "" || !strings.HasPrefix(f.TOTP.URI, "otpauth://") {
		t.Fatalf("enroll: %+v", f)
	}
	lv, err := c.Auth.MFA.GetAuthenticatorAssuranceLevel(ctx)
	noErr(t, err)
	if lv.Current != "aal1" {
		t.Fatalf("level: %+v", lv)
	}
	s, err := c.Auth.MFA.ChallengeAndVerify(ctx, f.ID, totp(f.TOTP.Secret, time.Now()))
	noErr(t, err)
	if s.AccessToken == "" {
		t.Fatal("no session")
	}
	lv, err = c.Auth.MFA.GetAuthenticatorAssuranceLevel(ctx)
	noErr(t, err)
	if lv.Current != "aal2" {
		t.Fatalf("level after verify: %+v", lv)
	}
	_, err = c.Auth.MFA.ChallengeAndVerify(ctx, f.ID, "000000")
	if err == nil {
		t.Fatal("a wrong code must fail")
	}
	factors, err := c.Auth.MFA.ListFactors(ctx)
	noErr(t, err)
	if len(factors) != 1 || factors[0].Status != "verified" {
		t.Fatalf("factors: %+v", factors)
	}
	noErr(t, c.Auth.MFA.Unenroll(ctx, f.ID))
}

func TestOAuthURL(t *testing.T) {
	c := newClient(t, false)
	u := c.Auth.OAuthURL("google", ks.OAuthOptions{RedirectTo: "myapp://cb", Scopes: "email"})
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(u)
	noErr(t, err)
	resp.Body.Close()
	// Without a provider configured the server answers with an error redirect or a 4xx: it must be reachable.
	t.Logf("authorize answered %d %s", resp.StatusCode, resp.Header.Get("Location"))
	if resp.StatusCode >= 500 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

// ---- rest ----

type item struct {
	ID   int     `json:"id"`
	Name string  `json:"name"`
	Qty  *int    `json:"qty"`
	Note *string `json:"note"`
}

func TestRestCRUD(t *testing.T) {
	ctx := ctxT(t)
	svc := newClient(t, true)
	base := int(stamp%1000000) * 10
	rows := []item{{ID: base + 1, Name: "apple"}, {ID: base + 2, Name: "banana"}, {ID: base + 3, Name: "cherry"}}
	q2, q9 := 2, 9
	rows[0].Qty, rows[1].Qty, rows[2].Qty = &q2, &q9, &q9
	t.Cleanup(func() {
		_, _ = svc.From("items").Delete().Gte("id", base).Lte("id", base+9).Execute(context.Background())
	})

	_, err := svc.From("items").Insert(rows).Execute(ctx)
	noErr(t, err)

	var got []item
	res, err := svc.From("items").Select("*", ks.WithCount(ks.CountExact)).Gte("id", base).Lte("id", base+9).Order("id", ks.Desc()).Scan(ctx, &got)
	noErr(t, err)
	if len(got) != 3 || got[0].Name != "cherry" || res.Count == nil || *res.Count != 3 {
		t.Fatalf("select: %+v count=%v", got, res.Count)
	}

	got = nil
	_, err = svc.From("items").Select("id,name").In("name", []string{"apple", "cherry"}).Gte("id", base).Order("id").Limit(1).Scan(ctx, &got)
	noErr(t, err)
	if len(got) != 1 || got[0].Name != "apple" {
		t.Fatalf("in+limit: %+v", got)
	}
	got = nil
	_, err = svc.From("items").Select("*").Or(fmt.Sprintf("name.eq.apple,name.eq.banana")).Gte("id", base).Lte("id", base+9).Order("id").Scan(ctx, &got)
	noErr(t, err)
	if len(got) != 2 {
		t.Fatalf("or: %+v", got)
	}
	got = nil
	_, err = svc.From("items").Select("*").ILike("name", "%AN%").Is("note", nil).Not("qty", "eq", 2).Gte("id", base).Lte("id", base+9).Scan(ctx, &got)
	noErr(t, err)
	if len(got) != 1 || got[0].Name != "banana" {
		t.Fatalf("ilike/is/not: %+v", got)
	}

	var one item
	_, err = svc.From("items").Select("*").Eq("id", base+1).Single().Scan(ctx, &one)
	noErr(t, err)
	if one.Name != "apple" {
		t.Fatalf("single: %+v", one)
	}
	_, err = svc.From("items").Select("*").Gte("id", base).Lte("id", base+9).Single().Execute(ctx)
	var ae *ks.APIError
	if !errors.As(err, &ae) || ae.Code != "PGRST116" {
		t.Fatalf("single with many rows: %v", err)
	}
	res, err = svc.From("items").Select("*").Eq("id", base+8).MaybeSingle().Scan(ctx, &one)
	noErr(t, err)
	if string(res.Body) != "null" {
		t.Fatalf("maybeSingle: %s", res.Body)
	}

	var up []item
	_, err = svc.From("items").Update(map[string]any{"note": "fresh"}).Eq("id", base+2).Returning("id,note").Scan(ctx, &up)
	noErr(t, err)
	if len(up) != 1 || up[0].Note == nil || *up[0].Note != "fresh" {
		t.Fatalf("update: %+v", up)
	}
	_, err = svc.From("items").Upsert([]item{{ID: base + 2, Name: "banana2"}, {ID: base + 4, Name: "date"}}, ks.OnConflict("id")).Execute(ctx)
	noErr(t, err)
	got = nil
	_, err = svc.From("items").Select("*").Gte("id", base).Lte("id", base+9).Order("id").Scan(ctx, &got)
	noErr(t, err)
	if len(got) != 4 || got[1].Name != "banana2" {
		t.Fatalf("upsert: %+v", got)
	}
	_, err = svc.From("items").Upsert([]item{{ID: base + 2, Name: "ignored"}}, ks.OnConflict("id"), ks.IgnoreDuplicates()).Execute(ctx)
	noErr(t, err)

	var del []item
	_, err = svc.From("items").Delete().Eq("id", base+4).Select("id").Scan(ctx, &del)
	noErr(t, err)
	if len(del) != 1 {
		t.Fatalf("delete: %+v", del)
	}
	res, err = svc.From("items").Select("*", ks.WithCount(ks.CountExact), ks.Head()).Gte("id", base).Lte("id", base+9).Execute(ctx)
	noErr(t, err)
	if res.Count == nil || *res.Count != 3 {
		t.Fatalf("head count: %v", res.Count)
	}
	csv, err := svc.From("items").Select("id,name").Eq("id", base+1).CSV().Execute(ctx)
	noErr(t, err)
	if !strings.Contains(csv.String(), "apple") {
		t.Fatalf("csv: %q", csv.String())
	}

	// Duplicate key: a typed error with the SQLSTATE.
	_, err = svc.From("items").Insert(item{ID: base + 1, Name: "dup"}).Execute(ctx)
	if !errors.As(err, &ae) || ae.Code != "23505" || ae.Status != 409 {
		t.Fatalf("duplicate: %v", err)
	}
	// Embedded relations need a foreign key: a bad column is a PostgREST error.
	_, err = svc.From("items").Select("nope").Execute(ctx)
	if !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("bad column: %v", err)
	}
}

func TestRestRPCAndRLS(t *testing.T) {
	ctx := ctxT(t)
	anon := newClient(t, false)
	var sum int
	_, err := anon.RPC("add_numbers", map[string]any{"a": 2, "b": 40}).Scan(ctx, &sum)
	noErr(t, err)
	if sum != 42 {
		t.Fatalf("rpc: %d", sum)
	}
	_, err = anon.RPC("add_numbers", map[string]any{"a": 1, "b": 2}, ks.RPCGet()).Scan(ctx, &sum)
	noErr(t, err)
	if sum != 3 {
		t.Fatalf("rpc get: %d", sum)
	}
	var n int64
	_, err = anon.RPC("item_count", nil, ks.RPCGet()).Scan(ctx, &n)
	noErr(t, err)

	type todo struct {
		ID     int64    `json:"id"`
		UserID string   `json:"user_id"`
		Title  string   `json:"title"`
		Tags   []string `json:"tags"`
	}
	a, ua := signedInUser(t)
	b, _ := signedInUser(t)
	var created []todo
	_, err = a.From("todos").Insert(map[string]any{"title": "mine", "tags": []string{"x", "y z"}}).Returning("*").Scan(ctx, &created)
	noErr(t, err)
	if len(created) != 1 || created[0].UserID != ua.ID {
		t.Fatalf("insert: %+v", created)
	}
	var seenByB []todo
	_, err = b.From("todos").Select("*").Scan(ctx, &seenByB)
	noErr(t, err)
	if len(seenByB) != 0 {
		t.Fatalf("RLS leak: %+v", seenByB)
	}
	var contains []todo
	_, err = a.From("todos").Select("*").Contains("tags", []string{"x"}).Scan(ctx, &contains)
	noErr(t, err)
	if len(contains) != 1 {
		t.Fatalf("contains: %+v", contains)
	}
	var seenByAnon []todo
	_, err = anon.From("todos").Select("*").Scan(ctx, &seenByAnon)
	var ae *ks.APIError
	if err == nil && len(seenByAnon) != 0 {
		t.Fatalf("anon sees rows: %+v", seenByAnon)
	}
	if err != nil && (!errors.As(err, &ae) || ae.Status != 401 && ae.Status != 403) {
		t.Fatalf("anon error: %v", err)
	}
	_, err = a.From("todos").Delete().Eq("id", created[0].ID).Execute(ctx)
	noErr(t, err)
}

// ---- storage ----

func TestStorageObjects(t *testing.T) {
	ctx := ctxT(t)
	svc := newClient(t, true)
	bucket := fmt.Sprintf("b%d", time.Now().UnixNano()%1e12)
	noErr(t, svc.Storage.CreateBucket(ctx, bucket, ks.BucketOptions{Public: true, FileSizeLimit: 5 << 20}))
	t.Cleanup(func() {
		_ = svc.Storage.EmptyBucket(context.Background(), bucket)
		_ = svc.Storage.DeleteBucket(context.Background(), bucket)
	})

	bi, err := svc.Storage.GetBucket(ctx, bucket)
	noErr(t, err)
	if !bi.Public || bi.FileSizeLimit == nil || *bi.FileSizeLimit != 5<<20 {
		t.Fatalf("bucket: %+v", bi)
	}
	all, err := svc.Storage.ListBuckets(ctx)
	noErr(t, err)
	found := false
	for _, b := range all {
		found = found || b.ID == bucket
	}
	if !found {
		t.Fatal("bucket not listed")
	}
	noErr(t, svc.Storage.UpdateBucket(ctx, bucket, ks.BucketOptions{Public: true, FileSizeLimit: 6 << 20}))

	f := svc.Storage.From(bucket)
	up, err := f.Upload(ctx, "docs/a b.txt", strings.NewReader("hello"), &ks.FileOptions{ContentType: "text/plain", CacheControl: "600"})
	noErr(t, err)
	if up.Path != "docs/a b.txt" || up.FullPath != bucket+"/docs/a b.txt" || up.ID == "" {
		t.Fatalf("upload: %+v", up)
	}
	_, err = f.Upload(ctx, "docs/a b.txt", strings.NewReader("again"), nil)
	var ae *ks.APIError
	if !errors.As(err, &ae) || ae.Status != 400 && ae.Status != 409 {
		t.Fatalf("second upload without upsert: %v", err)
	}
	_, err = f.Upload(ctx, "docs/a b.txt", strings.NewReader("again"), &ks.FileOptions{Upsert: true})
	noErr(t, err)
	_, err = f.Update(ctx, "docs/a b.txt", strings.NewReader("updated"), &ks.FileOptions{ContentType: "text/plain"})
	noErr(t, err)

	b, err := f.Download(ctx, "docs/a b.txt", nil)
	noErr(t, err)
	if string(b) != "updated" {
		t.Fatalf("download: %q", b)
	}
	info, err := f.Info(ctx, "docs/a b.txt")
	noErr(t, err)
	if info.Size != 7 {
		t.Fatalf("info: %+v", info)
	}
	ok, err := f.Exists(ctx, "docs/a b.txt")
	noErr(t, err)
	missing, err := f.Exists(ctx, "docs/none.txt")
	noErr(t, err)
	if !ok || missing {
		t.Fatalf("exists: %v %v", ok, missing)
	}

	list, err := f.List(ctx, "docs", &ks.ListOptions{Limit: 10, SortBy: ks.SortBy{Column: "name", Order: "asc"}})
	noErr(t, err)
	if len(list) != 1 || list[0].Name != "a b.txt" {
		t.Fatalf("list: %+v", list)
	}
	root, err := f.List(ctx, "", nil)
	noErr(t, err)
	if len(root) != 1 || root[0].Name != "docs" || root[0].ID != nil {
		t.Fatalf("root list: %+v", root)
	}
	search, err := f.List(ctx, "docs", &ks.ListOptions{Search: "zzz"})
	noErr(t, err)
	if len(search) != 0 {
		t.Fatalf("search: %+v", search)
	}

	noErr(t, f.Copy(ctx, "docs/a b.txt", "docs/copy.txt", ""))
	noErr(t, f.Move(ctx, "docs/copy.txt", "moved/c.txt", ""))
	b, err = f.Download(ctx, "moved/c.txt", nil)
	noErr(t, err)
	if string(b) != "updated" {
		t.Fatalf("moved: %q", b)
	}

	// public URL works without a key
	resp, err := http.Get(f.PublicURL("docs/a b.txt", nil))
	noErr(t, err)
	pb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(pb) != "updated" {
		t.Fatalf("public url: %d %q", resp.StatusCode, pb)
	}
	resp, err = http.Get(f.PublicURL("docs/a b.txt", &ks.PublicURLOptions{DownloadAs: "x.txt"}))
	noErr(t, err)
	resp.Body.Close()
	if !strings.Contains(resp.Header.Get("Content-Disposition"), "x.txt") {
		t.Fatalf("download header: %q", resp.Header.Get("Content-Disposition"))
	}

	// signed URL
	su, err := f.CreateSignedURL(ctx, "docs/a b.txt", time.Minute, nil)
	noErr(t, err)
	resp, err = http.Get(su)
	noErr(t, err)
	pb, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(pb) != "updated" {
		t.Fatalf("signed url: %d %q (%s)", resp.StatusCode, pb, strings.SplitN(su, "?", 2)[0])
	}
	many, err := f.CreateSignedURLs(ctx, []string{"docs/a b.txt", "nope.txt"}, time.Minute)
	noErr(t, err)
	if len(many) != 2 || many[0].SignedURL == "" || many[1].Error == "" {
		t.Fatalf("signed urls: %+v", many)
	}

	// signed upload
	sup, err := f.CreateSignedUploadURL(ctx, "up/signed.txt", false)
	noErr(t, err)
	if sup.Token == "" {
		t.Fatalf("signed upload: %+v", sup)
	}
	anon := newClient(t, false)
	_, err = anon.Storage.From(bucket).UploadToSignedURL(ctx, "up/signed.txt", sup.Token, strings.NewReader("via token"), &ks.FileOptions{ContentType: "text/plain"})
	noErr(t, err)
	b, err = f.Download(ctx, "up/signed.txt", nil)
	noErr(t, err)
	if string(b) != "via token" {
		t.Fatalf("signed upload: %q", b)
	}

	removed, err := f.Remove(ctx, "docs/a b.txt", "moved/c.txt", "up/signed.txt")
	noErr(t, err)
	if len(removed) != 3 {
		t.Fatalf("remove: %+v", removed)
	}
	noErr(t, svc.Storage.EmptyBucket(ctx, bucket))
	noErr(t, svc.Storage.DeleteBucket(ctx, bucket))
	_, err = svc.Storage.GetBucket(ctx, bucket)
	if !errors.As(err, &ae) || ae.Status != 404 {
		t.Fatalf("deleted bucket: %v", err)
	}
}

func makePNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 128, 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func TestStorageImageTransform(t *testing.T) {
	ctx := ctxT(t)
	svc := newClient(t, true)
	bucket := fmt.Sprintf("img%d", time.Now().UnixNano()%1e12)
	noErr(t, svc.Storage.CreateBucket(ctx, bucket, ks.BucketOptions{Public: true}))
	t.Cleanup(func() {
		_ = svc.Storage.EmptyBucket(context.Background(), bucket)
		_ = svc.Storage.DeleteBucket(context.Background(), bucket)
	})
	f := svc.Storage.From(bucket)
	_, err := f.Upload(ctx, "p.png", bytes.NewReader(makePNG(200, 100)), &ks.FileOptions{ContentType: "image/png"})
	noErr(t, err)

	dims := func(b []byte) (int, int) {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
		noErr(t, err)
		return cfg.Width, cfg.Height
	}
	b, err := f.Download(ctx, "p.png", &ks.Transform{Width: 50, Height: 50, Resize: "cover"})
	noErr(t, err)
	if w, h := dims(b); w != 50 || h != 50 {
		t.Fatalf("download transform: %dx%d", w, h)
	}
	resp, err := http.Get(f.PublicURL("p.png", &ks.PublicURLOptions{Transform: &ks.Transform{Width: 100, Resize: "contain"}}))
	noErr(t, err)
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if w, h := dims(b); w != 100 || h != 50 {
		t.Fatalf("public transform: %dx%d (status %d)", w, h, resp.StatusCode)
	}
	su, err := f.CreateSignedURL(ctx, "p.png", time.Minute, &ks.SignedURLOptions{Transform: &ks.Transform{Width: 20, Height: 10, Resize: "fill"}})
	noErr(t, err)
	resp, err = http.Get(su)
	noErr(t, err)
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if w, h := dims(b); w != 20 || h != 10 {
		t.Fatalf("signed transform: %dx%d (status %d)", w, h, resp.StatusCode)
	}
	_, err = f.Download(ctx, "p.png", &ks.Transform{Width: 99999})
	var ae *ks.APIError
	if !errors.As(err, &ae) || ae.Status != 400 && ae.Status != 422 {
		t.Fatalf("too big: %v", err)
	}
}

func TestStorageResumableUpload(t *testing.T) {
	ctx := ctxT(t)
	svc := newClient(t, true)
	bucket := fmt.Sprintf("tus%d", time.Now().UnixNano()%1e12)
	noErr(t, svc.Storage.CreateBucket(ctx, bucket, ks.BucketOptions{}))
	t.Cleanup(func() {
		_ = svc.Storage.EmptyBucket(context.Background(), bucket)
		_ = svc.Storage.DeleteBucket(context.Background(), bucket)
	})
	data := make([]byte, 3<<20+123)
	for i := range data {
		data[i] = byte(i * 7)
	}
	var last int64
	err := svc.Storage.From(bucket).UploadResumable(ctx, "big/file.bin", bytes.NewReader(data), int64(len(data)), &ks.ResumableOptions{
		ContentType: "application/octet-stream", ChunkSize: 1 << 20,
		Progress: func(sent, total int64) { last = sent },
	})
	noErr(t, err)
	if last != int64(len(data)) {
		t.Fatalf("progress ended at %d", last)
	}
	got, err := svc.Storage.From(bucket).Download(ctx, "big/file.bin", nil)
	noErr(t, err)
	if !bytes.Equal(got, data) {
		t.Fatalf("content differs (%d vs %d bytes)", len(got), len(data))
	}
	// an empty file
	noErr(t, svc.Storage.From(bucket).UploadResumable(ctx, "empty.bin", bytes.NewReader(nil), 0, nil))
	// the same name again fails without upsert
	err = svc.Storage.From(bucket).UploadResumable(ctx, "big/file.bin", bytes.NewReader(data[:10]), 10, nil)
	if err == nil {
		t.Fatal("a second upload without upsert must fail")
	}
	noErr(t, svc.Storage.From(bucket).UploadResumable(ctx, "big/file.bin", bytes.NewReader(data[:10]), 10, &ks.ResumableOptions{Upsert: true}))
}

// ---- functions ----

func TestFunctions(t *testing.T) {
	ctx := ctxT(t)
	c := newClient(t, false)
	r, err := c.Functions.Invoke(ctx, "echo", &ks.InvokeOptions{Body: map[string]any{"a": 1}})
	noErr(t, err)
	var out struct {
		Method, Body, ContentType string
		HasAuth                   bool
	}
	noErr(t, r.JSON(&struct {
		Method      *string `json:"method"`
		Body        *string `json:"body"`
		ContentType *string `json:"contentType"`
		HasAuth     *bool   `json:"hasAuth"`
	}{&out.Method, &out.Body, &out.ContentType, &out.HasAuth}))
	if out.Method != "POST" || out.Body != `{"a":1}` || out.ContentType != "application/json" || !out.HasAuth {
		t.Fatalf("echo: %+v", out)
	}
	r, err = c.Functions.Invoke(ctx, "echo", &ks.InvokeOptions{Body: "plain text"})
	noErr(t, err)
	if !strings.Contains(r.Text(), `"contentType":"text/plain"`) {
		t.Fatalf("text: %s", r.Text())
	}
	r, err = c.Functions.Invoke(ctx, "echo", &ks.InvokeOptions{Method: "GET"})
	noErr(t, err)
	if !strings.Contains(r.Text(), `"method":"GET"`) {
		t.Fatalf("get: %s", r.Text())
	}
	_, err = c.Functions.Invoke(ctx, "boom", nil)
	var fe *ks.FunctionsError
	if !errors.As(err, &fe) || fe.Status != 500 || fe.Message != "boom" {
		t.Fatalf("boom: %v", err)
	}
	_, err = c.Functions.Invoke(ctx, "does-not-exist", nil)
	if !errors.As(err, &fe) || fe.Status != 404 {
		t.Fatalf("missing: %v", err)
	}
}

// ---- realtime ----

type collector[T any] struct {
	mu  sync.Mutex
	got []T
}

func (c *collector[T]) add(v T) { c.mu.Lock(); c.got = append(c.got, v); c.mu.Unlock() }
func (c *collector[T]) all() []T {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]T(nil), c.got...)
}
func (c *collector[T]) waitFor(t *testing.T, what string, n int) []T {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if g := c.all(); len(g) >= n {
			return g
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s: got %v", what, c.all())
	return nil
}

func TestRealtimeBroadcast(t *testing.T) {
	ctx := ctxT(t)
	room := uniq("room")
	a, b := newClient(t, false), newClient(t, false)

	var gotB collector[ks.BroadcastMessage]
	chB := b.Realtime.Channel(room).OnBroadcast("ping", gotB.add)
	noErr(t, chB.Subscribe(ctx))

	var gotA collector[ks.BroadcastMessage]
	chA := a.Realtime.Channel(room, ks.WithBroadcastSelf(), ks.WithBroadcastAck()).OnBroadcast("*", gotA.add)
	noErr(t, chA.Subscribe(ctx))

	noErr(t, chA.Send(ctx, "ping", map[string]any{"n": 1, "s": "ü"}))
	m := gotB.waitFor(t, "broadcast on B", 1)[0]
	var p struct {
		N int
		S string
	}
	var raw map[string]any
	noErr(t, m.Decode(&raw))
	if m.Event != "ping" || raw["n"].(float64) != 1 || raw["s"] != "ü" {
		t.Fatalf("message: %+v %v", m, raw)
	}
	_ = p
	if g := gotA.waitFor(t, "self broadcast", 1); g[0].Event != "ping" {
		t.Fatalf("self: %+v", g)
	}
	// An event B does not listen for never arrives.
	noErr(t, chA.Send(ctx, "other", map[string]any{}))
	gotA.waitFor(t, "second self broadcast", 2)
	time.Sleep(200 * time.Millisecond)
	if n := len(gotB.all()); n != 1 {
		t.Fatalf("B got %d messages", n)
	}
	noErr(t, a.Realtime.RemoveChannel(ctx, chA))
	noErr(t, b.Realtime.RemoveAllChannels(ctx))
}

func TestRealtimePresence(t *testing.T) {
	ctx := ctxT(t)
	room := uniq("pres")
	a, b := newClient(t, false), newClient(t, false)

	var syncs, joins, leaves collector[string]
	chA := a.Realtime.Channel(room, ks.WithPresenceKey("alice"))
	chA.OnPresenceSync(func() { syncs.add("s") })
	chA.OnPresenceJoin(func(c ks.PresenceChange) { joins.add(c.Key) })
	chA.OnPresenceLeave(func(c ks.PresenceChange) { leaves.add(c.Key) })
	noErr(t, chA.Subscribe(ctx))
	noErr(t, chA.Track(ctx, map[string]any{"name": "Alice"}))
	joins.waitFor(t, "own join", 1)

	chB := b.Realtime.Channel(room, ks.WithPresenceKey("bob")).OnPresenceSync(func() {})
	noErr(t, chB.Subscribe(ctx))
	noErr(t, chB.Track(ctx, map[string]any{"name": "Bob"}))
	jg := joins.waitFor(t, "bob joins", 2)
	if jg[1] != "bob" {
		t.Fatalf("joins: %v", jg)
	}
	state := chA.PresenceState()
	if len(state) != 2 || state["bob"][0]["name"] != "Bob" || state["alice"][0]["name"] != "Alice" {
		t.Fatalf("state: %+v", state)
	}
	if _, leak := state["bob"][0]["phx_ref"]; leak {
		t.Fatal("phx_ref must not reach the user")
	}
	noErr(t, chB.Untrack(ctx))
	lg := leaves.waitFor(t, "bob leaves", 1)
	if lg[0] != "bob" {
		t.Fatalf("leaves: %v", lg)
	}
	if st := chA.PresenceState(); len(st) != 1 {
		t.Fatalf("state after leave: %+v", st)
	}
	noErr(t, a.Realtime.RemoveAllChannels(ctx))
	noErr(t, b.Realtime.RemoveAllChannels(ctx))
}

func TestRealtimePostgresChanges(t *testing.T) {
	ctx := ctxT(t)
	svc := newClient(t, true)
	listener := newClient(t, false)
	base := int(stamp%1000000)*10 + 5000000

	var changes collector[ks.PostgresChange]
	var statuses collector[ks.SubscribeStatus]
	ch := listener.Realtime.Channel(uniq("pg")).
		OnStatus(func(s ks.SubscribeStatus, _ error) { statuses.add(s) }).
		OnPostgresChanges(ks.PostgresChangesFilter{Event: "*", Schema: "public", Table: "items", Filter: fmt.Sprintf("id=gte.%d", base)}, changes.add)
	noErr(t, ch.Subscribe(ctx))
	statuses.waitFor(t, "SUBSCRIBED", 1)
	if statuses.all()[0] != ks.StatusSubscribed {
		t.Fatalf("statuses: %v", statuses.all())
	}
	t.Cleanup(func() {
		_, _ = svc.From("items").Delete().Gte("id", base).Lte("id", base+9).Execute(context.Background())
	})

	// A cold server can miss the first rows: write until one arrives.
	deadline := time.Now().Add(30 * time.Second)
	n := base + 100
	for len(changes.all()) == 0 && time.Now().Before(deadline) {
		_, err := svc.From("items").Insert(item{ID: n, Name: "probe"}).Execute(ctx)
		noErr(t, err)
		n++
		time.Sleep(700 * time.Millisecond)
	}
	if len(changes.all()) == 0 {
		t.Fatal("no change arrived")
	}
	mark := len(changes.all())
	// Wait for each event before the next write. The server checks row level security against the
	// live row, so a row that is deleted at once loses its INSERT and UPDATE events (supabase-js shows the same).
	_, err := svc.From("items").Insert(item{ID: base + 1, Name: "one"}).Execute(ctx)
	noErr(t, err)
	changes.waitFor(t, "insert", mark+1)
	_, err = svc.From("items").Update(map[string]any{"name": "uno"}).Eq("id", base+1).Execute(ctx)
	noErr(t, err)
	changes.waitFor(t, "update", mark+2)
	_, err = svc.From("items").Delete().Eq("id", base+1).Execute(ctx)
	noErr(t, err)
	got := changes.waitFor(t, "insert, update, delete", mark+3)[mark:]
	var types []string
	for _, c := range got {
		types = append(types, c.EventType)
	}
	if fmt.Sprint(types) != "[INSERT UPDATE DELETE]" {
		t.Fatalf("event types: %v", types)
	}
	ins, upd, del := got[0], got[1], got[2]
	var typed item
	noErr(t, jsonUnmarshal(ins.NewRaw, &typed))
	if ins.Table != "items" || ins.Schema != "public" || typed.Name != "one" || ins.New["name"] != "one" {
		t.Fatalf("insert: %+v", ins)
	}
	if upd.New["name"] != "uno" || upd.Old["id"] == nil {
		t.Fatalf("update: %+v", upd)
	}
	if del.Old["id"] == nil || del.New != nil {
		t.Fatalf("delete: %+v", del)
	}
	noErr(t, listener.Realtime.RemoveChannel(ctx, ch))
}

func TestRealtimeBadBinding(t *testing.T) {
	ctx := ctxT(t)
	c := newClient(t, false)
	ch := c.Realtime.Channel(uniq("bad")).OnPostgresChanges(ks.PostgresChangesFilter{Event: "*", Schema: "public", Table: "no_such_table"}, func(ks.PostgresChange) {})
	var st collector[ks.SubscribeStatus]
	ch.OnStatus(func(s ks.SubscribeStatus, _ error) { st.add(s) })
	// The join may succeed and then a system error arrives, or the join fails: both must show as an error.
	err := ch.Subscribe(ctx)
	if err == nil {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			for _, s := range st.all() {
				if s == ks.StatusChannelError {
					return
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("no error status: %v", st.all())
	}
}

func TestRealtimeSetAuthAndPrivateJoin(t *testing.T) {
	ctx := ctxT(t)
	c, _ := signedInUser(t)
	ch := c.Realtime.Channel(uniq("auth"), ks.WithBroadcastAck(), ks.WithBroadcastSelf())
	var got collector[ks.BroadcastMessage]
	ch.OnBroadcast("e", got.add)
	noErr(t, ch.Subscribe(ctx))
	noErr(t, ch.Send(ctx, "e", map[string]any{"x": 1}))
	got.waitFor(t, "self message", 1)
	// A refresh sends the new token to the joined channel. The channel must still work afterwards.
	_, err := c.Auth.RefreshSession(ctx)
	noErr(t, err)
	time.Sleep(300 * time.Millisecond)
	noErr(t, ch.Send(ctx, "e", map[string]any{"x": 2}))
	got.waitFor(t, "message after token refresh", 2)
	// Sign-out moves the socket to the anon key; the channel stays up.
	noErr(t, c.Auth.SignOut(ctx, ks.ScopeLocal))
	time.Sleep(300 * time.Millisecond)
	noErr(t, ch.Send(ctx, "e", map[string]any{"x": 3}))
	got.waitFor(t, "message after sign out", 3)
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func TestSignInAnonymously(t *testing.T) {
	ctx := ctxT(t)
	c := newClient(t, false)
	res, err := c.Auth.SignInAnonymously(ctx, map[string]any{"guest": true})
	if err != nil {
		var ae *ks.APIError
		if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 {
			t.Logf("anonymous sign-ins are off on this server: %v", err)
			return
		}
		t.Fatal(err)
	}
	if res.Session == nil || res.User == nil || !res.User.IsAnonymous {
		t.Fatalf("anonymous: %+v", res)
	}
	noErr(t, c.Auth.SignOut(ctx, ks.ScopeLocal))
}
