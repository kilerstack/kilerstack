package panel

import (
	"strings"
	"testing"
)

func TestLayoutGraphPlacesParentsLeftOfChildren(t *testing.T) {
	tables := []gvTableIn{
		{Name: "authors", Columns: []gvColumn{{Name: "id", Type: "bigint", PK: true}}},
		{Name: "posts", Columns: []gvColumn{{Name: "id", Type: "bigint", PK: true}, {Name: "author_id", Type: "bigint"}}},
		{Name: "loose", Columns: []gvColumn{{Name: "id", Type: "int"}}},
	}
	fks := []gvFKIn{{Name: "posts_author_fk", FromTable: "posts", FromCols: []string{"author_id"}, ToSchema: "public", ToTable: "authors", ToCols: []string{"id"}}}
	g := dbLayoutGraph("public", tables, fks)
	pos := map[string]gvNode{}
	for _, n := range g.Nodes {
		pos[n.Title] = n
	}
	if pos["authors"].X >= pos["posts"].X {
		t.Errorf("authors at %d should be left of posts at %d", pos["authors"].X, pos["posts"].X)
	}
	if pos["loose"].Y <= pos["posts"].Y {
		t.Errorf("tables without keys go below the linked tables")
	}
	if len(g.Edges) != 1 || !strings.HasPrefix(g.Edges[0].D, "M") {
		t.Errorf("edges: %+v", g.Edges)
	}
	if !strings.Contains(g.Mermaid, "authors ||--o{ posts") {
		t.Errorf("mermaid: %s", g.Mermaid)
	}
}

func TestLayoutGraphKeepsCycleAndSelfReference(t *testing.T) {
	tables := []gvTableIn{{Name: "a", Columns: []gvColumn{{Name: "id"}, {Name: "b_id"}}}, {Name: "b", Columns: []gvColumn{{Name: "id"}, {Name: "a_id"}}}, {Name: "tree", Columns: []gvColumn{{Name: "id"}, {Name: "parent"}}}}
	fks := []gvFKIn{
		{Name: "a_b", FromTable: "a", FromCols: []string{"b_id"}, ToSchema: "public", ToTable: "b", ToCols: []string{"id"}},
		{Name: "b_a", FromTable: "b", FromCols: []string{"a_id"}, ToSchema: "public", ToTable: "a", ToCols: []string{"id"}},
		{Name: "t_t", FromTable: "tree", FromCols: []string{"parent"}, ToSchema: "public", ToTable: "tree", ToCols: []string{"id"}},
	}
	g := dbLayoutGraph("public", tables, fks)
	if len(g.Nodes) != 3 || len(g.Edges) != 3 {
		t.Errorf("nodes %d edges %d", len(g.Nodes), len(g.Edges))
	}
}

func TestLogRangeAndURL(t *testing.T) {
	d := &logData{Base: "/projects/x/logs", Service: "db", Range: "1h", Chart: true, Limit: 200}
	if got := d.URL("range", "5m"); got != "/projects/x/logs?range=5m&service=db" {
		t.Errorf("URL = %s", got)
	}
	d.Level = []string{"error", "warn"}
	if got := d.URL("level", ""); strings.Contains(got, "level=") {
		t.Errorf("level not dropped: %s", got)
	}
}
