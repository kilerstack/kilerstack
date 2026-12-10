package kilerstack

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func restServer(t *testing.T, status int, body any, hdr map[string]string) (*Client, *recorder) {
	rec := &recorder{h: func(w http.ResponseWriter, r *http.Request, _ recorded) {
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		if body == nil {
			w.WriteHeader(status)
			return
		}
		writeJSON(w, status, body)
	}}
	c, _ := newTestClient(t, rec)
	return c, rec
}

func TestSelectBuildsQuery(t *testing.T) {
	c, rec := restServer(t, 200, []any{map[string]any{"id": 1}}, nil)
	var rows []map[string]any
	_, err := c.From("todos").Select("id, title, country(name)").
		Eq("done", false).Gt("id", 5).Lte("qty", 3).Neq("tag", "x").
		Like("title", "a%").ILike("title", "%B").Is("deleted_at", nil).In("id", []int{1, 2}).
		Order("created_at", Desc(), NullsLast()).Order("id").Limit(10).Range(5, 14).
		Scan(context.Background(), &rows)
	mustNoErr(t, err)
	r := rec.last()
	mustEq(t, "method", r.Method, "GET")
	mustEq(t, "path", r.Path, "/p/abc/rest/v1/todos")
	q, _ := url.ParseQuery(r.Query)
	mustEq(t, "select", q.Get("select"), "id,title,country(name)")
	mustEq(t, "eq", q.Get("done"), "eq.false")
	mustEq(t, "gt", q.Get("id") == "gt.5" || strings.Contains(strings.Join(q["id"], "|"), "gt.5"), true)
	mustEq(t, "in", strings.Contains(strings.Join(q["id"], "|"), "in.(1,2)"), true)
	mustEq(t, "lte", q.Get("qty"), "lte.3")
	mustEq(t, "neq", q.Get("tag"), "neq.x")
	mustEq(t, "is null", q.Get("deleted_at"), "is.null")
	mustEq(t, "order", q.Get("order"), "created_at.desc.nullslast,id.asc")
	mustEq(t, "range offset", q.Get("offset"), "5")
	mustEq(t, "range limit", q.Get("limit"), "10")
	mustEq(t, "accept", r.Header.Get("Accept"), "application/json")
	if len(rows) != 1 || rows[0]["id"].(float64) != 1 {
		t.Fatalf("rows: %v", rows)
	}
}

func TestFilterFormatting(t *testing.T) {
	c, rec := restServer(t, 200, []any{}, nil)
	ctx := context.Background()
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	_, err := c.From("t").Select("*").
		In("name", []string{"a b", "c,d", `e"f`, "plain"}).
		Contains("tags", []string{"x", "y z"}).
		ContainedBy("meta", map[string]any{"a": 1}).
		Overlaps("r", "[1,5)").
		Not("status", "eq", "done").
		Or("age.lt.18,age.gt.65").
		Match(map[string]any{"b": 2, "a": true}).
		Gte("at", ts).
		TextSearch("body", "fat & cat", SearchWebsearch, "english").
		Filter("n", "gte", 7).
		Execute(ctx)
	mustNoErr(t, err)
	raw := rec.last().Query
	q, _ := url.ParseQuery(raw)
	want := map[string]string{
		"name":   `in.(“a b”,“c,d”,“e\"f”,plain)`,
		"tags":   `cs.{x,"y z"}`,
		"meta":   `cd.{"a":1}`,
		"r":      "ov.[1,5)",
		"status": "not.eq.done",
		"or":     "(age.lt.18,age.gt.65)",
		"a":      "eq.true",
		"b":      "eq.2",
		"at":     "gte.2026-01-02T03:04:05Z",
		"body":   "wfts.(english).fat & cat",
		"n":      "gte.7",
	}
	want["name"] = strings.NewReplacer("“", `"`, "”", `"`).Replace(want["name"])
	for k, v := range want {
		mustEq(t, k, q.Get(k), v)
	}
}

func TestInsertDefaultsToMinimalAndReturning(t *testing.T) {
	c, rec := restServer(t, 201, nil, nil)
	ctx := context.Background()
	_, err := c.From("todos").Insert(map[string]any{"title": "x"}).Execute(ctx)
	mustNoErr(t, err)
	r := rec.last()
	mustEq(t, "method", r.Method, "POST")
	mustEq(t, "prefer", r.Header.Get("Prefer"), "return=minimal")
	mustEq(t, "content-type", r.Header.Get("Content-Type"), "application/json")
	mustEq(t, "body", string(r.Body), `{"title":"x"}`)

	c2, rec2 := restServer(t, 201, []any{map[string]any{"id": 9, "title": "x"}}, nil)
	var out []struct {
		ID    int    `json:"id"`
		Title string `json:"title"`
	}
	_, err = c2.From("todos").Insert([]map[string]any{{"title": "x"}}, InsertColumns("title"), UseDefaults()).Returning("id,title").Scan(ctx, &out)
	mustNoErr(t, err)
	mustEq(t, "prefer", rec2.last().Header.Get("Prefer"), "return=representation,missing=default")
	q, _ := url.ParseQuery(rec2.last().Query)
	mustEq(t, "select", q.Get("select"), "id,title")
	mustEq(t, "columns", q.Get("columns"), `"title"`)
	if len(out) != 1 || out[0].ID != 9 {
		t.Fatalf("out: %+v", out)
	}
}

func TestUpsertUpdateDelete(t *testing.T) {
	c, rec := restServer(t, 204, nil, nil)
	ctx := context.Background()
	_, err := c.From("t").Upsert(map[string]any{"id": 1}, OnConflict("id"), IgnoreDuplicates(), WithCount(CountExact)).Execute(ctx)
	mustNoErr(t, err)
	r := rec.last()
	mustEq(t, "prefer", r.Header.Get("Prefer"), "return=minimal,resolution=ignore-duplicates,count=exact")
	mustEq(t, "on_conflict", strings.Contains(r.Query, "on_conflict=id"), true)

	_, err = c.From("t").Upsert(map[string]any{"id": 1}).Execute(ctx)
	mustNoErr(t, err)
	mustEq(t, "merge", rec.last().Header.Get("Prefer"), "return=minimal,resolution=merge-duplicates")

	_, err = c.From("t").Update(map[string]any{"done": true}).Eq("id", 3).Execute(ctx)
	mustNoErr(t, err)
	mustEq(t, "update method", rec.last().Method, "PATCH")
	mustEq(t, "update query", rec.last().Query, "id=eq.3")

	_, err = c.From("t").Delete().Eq("id", 3).Select("id").Execute(ctx)
	mustNoErr(t, err)
	mustEq(t, "delete method", rec.last().Method, "DELETE")
	mustEq(t, "delete prefer", rec.last().Header.Get("Prefer"), "return=representation")
}

func TestCountAndHead(t *testing.T) {
	c, rec := restServer(t, 200, nil, map[string]string{"Content-Range": "0-9/42"})
	res, err := c.From("t").Select("*", WithCount(CountExact), Head()).Execute(context.Background())
	mustNoErr(t, err)
	mustEq(t, "method", rec.last().Method, "HEAD")
	mustEq(t, "prefer", rec.last().Header.Get("Prefer"), "count=exact")
	if res.Count == nil || *res.Count != 42 {
		t.Fatalf("count: %v", res.Count)
	}
	c2, _ := restServer(t, 200, []any{}, map[string]string{"Content-Range": "*/*"})
	res, err = c2.From("t").Select("*", WithCount(CountPlanned)).Execute(context.Background())
	mustNoErr(t, err)
	if res.Count != nil {
		t.Fatalf("unknown total must give a nil count, got %d", *res.Count)
	}
}

func TestSingleAndMaybeSingle(t *testing.T) {
	ctx := context.Background()
	c, rec := restServer(t, 200, map[string]any{"id": 1}, nil)
	var one struct{ ID int }
	_, err := c.From("t").Select("*").Eq("id", 1).Single().Scan(ctx, &one)
	mustNoErr(t, err)
	mustEq(t, "accept", rec.last().Header.Get("Accept"), "application/vnd.pgrst.object+json")
	mustEq(t, "id", one.ID, 1)

	// Single with the PostgREST error for 0 or many rows.
	c2, _ := restServer(t, 406, map[string]any{"code": "PGRST116", "message": "JSON object requested, multiple (or no) rows returned", "details": "The result contains 0 rows"}, nil)
	_, err = c2.From("t").Select("*").Single().Execute(ctx)
	ae, _ := err.(*APIError)
	if ae == nil || ae.Code != "PGRST116" {
		t.Fatalf("want PGRST116, got %v", err)
	}

	// MaybeSingle: 0 rows -> null, 1 row -> object, 2 rows -> error.
	c3, _ := restServer(t, 200, []any{}, nil)
	var m struct{ ID int }
	res, err := c3.From("t").Select("*").MaybeSingle().Scan(ctx, &m)
	mustNoErr(t, err)
	mustEq(t, "null body", string(res.Body), "null")
	mustEq(t, "untouched", m.ID, 0)

	c4, _ := restServer(t, 200, []any{map[string]any{"ID": 4}}, nil)
	_, err = c4.From("t").Select("*").MaybeSingle().Scan(ctx, &m)
	mustNoErr(t, err)
	mustEq(t, "decoded", m.ID, 4)

	c5, _ := restServer(t, 200, []any{map[string]any{"id": 1}, map[string]any{"id": 2}}, nil)
	_, err = c5.From("t").Select("*").MaybeSingle().Execute(ctx)
	ae, _ = err.(*APIError)
	if ae == nil || ae.Code != "PGRST116" {
		t.Fatalf("want PGRST116 for two rows, got %v", err)
	}
}

func TestSchemaProfiles(t *testing.T) {
	c, rec := restServer(t, 200, []any{}, nil)
	ctx := context.Background()
	_, err := c.Schema("other").From("t").Select("*").Execute(ctx)
	mustNoErr(t, err)
	mustEq(t, "accept-profile", rec.last().Header.Get("Accept-Profile"), "other")
	_, err = c.Schema("other").From("t").Insert(map[string]any{"a": 1}).Execute(ctx)
	mustNoErr(t, err)
	mustEq(t, "content-profile", rec.last().Header.Get("Content-Profile"), "other")
	mustEq(t, "no accept-profile on write", rec.last().Header.Get("Accept-Profile"), "")

	c2, rec2 := newTestClientRec(t, WithSchema("sch"))
	_, err = c2.From("t").Select("*").Execute(ctx)
	mustNoErr(t, err)
	mustEq(t, "default schema", rec2.last().Header.Get("Accept-Profile"), "sch")
}

func newTestClientRec(t *testing.T, opts ...Option) (*Client, *recorder) {
	rec := &recorder{h: func(w http.ResponseWriter, r *http.Request, _ recorded) { writeJSON(w, 200, []any{}) }}
	c, _ := newTestClient(t, rec, opts...)
	return c, rec
}

func TestRPC(t *testing.T) {
	ctx := context.Background()
	c, rec := restServer(t, 200, 3, nil)
	var n int
	_, err := c.RPC("add_numbers", map[string]any{"a": 1, "b": 2}).Scan(ctx, &n)
	mustNoErr(t, err)
	mustEq(t, "result", n, 3)
	mustEq(t, "method", rec.last().Method, "POST")
	mustEq(t, "path", rec.last().Path, "/p/abc/rest/v1/rpc/add_numbers")
	mustEq(t, "body", string(rec.last().Body), `{"a":1,"b":2}`)

	_, err = c.RPC("noargs", nil).Execute(ctx)
	mustNoErr(t, err)
	mustEq(t, "empty args", string(rec.last().Body), `{}`)

	_, err = c.RPC("get_fn", map[string]any{"ids": []any{1, "a b"}, "q": "x"}, RPCGet()).Execute(ctx)
	mustNoErr(t, err)
	mustEq(t, "get method", rec.last().Method, "GET")
	q, _ := url.ParseQuery(rec.last().Query)
	mustEq(t, "get arg", q.Get("q"), "x")
	mustEq(t, "get array", q.Get("ids"), `{1,"a b"}`)

	// Filters work on a function that returns a set.
	_, err = c.RPC("set_fn", nil).Eq("id", 1).Order("id").Limit(1).Execute(ctx)
	mustNoErr(t, err)
	mustEq(t, "rpc filter", rec.last().Query, "id=eq.1&limit=1&order=id.asc")
}

func TestCSV(t *testing.T) {
	rec := &recorder{h: func(w http.ResponseWriter, r *http.Request, _ recorded) {
		w.Header().Set("Content-Type", "text/csv")
		_, _ = w.Write([]byte("id,name\n1,a\n"))
	}}
	c, _ := newTestClient(t, rec)
	res, err := c.From("t").Select("id,name").CSV().Execute(context.Background())
	mustNoErr(t, err)
	mustEq(t, "accept", rec.last().Header.Get("Accept"), "text/csv")
	mustEq(t, "csv", res.String(), "id,name\n1,a\n")
}

func TestRestUsesSessionToken(t *testing.T) {
	rec := &recorder{h: func(w http.ResponseWriter, r *http.Request, _ recorded) {
		if strings.HasSuffix(r.URL.Path, "/auth/v1/token") {
			writeJSON(w, 200, sessionJSON(tokenExpiringIn(time.Hour), "r1", 3600))
			return
		}
		writeJSON(w, 200, []any{})
	}}
	c, _ := newTestClient(t, rec)
	ctx := context.Background()
	_, err := c.Auth.SignInWithPassword(ctx, Credentials{Email: "a@b.c", Password: "pw"})
	mustNoErr(t, err)
	_, err = c.From("t").Select("*").Execute(ctx)
	mustNoErr(t, err)
	got := rec.last().Header.Get("Authorization")
	if !strings.HasPrefix(got, "Bearer ey") && !strings.Contains(got, ".") {
		t.Fatalf("authorization: %q", got)
	}
	mustEq(t, "apikey stays the key", rec.last().Header.Get("apikey"), "anon-key")
}
