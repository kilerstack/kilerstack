package migrate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/pg"
)

// colInfo describes one column of a table.
type colInfo struct {
	Table     string `json:"table"`
	Name      string `json:"col"`
	Type      string `json:"type"`
	Generated bool   `json:"generated"`
	// Required: NOT NULL, no default, not an identity. A target column like
	// that, with no source column, makes every insert fail.
	Required bool `json:"required"`
}

// columnsSQL lists the columns of tables in one schema as a JSON array.
func columnsSQL(schema string, tables []string) string {
	var lits []string
	for _, t := range tables {
		lits = append(lits, pg.QuoteLiteral(t))
	}
	return `select coalesce(json_agg(json_build_object(
  'table', c.relname, 'col', a.attname, 'type', format_type(a.atttypid, a.atttypmod),
  'generated', a.attgenerated <> '', 'required', (a.attnotnull and not a.atthasdef and a.attidentity = '' and a.attgenerated = '')
) order by c.relname, a.attnum), '[]')
from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
where n.nspname = ` + pg.QuoteLiteral(schema) + ` and c.relname = any(array[` + strings.Join(lits, ",") + `])
  and c.relkind in ('r','p') and a.attnum > 0 and not a.attisdropped`
}

func groupColumns(cols []colInfo) map[string][]colInfo {
	m := map[string][]colInfo{}
	for _, c := range cols {
		m[c.Table] = append(m[c.Table], c)
	}
	return m
}

// targetColumns reads the columns of the project DB.
type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func targetColumns(ctx context.Context, q queryRower, schema string, tables []string) (map[string][]colInfo, error) {
	var raw []byte
	if err := q.QueryRow(ctx, columnsSQL(schema, tables)).Scan(&raw); err != nil {
		return nil, err
	}
	var cols []colInfo
	if err := json.Unmarshal(raw, &cols); err != nil {
		return nil, err
	}
	return groupColumns(cols), nil
}

func (s *source) columns(ctx context.Context, schema string, tables []string) (map[string][]colInfo, error) {
	var cols []colInfo
	if err := s.queryJSON(ctx, columnsSQL(schema, tables), &cols); err != nil {
		return nil, err
	}
	return groupColumns(cols), nil
}

// colMap compares the columns of one table on both sides.
type colMap struct {
	Common     []colInfo // copied (source order)
	SourceOnly []string  // dropped: the project has no such column
	TargetOnly []string  // filled by the project's default
	Missing    []string  // target-only and required: inserts would fail
	TypeDiff   []string  // same name, different type
}

func mapColumns(src, tgt []colInfo) colMap {
	var m colMap
	tm := map[string]colInfo{}
	for _, c := range tgt {
		tm[c.Name] = c
	}
	sm := map[string]bool{}
	for _, c := range src {
		sm[c.Name] = true
		t, ok := tm[c.Name]
		switch {
		case !ok:
			m.SourceOnly = append(m.SourceOnly, c.Name)
		case t.Generated:
			// The project computes this column itself.
		default:
			m.Common = append(m.Common, c)
			if t.Type != c.Type {
				m.TypeDiff = append(m.TypeDiff, fmt.Sprintf("%s: %s -> %s", c.Name, c.Type, t.Type))
			}
		}
	}
	for _, c := range tgt {
		if !sm[c.Name] && !c.Generated {
			m.TargetOnly = append(m.TargetOnly, c.Name)
			if c.Required {
				m.Missing = append(m.Missing, c.Name)
			}
		}
	}
	return m
}

func colList(cols []colInfo) string {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = pg.QuoteIdent(c.Name)
	}
	return strings.Join(names, ", ")
}

// copyTable copies rows of schema.table from the source into the project
// inside tx. It loads them into a temporary table first and inserts with
// ON CONFLICT DO NOTHING, so a second run (or rows that already exist) does
// not fail. It returns the number of rows read and inserted.
func (s *source) copyTable(ctx context.Context, tx pgx.Tx, schema, table string, common []colInfo) (read, inserted int64, err error) {
	if len(common) == 0 {
		return 0, 0, fmt.Errorf("%s.%s: no common columns", schema, table)
	}
	full := pg.QuoteIdent(schema) + "." + pg.QuoteIdent(table)
	cols := colList(common)
	if _, err := tx.Exec(ctx, "create temp table _gb_imp as select "+cols+" from "+full+" with no data"); err != nil {
		return 0, 0, fmt.Errorf("%s: temp table: %w", full, err)
	}
	stdout, wait, err := s.copyOut(ctx, "select "+cols+" from "+full)
	if err != nil {
		return 0, 0, err
	}
	tag, cerr := tx.Conn().PgConn().CopyFrom(ctx, stdout, "copy _gb_imp ("+cols+") from stdin")
	stdout.Close()
	if werr := wait(); werr != nil {
		return 0, 0, werr
	}
	if cerr != nil {
		return 0, 0, fmt.Errorf("%s: load: %w", full, cerr)
	}
	read = tag.RowsAffected()
	ins, err := tx.Exec(ctx, "insert into "+full+" ("+cols+") overriding system value select "+cols+" from _gb_imp on conflict do nothing")
	if err != nil {
		return 0, 0, fmt.Errorf("%s: insert: %w", full, err)
	}
	if _, err := tx.Exec(ctx, "drop table _gb_imp"); err != nil {
		return 0, 0, err
	}
	if err := fixSequences(ctx, tx, schema, table); err != nil {
		return 0, 0, err
	}
	return read, ins.RowsAffected(), nil
}

// fixSequences moves serial and identity sequences of a table past the
// largest copied value.
func fixSequences(ctx context.Context, tx pgx.Tx, schema, table string) error {
	full := pg.QuoteIdent(schema) + "." + pg.QuoteIdent(table)
	rows, err := tx.Query(ctx, `select a.attname, pg_get_serial_sequence($1, a.attname)
		from pg_attribute a where a.attrelid = $1::regclass and a.attnum > 0 and not a.attisdropped
		  and pg_get_serial_sequence($1, a.attname) is not null`, full)
	if err != nil {
		return err
	}
	type seq struct{ col, name string }
	var seqs []seq
	for rows.Next() {
		var s seq
		if err := rows.Scan(&s.col, &s.name); err != nil {
			rows.Close()
			return err
		}
		seqs = append(seqs, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, s := range seqs {
		q := fmt.Sprintf("select setval(%s, coalesce(max(%s), 1), max(%s) is not null) from %s",
			pg.QuoteLiteral(s.name), pg.QuoteIdent(s.col), pg.QuoteIdent(s.col), full)
		if _, err := tx.Exec(ctx, q); err != nil {
			return fmt.Errorf("%s: sequence %s: %w", full, s.name, err)
		}
	}
	return nil
}
