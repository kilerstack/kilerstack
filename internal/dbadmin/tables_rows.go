package dbadmin

// Table Editor admin API, part 3: row writes.
//
//	POST /api/admin/projects/{ref}/db/row
//	     {schema, table, op: insert|update|delete, values: {col: {mode, v}}, keys: ["{json}"], role, user_id}
//
// A write as postgres commits. A write as anon or authenticated runs under
// SET LOCAL ROLE so row level security applies, reports what happened, and
// ends with ROLLBACK (rolled_back = true): the Role picker tests policies, it
// does not store data as a visitor.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// CellValue is what the user typed for one column.
type CellValue struct {
	Mode string `json:"mode"` // value, null or default
	V    string `json:"v"`
}

// RowWrite is the body of POST db/row.
type RowWrite struct {
	Schema string               `json:"schema"`
	Table  string               `json:"table"`
	Op     string               `json:"op"`
	Values map[string]CellValue `json:"values"`
	Keys   []string             `json:"keys"`
	Role   string               `json:"role"`
	UserID string               `json:"user_id"`
}

// RowWriteResult is the reply.
type RowWriteResult struct {
	OK         bool     `json:"ok"`
	Affected   int64    `json:"affected"`
	RolledBack bool     `json:"rolled_back"`
	Role       string   `json:"role"`
	SQL        string   `json:"sql"`
	Error      *PGError `json:"error,omitempty"`
}

const maxDeleteKeys = 500

// keyClause turns one key object into "col = $n::type and ..." and checks that
// the key names exactly the primary key (or ctid).
func keyClause(m *TableMeta, raw string, args *sqlArgs) (string, error) {
	var key map[string]string
	if err := json.Unmarshal([]byte(raw), &key); err != nil || len(key) == 0 {
		return "", fmt.Errorf("The row key is not valid.")
	}
	if len(m.PKCols) == 0 {
		v, ok := key["ctid"]
		if !ok || len(key) != 1 {
			return "", fmt.Errorf("The row key is not valid.")
		}
		return "ctid = " + args.add(v) + "::tid", nil
	}
	if len(key) != len(m.PKCols) {
		return "", fmt.Errorf("The row key does not match the primary key.")
	}
	var parts []string
	for _, pc := range m.PKCols {
		v, ok := key[pc]
		if !ok {
			return "", fmt.Errorf("The row key does not match the primary key.")
		}
		c := colByName(m.Columns, pc)
		parts = append(parts, pg.QuoteIdent(pc)+" = "+args.add(v)+"::"+c.Type)
	}
	return strings.Join(parts, " and "), nil
}

func valueExpr(c *ColumnMeta, v CellValue, args *sqlArgs) (string, error) {
	switch v.Mode {
	case "null":
		return "null", nil
	case "default":
		return "default", nil
	case "value", "":
		if v.V == "" && c.Base != "text" {
			return "", fmt.Errorf("Column %q needs a value. Type one or choose NULL or Default.", c.Name)
		}
		return args.add(v.V) + "::" + c.Type, nil
	}
	return "", fmt.Errorf("Column %q: unknown mode %q.", c.Name, v.Mode)
}

func (x *api) rowWrite(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b RowWrite
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	if b.Schema == "" || b.Table == "" {
		admin.WriteError(w, http.StatusBadRequest, "schema and table are required")
		return
	}
	if b.Role == "" {
		b.Role = "postgres"
	}
	if b.Role != "postgres" && b.Role != "anon" && b.Role != "authenticated" {
		admin.WriteError(w, http.StatusBadRequest, "role must be postgres, anon or authenticated")
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	ctx := r.Context()
	defer conn.Close(context.WithoutCancel(ctx))
	m, status, err := loadMeta(ctx, conn, b.Schema, b.Table)
	if err != nil {
		admin.WriteError(w, status, err.Error())
		return
	}
	if !m.Editable {
		admin.WriteError(w, http.StatusForbidden, b.Schema+"."+b.Table+" is read-only here.")
		return
	}
	q := pg.QuoteIdent(b.Schema) + "." + pg.QuoteIdent(b.Table)
	var args sqlArgs
	var sql string
	var want int64 = 1
	names := make([]string, 0, len(b.Values))
	for n := range b.Values {
		names = append(names, n)
	}
	sort.Strings(names)
	switch b.Op {
	case "insert":
		var cols, vals []string
		for _, n := range names {
			c := colByName(m.Columns, n)
			if c == nil {
				admin.WriteError(w, http.StatusUnprocessableEntity, fmt.Sprintf("Column %q does not exist.", n))
				return
			}
			e, err := valueExpr(c, b.Values[n], &args)
			if err != nil {
				admin.WriteError(w, http.StatusUnprocessableEntity, err.Error())
				return
			}
			cols, vals = append(cols, pg.QuoteIdent(n)), append(vals, e)
		}
		if len(cols) == 0 {
			sql = "insert into " + q + " default values"
		} else {
			sql = "insert into " + q + " (" + strings.Join(cols, ", ") + ") values (" + strings.Join(vals, ", ") + ")"
		}
	case "update":
		if len(b.Keys) != 1 {
			admin.WriteError(w, http.StatusBadRequest, "update needs exactly one row key")
			return
		}
		var sets []string
		for _, n := range names {
			c := colByName(m.Columns, n)
			if c == nil {
				admin.WriteError(w, http.StatusUnprocessableEntity, fmt.Sprintf("Column %q does not exist.", n))
				return
			}
			e, err := valueExpr(c, b.Values[n], &args)
			if err != nil {
				admin.WriteError(w, http.StatusUnprocessableEntity, err.Error())
				return
			}
			sets = append(sets, pg.QuoteIdent(n)+" = "+e)
		}
		if len(sets) == 0 {
			admin.WriteError(w, http.StatusUnprocessableEntity, "Nothing to change.")
			return
		}
		kc, err := keyClause(m, b.Keys[0], &args)
		if err != nil {
			admin.WriteError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		sql = "update " + q + " set " + strings.Join(sets, ", ") + " where " + kc
	case "delete":
		if len(b.Keys) == 0 || len(b.Keys) > maxDeleteKeys {
			admin.WriteError(w, http.StatusBadRequest, fmt.Sprintf("delete needs 1 to %d row keys", maxDeleteKeys))
			return
		}
		var ors []string
		for _, k := range b.Keys {
			kc, err := keyClause(m, k, &args)
			if err != nil {
				admin.WriteError(w, http.StatusUnprocessableEntity, err.Error())
				return
			}
			ors = append(ors, "("+kc+")")
		}
		want = int64(len(b.Keys))
		sql = "delete from " + q + " where " + strings.Join(ors, " or ")
	default:
		admin.WriteError(w, http.StatusBadRequest, "op must be insert, update or delete")
		return
	}
	res := &RowWriteResult{Role: b.Role, SQL: sql}
	tx, err := conn.Begin(ctx)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	fail := func(err error) {
		res.Error = toPGError(err)
		admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": res.Error.Message, "result": res})
	}
	if _, err := tx.Exec(ctx, "set local statement_timeout = '30s'"); err != nil {
		fail(err)
		return
	}
	if err := Impersonate(ctx, tx, b.Role, b.UserID); err != nil {
		fail(err)
		return
	}
	tag, err := tx.Exec(ctx, sql, append([]any{pgx.QueryExecModeSimpleProtocol}, []any(args)...)...)
	if err != nil {
		fail(err)
		return
	}
	res.Affected = tag.RowsAffected()
	if b.Op == "update" && res.Affected == 0 {
		fail(fmt.Errorf("No row was updated. It is hidden by row level security or it changed."))
		return
	}
	if b.Op == "delete" && res.Affected < want {
		// Nothing is kept: the deferred rollback undoes a partial delete.
		res.Error = &PGError{Message: fmt.Sprintf("Only %d of %d rows were deleted. The others are hidden by row level security or already gone.", res.Affected, want)}
		admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": res.Error.Message, "result": res})
		return
	}
	if b.Role == "postgres" {
		if err := tx.Commit(ctx); err != nil {
			fail(err)
			return
		}
		res.OK = true
		admin.WriteJSON(w, http.StatusOK, res)
		return
	}
	// Impersonated: the answer is real, the data is not kept.
	res.OK, res.RolledBack = true, true
	_ = tx.Rollback(context.WithoutCancel(ctx))
	admin.WriteJSON(w, http.StatusOK, res)
}
