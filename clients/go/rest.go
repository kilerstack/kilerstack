package kilerstack

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CountMode is the way PostgREST counts rows.
type CountMode string

// Count modes.
const (
	CountExact     CountMode = "exact"
	CountPlanned   CountMode = "planned"
	CountEstimated CountMode = "estimated"
)

type qopts struct {
	count      CountMode
	head       bool
	onConflict string
	ignoreDup  bool
	columns    []string
	useDefault bool
	rpcGet     bool
}

// QueryOption changes how a query is built. An option that does not fit the call is ignored.
type QueryOption func(*qopts)

// WithCount asks PostgREST to count rows. The count is in Result.Count.
func WithCount(m CountMode) QueryOption { return func(o *qopts) { o.count = m } }

// Head sends a HEAD request: no rows, only the count. Use it with WithCount.
func Head() QueryOption { return func(o *qopts) { o.head = true } }

// OnConflict names the column(s) that decide a conflict in Upsert, for example "id" or "user_id,day".
func OnConflict(cols string) QueryOption { return func(o *qopts) { o.onConflict = cols } }

// IgnoreDuplicates makes Upsert skip rows that conflict instead of updating them.
func IgnoreDuplicates() QueryOption { return func(o *qopts) { o.ignoreDup = true } }

// InsertColumns limits the columns of a bulk Insert or Upsert.
func InsertColumns(cols ...string) QueryOption { return func(o *qopts) { o.columns = cols } }

// UseDefaults makes a bulk insert use column defaults for missing keys instead of null.
func UseDefaults() QueryOption { return func(o *qopts) { o.useDefault = true } }

// RPCGet calls the function with GET. Only for functions marked STABLE or IMMUTABLE.
func RPCGet() QueryOption { return func(o *qopts) { o.rpcGet = true } }

// Table starts queries on one table or view.
type Table struct {
	c      *Client
	schema string
	name   string
}

// Schema picks a Postgres schema for From and RPC calls.
type Schema struct {
	c    *Client
	name string
}

// From starts a query on a table or view of the default schema.
func (c *Client) From(table string) *Table { return &Table{c: c, schema: c.schema, name: table} }

// Schema returns a handle on another schema (it has to be exposed in the project's Data API settings).
func (c *Client) Schema(name string) *Schema { return &Schema{c: c, name: name} }

// From starts a query on a table or view of this schema.
func (s *Schema) From(table string) *Table { return &Table{c: s.c, schema: s.name, name: table} }

// RPC calls a Postgres function in this schema.
func (s *Schema) RPC(fn string, args any, opts ...QueryOption) *Query {
	return s.c.rpc(s.name, fn, args, opts)
}

// RPC calls a Postgres function of the default schema. args is encoded as the JSON body.
// The result is a Query: add filters, Order, Limit or Single as you do for a table.
func (c *Client) RPC(fn string, args any, opts ...QueryOption) *Query {
	return c.rpc(c.schema, fn, args, opts)
}

// Query is one PostgREST request. Build it with the methods, then call Execute or Scan.
// A Query is not safe for use from many goroutines.
type Query struct {
	c          *Client
	schema     string
	method     string
	path       string
	params     url.Values
	body       any
	hasBody    bool
	count      CountMode
	ret        string // "minimal", "representation"
	resolution string
	missing    string
	orders     []string
	accept     string
	single     bool
	maybe      bool
	csv        bool
	err        error
}

func newOpts(opts []QueryOption) *qopts {
	o := &qopts{}
	for _, f := range opts {
		f(o)
	}
	return o
}

func (t *Table) query(method string, o *qopts) *Query {
	q := &Query{c: t.c, schema: t.schema, method: method, path: "/" + url.PathEscape(t.name), params: url.Values{}, count: o.count}
	return q
}

// Select reads rows. columns is a PostgREST select list such as "id, name, country(name)". Empty means "*".
func (t *Table) Select(columns string, opts ...QueryOption) *Query {
	o := newOpts(opts)
	m := http.MethodGet
	if o.head {
		m = http.MethodHead
	}
	q := t.query(m, o)
	if columns == "" {
		columns = "*"
	}
	q.params.Set("select", cleanColumns(columns))
	return q
}

// Insert adds one row (a struct or map) or many rows (a slice). It returns no rows unless you call Returning.
func (t *Table) Insert(values any, opts ...QueryOption) *Query {
	o := newOpts(opts)
	q := t.query(http.MethodPost, o)
	q.body, q.hasBody, q.ret = values, true, "minimal"
	if len(o.columns) > 0 {
		q.params.Set("columns", quoteCols(o.columns))
	}
	if o.useDefault {
		q.missing = "default"
	}
	return q
}

// Upsert inserts rows and updates the ones that conflict (see OnConflict).
func (t *Table) Upsert(values any, opts ...QueryOption) *Query {
	o := newOpts(opts)
	q := t.query(http.MethodPost, o)
	q.body, q.hasBody, q.ret = values, true, "minimal"
	q.resolution = "merge-duplicates"
	if o.ignoreDup {
		q.resolution = "ignore-duplicates"
	}
	if o.onConflict != "" {
		q.params.Set("on_conflict", o.onConflict)
	}
	if len(o.columns) > 0 {
		q.params.Set("columns", quoteCols(o.columns))
	}
	if o.useDefault {
		q.missing = "default"
	}
	return q
}

// Update changes the rows that the filters match. Always add a filter: PostgREST refuses an update without one.
func (t *Table) Update(values any, opts ...QueryOption) *Query {
	q := t.query(http.MethodPatch, newOpts(opts))
	q.body, q.hasBody, q.ret = values, true, "minimal"
	return q
}

// Delete removes the rows that the filters match. Always add a filter.
func (t *Table) Delete(opts ...QueryOption) *Query {
	q := t.query(http.MethodDelete, newOpts(opts))
	q.ret = "minimal"
	return q
}

func (c *Client) rpc(schema, fn string, args any, opts []QueryOption) *Query {
	o := newOpts(opts)
	q := &Query{c: c, schema: schema, path: "/rpc/" + url.PathEscape(fn), params: url.Values{}, count: o.count}
	switch {
	case o.head:
		q.method = http.MethodHead
	case o.rpcGet:
		q.method = http.MethodGet
	default:
		q.method = http.MethodPost
	}
	if q.method == http.MethodPost {
		if args == nil {
			args = map[string]any{}
		}
		q.body, q.hasBody = args, true
		return q
	}
	// GET and HEAD: the arguments go into the query string.
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			q.err = err
			return q
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			q.err = fmt.Errorf("kilerstack rest: rpc arguments must be an object: %w", err)
			return q
		}
		for k, v := range m {
			if arr, ok := v.([]any); ok {
				q.params.Set(k, arrayLiteral(arr))
			} else {
				q.params.Set(k, fmtVal(v))
			}
		}
	}
	return q
}

// Returning asks for the changed rows. columns is a select list; empty means "*".
func (q *Query) Returning(columns string) *Query {
	if columns == "" {
		columns = "*"
	}
	q.ret = "representation"
	q.params.Set("select", cleanColumns(columns))
	return q
}

// Select is the same as Returning. It reads like the supabase-js call insert(...).select().
func (q *Query) Select(columns string) *Query {
	if q.method == http.MethodGet || q.method == http.MethodHead {
		if columns == "" {
			columns = "*"
		}
		q.params.Set("select", cleanColumns(columns))
		return q
	}
	return q.Returning(columns)
}

// ---- filters ----

func (q *Query) filter(col, op string, val string) *Query {
	q.params.Add(col, op+"."+val)
	return q
}

// Filter adds "column op value" with any PostgREST operator, for example Filter("age", "gte", 18).
func (q *Query) Filter(col, op string, val any) *Query { return q.filter(col, op, fmtVal(val)) }

// Eq keeps rows where col equals val.
func (q *Query) Eq(col string, val any) *Query { return q.filter(col, "eq", fmtVal(val)) }

// Neq keeps rows where col differs from val.
func (q *Query) Neq(col string, val any) *Query { return q.filter(col, "neq", fmtVal(val)) }

// Gt keeps rows where col is greater than val.
func (q *Query) Gt(col string, val any) *Query { return q.filter(col, "gt", fmtVal(val)) }

// Gte keeps rows where col is greater than or equal to val.
func (q *Query) Gte(col string, val any) *Query { return q.filter(col, "gte", fmtVal(val)) }

// Lt keeps rows where col is less than val.
func (q *Query) Lt(col string, val any) *Query { return q.filter(col, "lt", fmtVal(val)) }

// Lte keeps rows where col is less than or equal to val.
func (q *Query) Lte(col string, val any) *Query { return q.filter(col, "lte", fmtVal(val)) }

// Like matches a pattern. Use % as the wildcard.
func (q *Query) Like(col, pattern string) *Query { return q.filter(col, "like", pattern) }

// ILike matches a pattern and ignores case.
func (q *Query) ILike(col, pattern string) *Query { return q.filter(col, "ilike", pattern) }

// Is tests null or a boolean: Is("deleted_at", nil), Is("active", true).
func (q *Query) Is(col string, val any) *Query { return q.filter(col, "is", fmtVal(val)) }

// In keeps rows where col is one of vals (a slice).
func (q *Query) In(col string, vals any) *Query {
	return q.filter(col, "in", "("+joinList(toSlice(vals), quoteIn)+")")
}

// Contains keeps rows where an array, jsonb or range column contains val.
func (q *Query) Contains(col string, val any) *Query { return q.filter(col, "cs", containVal(val)) }

// ContainedBy keeps rows where an array, jsonb or range column is contained by val.
func (q *Query) ContainedBy(col string, val any) *Query { return q.filter(col, "cd", containVal(val)) }

// Overlaps keeps rows where an array or range column shares elements with val.
func (q *Query) Overlaps(col string, val any) *Query { return q.filter(col, "ov", containVal(val)) }

// RangeGt, RangeGte, RangeLt, RangeLte and RangeAdjacent compare range columns. val is a range literal such as "[1,10)".
func (q *Query) RangeGt(col, val string) *Query       { return q.filter(col, "sr", val) }
func (q *Query) RangeGte(col, val string) *Query      { return q.filter(col, "nxl", val) }
func (q *Query) RangeLt(col, val string) *Query       { return q.filter(col, "sl", val) }
func (q *Query) RangeLte(col, val string) *Query      { return q.filter(col, "nxr", val) }
func (q *Query) RangeAdjacent(col, val string) *Query { return q.filter(col, "adj", val) }

// TextSearchType picks the full text search function.
type TextSearchType string

// Text search types.
const (
	SearchDefault   TextSearchType = ""          // fts: to_tsquery
	SearchPlain     TextSearchType = "plain"     // plfts: plainto_tsquery
	SearchPhrase    TextSearchType = "phrase"    // phfts: phraseto_tsquery
	SearchWebsearch TextSearchType = "websearch" // wfts: websearch_to_tsquery
)

// TextSearch runs a full text search. config is the text search configuration such as "english"; it can be empty.
func (q *Query) TextSearch(col, query string, t TextSearchType, config string) *Query {
	op := map[TextSearchType]string{SearchDefault: "fts", SearchPlain: "plfts", SearchPhrase: "phfts", SearchWebsearch: "wfts"}[t]
	if op == "" {
		op = "fts"
	}
	if config != "" {
		return q.filter(col, op, "("+config+")."+query)
	}
	return q.filter(col, op, query)
}

// Match keeps rows where every column in m equals its value.
func (q *Query) Match(m map[string]any) *Query {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		q.Eq(k, m[k])
	}
	return q
}

// Not negates one operator: Not("status", "eq", "done") or Not("id", "in", "(1,2)").
func (q *Query) Not(col, op string, val any) *Query { return q.filter(col, "not."+op, fmtVal(val)) }

// Or keeps rows that match any of the filters, written in PostgREST syntax: "age.lt.18,age.gt.65".
func (q *Query) Or(filters string) *Query {
	q.params.Add("or", "("+filters+")")
	return q
}

// And groups filters with AND. It is useful inside Or, or on its own with a nested syntax.
func (q *Query) And(filters string) *Query {
	q.params.Add("and", "("+filters+")")
	return q
}

// ---- modifiers ----

type orderOpts struct {
	desc    bool
	nulls   string
	foreign string
}

// OrderOption changes one Order call.
type OrderOption func(*orderOpts)

// Desc sorts from high to low.
func Desc() OrderOption { return func(o *orderOpts) { o.desc = true } }

// NullsFirst puts null values first.
func NullsFirst() OrderOption { return func(o *orderOpts) { o.nulls = "nullsfirst" } }

// NullsLast puts null values last.
func NullsLast() OrderOption { return func(o *orderOpts) { o.nulls = "nullslast" } }

// ForeignTable sorts the rows of an embedded table instead of the main rows.
func ForeignTable(name string) OrderOption { return func(o *orderOpts) { o.foreign = name } }

// Order sorts the rows. Call it again for a second sort key.
func (q *Query) Order(col string, opts ...OrderOption) *Query {
	var o orderOpts
	for _, f := range opts {
		f(&o)
	}
	s := col
	if o.desc {
		s += ".desc"
	} else {
		s += ".asc"
	}
	if o.nulls != "" {
		s += "." + o.nulls
	}
	key := "order"
	if o.foreign != "" {
		key = o.foreign + ".order"
	}
	if prev := q.params.Get(key); prev != "" {
		s = prev + "," + s
	}
	q.params.Set(key, s)
	return q
}

// Limit returns at most n rows.
func (q *Query) Limit(n int) *Query {
	q.params.Set("limit", strconv.Itoa(n))
	return q
}

// Range returns the rows from index from to index to, both included (counting from 0).
func (q *Query) Range(from, to int) *Query {
	q.params.Set("offset", strconv.Itoa(from))
	q.params.Set("limit", strconv.Itoa(to-from+1))
	return q
}

// Single wants exactly one row. Zero or many rows give an *APIError with code PGRST116.
func (q *Query) Single() *Query { q.single, q.maybe = true, false; return q }

// MaybeSingle wants zero or one row. Zero rows give a null result. Many rows give an *APIError.
func (q *Query) MaybeSingle() *Query { q.maybe, q.single = true, false; return q }

// CSV asks for the rows as CSV text. Read them with Result.String.
func (q *Query) CSV() *Query { q.csv = true; return q }

// Schema overrides the schema of this query.
func (q *Query) Schema(name string) *Query { q.schema = name; return q }

// ---- run ----

// Result is the answer of a query.
type Result struct {
	Status int
	Count  *int64 // set when you asked for a count
	Body   []byte // the JSON (or CSV) body
	Header http.Header
}

// Decode reads the JSON body into dest. An empty body or a JSON null leaves dest as it is.
func (r *Result) Decode(dest any) error {
	b := bytes.TrimSpace(r.Body)
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	return json.Unmarshal(b, dest)
}

// String returns the body as text (use it with CSV).
func (r *Result) String() string { return string(r.Body) }

// Execute sends the request.
func (q *Query) Execute(ctx context.Context) (*Result, error) {
	if q.err != nil {
		return nil, q.err
	}
	u := q.c.baseURL + "/rest/v1" + q.path
	if enc := q.params.Encode(); enc != "" {
		u += "?" + enc
	}
	var body io.Reader
	if q.hasBody {
		b, err := json.Marshal(q.body)
		if err != nil {
			return nil, fmt.Errorf("kilerstack rest: encode body: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := q.c.newRequest(ctx, q.method, u, body, q.c.bearer(ctx))
	if err != nil {
		return nil, err
	}
	if q.hasBody {
		req.Header.Set("Content-Type", "application/json")
	}
	accept := "application/json"
	switch {
	case q.csv:
		accept = "text/csv"
	case q.single:
		accept = "application/vnd.pgrst.object+json"
	}
	req.Header.Set("Accept", accept)
	if q.schema != "" {
		if q.method == http.MethodGet || q.method == http.MethodHead {
			req.Header.Set("Accept-Profile", q.schema)
		} else {
			req.Header.Set("Content-Profile", q.schema)
		}
	}
	var prefer []string
	if q.ret != "" {
		prefer = append(prefer, "return="+q.ret)
	}
	if q.resolution != "" {
		prefer = append(prefer, "resolution="+q.resolution)
	}
	if q.missing != "" {
		prefer = append(prefer, "missing="+q.missing)
	}
	if q.count != "" {
		prefer = append(prefer, "count="+string(q.count))
	}
	if len(prefer) > 0 {
		req.Header.Set("Prefer", strings.Join(prefer, ","))
	}
	res, err := q.c.do(req, ServiceREST)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 256<<20))
	if err != nil {
		return nil, err
	}
	out := &Result{Status: res.StatusCode, Body: b, Header: res.Header}
	if cr := res.Header.Get("Content-Range"); cr != "" {
		if i := strings.LastIndex(cr, "/"); i >= 0 {
			if n, err := strconv.ParseInt(cr[i+1:], 10, 64); err == nil {
				out.Count = &n
			}
		}
	}
	if q.maybe && !q.csv && q.method != http.MethodHead {
		var rows []json.RawMessage
		if json.Unmarshal(bytes.TrimSpace(b), &rows) == nil {
			switch len(rows) {
			case 0:
				out.Body = []byte("null")
			case 1:
				out.Body = rows[0]
			default:
				return nil, &APIError{Service: ServiceREST, Status: http.StatusNotAcceptable, Code: "PGRST116",
					Message: "JSON object requested, multiple (or no) rows returned",
					Details: fmt.Sprintf("The result contains %d rows", len(rows))}
			}
		}
	}
	return out, nil
}

// Scan sends the request and decodes the rows into dest: a *[]T, a *[]map[string]any, or (after Single) a *T.
func (q *Query) Scan(ctx context.Context, dest any) (*Result, error) {
	r, err := q.Execute(ctx)
	if err != nil {
		return nil, err
	}
	if dest != nil && !q.csv {
		if err := r.Decode(dest); err != nil {
			return r, fmt.Errorf("kilerstack rest: decode rows: %w", err)
		}
	}
	return r, nil
}

// ---- formatting helpers ----

// cleanColumns removes spaces outside double quotes, as supabase-js does.
func cleanColumns(s string) string {
	var b strings.Builder
	inQ := false
	for _, r := range s {
		switch {
		case r == '"':
			inQ = !inQ
			b.WriteRune(r)
		case (r == ' ' || r == '\n' || r == '\t' || r == '\r') && !inQ:
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func quoteCols(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = `"` + strings.ReplaceAll(c, `"`, `""`) + `"`
	}
	return strings.Join(out, ",")
}

func fmtVal(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return fmt.Sprint(x)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	case json.Number:
		return x.String()
	case fmt.Stringer:
		return x.String()
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}

func toSlice(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case []string:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = e
		}
		return out
	case []int:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = e
		}
		return out
	}
	b, err := json.Marshal(v)
	if err != nil {
		return []any{v}
	}
	var out []any
	if json.Unmarshal(b, &out) != nil {
		return []any{v}
	}
	return out
}

func joinList(vals []any, quote func(string) string) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = quote(fmtVal(v))
	}
	return strings.Join(parts, ",")
}

// quoteIn quotes a value of an in.(...) list when it holds a reserved character.
func quoteIn(s string) string {
	if s == "" || strings.ContainsAny(s, `,()"\ `) {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
	}
	return s
}

// quoteElem quotes an element of a Postgres array literal.
func quoteElem(s string) string {
	if s == "" || strings.ContainsAny(s, `,{}"\ `) || strings.EqualFold(s, "null") {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
	}
	return s
}

func arrayLiteral(vals []any) string { return "{" + joinList(vals, quoteElem) + "}" }

// containVal formats the operand of cs, cd and ov: arrays as {a,b}, objects as JSON, strings as they are.
func containVal(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []string, []int, []any, []float64, []int64:
		return arrayLiteral(toSlice(x))
	case map[string]any:
		b, _ := json.Marshal(x)
		return string(b)
	}
	return fmtVal(v)
}
