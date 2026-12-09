package panel

// Schema Visualizer: the server lays out the tables and foreign keys of one
// schema and the template draws them as inline SVG. Zoom and pan are done by
// static/database_graph.js on the group #gv-world.

import (
	"fmt"
	"sort"
	"strings"
)

type gvColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
	Identity bool   `json:"identity"`
	PK       bool   `json:"pk"`
	Unique   bool   `json:"unique"`
}

type gvTableIn struct {
	Name    string     `json:"name"`
	Kind    string     `json:"kind"`
	Columns []gvColumn `json:"columns"`
}

type gvFKIn struct {
	Name      string   `json:"name"`
	FromTable string   `json:"from_table"`
	FromCols  []string `json:"from_cols"`
	ToSchema  string   `json:"to_schema"`
	ToTable   string   `json:"to_table"`
	ToCols    []string `json:"to_cols"`
}

// Drawn parts. Positions are in SVG user units.
type gvRow struct {
	Name, Type, Full string
	Y                int // baseline of the text
	Top              int // top of the row rectangle
	PK, Identity     bool
	Unique, Nullable bool
	Mark             string // "pk", "id", "uq", "" (the small symbol)
}

type gvNode struct {
	Key, Title, Kind string
	External         bool
	X, Y, W, H       int
	Rows             []gvRow
	More             int // columns that are not drawn
	MoreY            int
	Search           string // lower-case name for the find box
}

type gvEdge struct {
	D, Label string
	From, To string
}

type gvGraph struct {
	Schema   string
	Nodes    []gvNode
	Edges    []gvEdge
	W, H     int
	Tables   int
	Mermaid  string
	FKCount  int
	Overflow bool
}

const (
	gvW       = 250
	gvHead    = 34
	gvRowH    = 24
	gvGapX    = 110
	gvGapY    = 44
	gvColMaxH = 1500
	gvMaxCols = 40
)

func gvKey(schema, table string) string { return schema + "." + table }

// dbLayoutGraph places the nodes in layers: a table that others point to sits left of the tables that point to it.
func dbLayoutGraph(schema string, tables []gvTableIn, fks []gvFKIn) *gvGraph {
	g := &gvGraph{Schema: schema, Tables: len(tables), FKCount: len(fks)}
	type n struct {
		key, name, kind string
		external        bool
		cols            []gvColumn
		level           int
	}
	nodes := map[string]*n{}
	order := []string{}
	for _, t := range tables {
		k := gvKey(schema, t.Name)
		nodes[k] = &n{key: k, name: t.Name, kind: t.Kind, cols: t.Columns}
		order = append(order, k)
	}
	// Tables of other schemas that a key points to appear as small outside nodes with the key columns only.
	for _, f := range fks {
		k := gvKey(f.ToSchema, f.ToTable)
		if f.ToSchema == schema {
			continue
		}
		x := nodes[k]
		if x == nil {
			x = &n{key: k, name: k, external: true, kind: "r"}
			nodes[k] = x
			order = append(order, k)
		}
		for _, c := range f.ToCols {
			have := false
			for _, e := range x.cols {
				have = have || e.Name == c
			}
			if !have {
				x.cols = append(x.cols, gvColumn{Name: c, PK: true})
			}
		}
	}
	sort.Strings(order)
	// layers: child level = parent level + 1 (bounded: a cycle stops after len(nodes) rounds)
	for round := 0; round < len(nodes)+1; round++ {
		changed := false
		for _, f := range fks {
			child, parent := nodes[gvKey(schema, f.FromTable)], nodes[gvKey(f.ToSchema, f.ToTable)]
			if child == nil || parent == nil || child == parent {
				continue
			}
			if child.level < parent.level+1 && parent.level+1 < len(nodes) {
				child.level = parent.level + 1
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	// tables without any key go to the end as a grid, so they do not make one tall column
	linked := map[string]bool{}
	for _, f := range fks {
		linked[gvKey(schema, f.FromTable)] = true
		linked[gvKey(f.ToSchema, f.ToTable)] = true
	}
	maxLevel := 0
	for _, k := range order {
		if nodes[k].level > maxLevel {
			maxLevel = nodes[k].level
		}
	}
	byLevel := map[int][]string{}
	var loose []string
	for _, k := range order {
		if !linked[k] {
			loose = append(loose, k)
			continue
		}
		byLevel[nodes[k].level] = append(byLevel[nodes[k].level], k)
	}
	place := map[string]*gvNode{}
	build := func(k string) *gvNode {
		x := nodes[k]
		cols := x.cols
		gn := &gvNode{Key: k, Title: x.name, Kind: x.kind, External: x.external, W: gvW, Search: strings.ToLower(x.name)}
		if x.external {
			gn.Title = x.name
		}
		shown := cols
		if len(shown) > gvMaxCols {
			shown = shown[:gvMaxCols]
			gn.More = len(cols) - gvMaxCols
		}
		for i, c := range shown {
			top := gvHead + i*gvRowH
			r := gvRow{Name: cut(c.Name, 22), Full: c.Name + " " + c.Type, Type: cut(c.Type, 16), Top: top, Y: top + 16, PK: c.PK, Identity: c.Identity, Unique: c.Unique, Nullable: c.Nullable}
			switch {
			case c.PK:
				r.Mark = "pk"
			case c.Identity:
				r.Mark = "id"
			case c.Unique:
				r.Mark = "uq"
			}
			gn.Rows = append(gn.Rows, r)
		}
		gn.H = gvHead + len(shown)*gvRowH + 8
		if gn.More > 0 {
			gn.MoreY = gn.H + 4
			gn.H += gvRowH
		}
		return gn
	}
	x := 0
	totalH := 0
	var all []*gvNode
	for lvl := 0; lvl <= maxLevel; lvl++ {
		ks := byLevel[lvl]
		if len(ks) == 0 {
			continue
		}
		y := 0
		for _, k := range ks {
			gn := build(k)
			if y > 0 && y+gn.H > gvColMaxH {
				x += gvW + gvGapX
				y = 0
			}
			gn.X, gn.Y = x, y
			y += gn.H + gvGapY
			totalH = max(totalH, y)
			place[k] = gn
			all = append(all, gn)
		}
		x += gvW + gvGapX
	}
	if len(loose) > 0 {
		// Tables without a key go below the linked tables, in a grid as wide as the linked part (at least 3 columns).
		perRow := max(3, (max(x, gvW)+gvGapX)/(gvW+gvGapX/2))
		cols := min(perRow, len(loose))
		startY := 0
		if len(all) > 0 {
			startY = totalH + gvGapY
		}
		cx, cy, rowH, i := 0, startY, 0, 0
		for _, k := range loose {
			gn := build(k)
			if i == cols {
				i, cx, cy, rowH = 0, 0, cy+rowH+gvGapY, 0
			}
			gn.X, gn.Y = cx, cy
			cx += gvW + gvGapX/2
			rowH = max(rowH, gn.H)
			i++
			place[k] = gn
			all = append(all, gn)
			totalH = max(totalH, cy+rowH)
		}
		x = max(x, cols*(gvW+gvGapX/2)+gvGapX/2)
	}
	if len(all) > 0 {
		x -= gvGapX / 2
	}
	g.W, g.H = max(x, 400), max(totalH, 200)
	sort.SliceStable(all, func(i, j int) bool { return all[i].Key < all[j].Key })
	for _, gn := range all {
		g.Nodes = append(g.Nodes, *gn)
	}
	rowY := func(gn *gvNode, col string) int {
		for _, r := range gn.Rows {
			if strings.HasPrefix(r.Full, col+" ") {
				return gn.Y + r.Top + gvRowH/2
			}
		}
		return gn.Y + gvHead/2
	}
	for _, f := range fks {
		a, b := place[gvKey(schema, f.FromTable)], place[gvKey(f.ToSchema, f.ToTable)]
		if a == nil || b == nil {
			continue
		}
		fc, tc := "", ""
		if len(f.FromCols) > 0 {
			fc = f.FromCols[0]
		}
		if len(f.ToCols) > 0 {
			tc = f.ToCols[0]
		}
		y1, y2 := rowY(a, fc), rowY(b, tc)
		var x1, x2, dx int
		switch {
		case a == b:
			x1, x2, dx = a.X+a.W, a.X+a.W, 60
		case a.X > b.X:
			x1, x2, dx = a.X, b.X+b.W, -70
		case a.X < b.X:
			x1, x2, dx = a.X+a.W, b.X, 70
		default:
			x1, x2, dx = a.X+a.W, b.X+b.W, 70
		}
		d := fmt.Sprintf("M%d %d C%d %d %d %d %d %d", x1, y1, x1+dx, y1, x2-func() int {
			if a.X == b.X {
				return -dx
			}
			return dx
		}(), y2, x2, y2)
		g.Edges = append(g.Edges, gvEdge{D: d, Label: f.Name + ": " + strings.Join(f.FromCols, ", ") + " references " + gvKey(f.ToSchema, f.ToTable) + " (" + strings.Join(f.ToCols, ", ") + ")",
			From: a.Key, To: b.Key})
	}
	g.Mermaid = dbMermaidER(schema, tables, fks)
	return g
}

// dbMermaidER writes the schema as a Mermaid erDiagram.
func dbMermaidER(schema string, tables []gvTableIn, fks []gvFKIn) string {
	var b strings.Builder
	b.WriteString("erDiagram\n")
	safe := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
				return r
			}
			return '_'
		}, s)
	}
	for _, t := range tables {
		b.WriteString("  " + safe(t.Name) + " {\n")
		for _, c := range t.Columns {
			typ := strings.Fields(strings.NewReplacer("[]", "_array", "(", "_", ")", "", ",", "_").Replace(c.Type))
			tn := "text"
			if len(typ) > 0 {
				tn = safe(typ[0])
			}
			key := ""
			if c.PK {
				key = " PK"
			} else if c.Unique {
				key = " UK"
			}
			b.WriteString("    " + tn + " " + safe(c.Name) + key + "\n")
		}
		b.WriteString("  }\n")
	}
	for _, f := range fks {
		to := f.ToTable
		if f.ToSchema != schema {
			to = f.ToSchema + "_" + f.ToTable
		}
		b.WriteString("  " + safe(to) + " ||--o{ " + safe(f.FromTable) + " : \"" + strings.ReplaceAll(strings.Join(f.FromCols, ","), `"`, "") + "\"\n")
	}
	return b.String()
}
