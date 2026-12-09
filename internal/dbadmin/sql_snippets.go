package dbadmin

// Saved queries of the SQL editor (meta DB table sql_snippets).
//
//	GET    /api/admin/projects/{ref}/sql/snippets
//	POST   /api/admin/projects/{ref}/sql/snippets               {name, sql, favorite}
//	GET    /api/admin/projects/{ref}/sql/snippets/{id}
//	PUT    /api/admin/projects/{ref}/sql/snippets/{id}          {name?, sql?, favorite?}
//	DELETE /api/admin/projects/{ref}/sql/snippets/{id}
//	POST   /api/admin/projects/{ref}/sql/snippets/{id}/duplicate

import (
	"context"
	_ "embed"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0601_sql_snippets.sql
var snippetsSQL string

// Limits of saved queries.
const (
	MaxSnippetName = 120
	MaxSnippetSQL  = 200000
	maxSnippets    = 500
)

// Snippet is one saved query.
type Snippet struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	SQL       string    `json:"sql"`
	Favorite  bool      `json:"favorite"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// regProject registers an admin route that needs an existing project.
func regProject(pattern string, f func(*api, http.ResponseWriter, *http.Request, *project.Project)) {
	admin.Register(pattern, func(a *app.App) http.Handler {
		x := shared(a)
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p, err := a.Manager.Get(req.Context(), req.PathValue("ref"))
			if err != nil {
				if errors.Is(err, project.ErrNotFound) {
					admin.WriteError(w, http.StatusNotFound, "project not found")
				} else {
					admin.WriteError(w, http.StatusInternalServerError, err.Error())
				}
				return
			}
			if p.Status == project.StatusCreating {
				admin.WriteError(w, http.StatusConflict, "project is still being created")
				return
			}
			f(x, w, req, p)
		})
	})
}

func init() {
	dbschema.Register(dbschema.Migration{ID: "0601_sql_snippets", Target: dbschema.Meta, SQL: snippetsSQL})
	const b = "/api/admin/projects/{ref}/sql"
	regProject("GET "+b+"/snippets", (*api).snippetList)
	regProject("POST "+b+"/snippets", (*api).snippetCreate)
	regProject("GET "+b+"/snippets/{id}", (*api).snippetGet)
	regProject("PUT "+b+"/snippets/{id}", (*api).snippetUpdate)
	regProject("DELETE "+b+"/snippets/{id}", (*api).snippetDelete)
	regProject("POST "+b+"/snippets/{id}/duplicate", (*api).snippetDuplicate)
	// A deleted project takes its saved queries and history with it.
	project.OnProjectDelete(func(ctx context.Context, m *project.Manager, p *project.Project) error {
		_, err := m.Meta.Exec(ctx, `delete from sql_snippets where ref=$1`, p.Ref)
		if err == nil {
			_, err = m.Meta.Exec(ctx, `delete from sql_history where ref=$1`, p.Ref)
		}
		return err
	})
}

// CleanSnippetName trims a name and cuts it to MaxSnippetName characters.
func CleanSnippetName(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > MaxSnippetName {
		s = string(r[:MaxSnippetName])
	}
	return s
}

func snippetID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		admin.WriteError(w, http.StatusBadRequest, "bad query id")
		return 0, false
	}
	return id, true
}

const snippetCols = `id, name, sql, favorite, created_at, updated_at`

func scanSnippet(row pgx.Row) (*Snippet, error) {
	var s Snippet
	if err := row.Scan(&s.ID, &s.Name, &s.SQL, &s.Favorite, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return nil, err
	}
	return &s, nil
}

func (x *api) snippetList(w http.ResponseWriter, r *http.Request, p *project.Project) {
	rows, err := x.a.Manager.Meta.Query(r.Context(),
		`select `+snippetCols+` from sql_snippets where ref=$1 order by updated_at desc, id desc limit $2`, p.Ref, maxSnippets)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []Snippet{}
	for rows.Next() {
		s, err := scanSnippet(rows)
		if err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, *s)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"snippets": out})
}

func (x *api) snippetGet(w http.ResponseWriter, r *http.Request, p *project.Project) {
	id, ok := snippetID(w, r)
	if !ok {
		return
	}
	s, err := scanSnippet(x.a.Manager.Meta.QueryRow(r.Context(), `select `+snippetCols+` from sql_snippets where id=$1 and ref=$2`, id, p.Ref))
	if errors.Is(err, pgx.ErrNoRows) {
		admin.WriteError(w, http.StatusNotFound, "query not found")
		return
	} else if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, s)
}

func (x *api) snippetCreate(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Name     string `json:"name"`
		SQL      string `json:"sql"`
		Favorite bool   `json:"favorite"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	b.Name = CleanSnippetName(b.Name)
	if b.Name == "" {
		b.Name = "Untitled query"
	}
	if len(b.SQL) > MaxSnippetSQL {
		admin.WriteError(w, http.StatusRequestEntityTooLarge, "the query is too large to save")
		return
	}
	var n int
	_ = x.a.Manager.Meta.QueryRow(r.Context(), `select count(*) from sql_snippets where ref=$1`, p.Ref).Scan(&n)
	if n >= maxSnippets {
		admin.WriteError(w, http.StatusConflict, "too many saved queries; delete some first")
		return
	}
	s, err := scanSnippet(x.a.Manager.Meta.QueryRow(r.Context(),
		`insert into sql_snippets(ref, name, sql, favorite) values($1,$2,$3,$4) returning `+snippetCols, p.Ref, b.Name, b.SQL, b.Favorite))
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusCreated, s)
}

func (x *api) snippetUpdate(w http.ResponseWriter, r *http.Request, p *project.Project) {
	id, ok := snippetID(w, r)
	if !ok {
		return
	}
	var b struct {
		Name     *string `json:"name"`
		SQL      *string `json:"sql"`
		Favorite *bool   `json:"favorite"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	var name *string
	if b.Name != nil {
		n := CleanSnippetName(*b.Name)
		if n == "" {
			admin.WriteError(w, http.StatusUnprocessableEntity, "the name cannot be empty")
			return
		}
		name = &n
	}
	if b.SQL != nil && len(*b.SQL) > MaxSnippetSQL {
		admin.WriteError(w, http.StatusRequestEntityTooLarge, "the query is too large to save")
		return
	}
	s, err := scanSnippet(x.a.Manager.Meta.QueryRow(r.Context(), `update sql_snippets set
		name = coalesce($3, name), sql = coalesce($4, sql), favorite = coalesce($5, favorite),
		updated_at = case when $4::text is null and $3::text is null then updated_at else now() end
		where id=$1 and ref=$2 returning `+snippetCols, id, p.Ref, name, b.SQL, b.Favorite))
	if errors.Is(err, pgx.ErrNoRows) {
		admin.WriteError(w, http.StatusNotFound, "query not found")
		return
	} else if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, s)
}

func (x *api) snippetDelete(w http.ResponseWriter, r *http.Request, p *project.Project) {
	id, ok := snippetID(w, r)
	if !ok {
		return
	}
	tag, err := x.a.Manager.Meta.Exec(context.WithoutCancel(r.Context()), `delete from sql_snippets where id=$1 and ref=$2`, id, p.Ref)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		admin.WriteError(w, http.StatusNotFound, "query not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (x *api) snippetDuplicate(w http.ResponseWriter, r *http.Request, p *project.Project) {
	id, ok := snippetID(w, r)
	if !ok {
		return
	}
	var n int
	_ = x.a.Manager.Meta.QueryRow(r.Context(), `select count(*) from sql_snippets where ref=$1`, p.Ref).Scan(&n)
	if n >= maxSnippets {
		admin.WriteError(w, http.StatusConflict, "too many saved queries; delete some first")
		return
	}
	s, err := scanSnippet(x.a.Manager.Meta.QueryRow(r.Context(), `insert into sql_snippets(ref, name, sql)
		select ref, left(name, $3) || ' (copy)', sql from sql_snippets where id=$1 and ref=$2 returning `+snippetCols, id, p.Ref, MaxSnippetName-7))
	if errors.Is(err, pgx.ErrNoRows) {
		admin.WriteError(w, http.StatusNotFound, "query not found")
		return
	} else if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusCreated, s)
}
