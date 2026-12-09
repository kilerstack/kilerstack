package storage

import (
	"strings"
	"testing"
)

func TestPolicySpecValidate(t *testing.T) {
	good := PolicySpec{Name: "read all", Command: "select", Roles: []string{"anon", "public"}, Using: "bucket_id = 'a'"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	if good.Table != "objects" || good.Command != "SELECT" {
		t.Errorf("defaults not applied: %+v", good)
	}
	bad := map[string]PolicySpec{
		"no name":       {Command: "SELECT", Using: "true"},
		"long name":     {Name: strings.Repeat("a", 64), Command: "SELECT", Using: "true"},
		"bad command":   {Name: "x", Command: "TRUNCATE", Using: "true"},
		"bad table":     {Name: "x", Table: "public.users", Command: "SELECT", Using: "true"},
		"bad role":      {Name: "x", Command: "SELECT", Roles: []string{"a;b"}, Using: "true"},
		"semicolon":     {Name: "x", Command: "SELECT", Using: "true); drop table x"},
		"comment":       {Name: "x", Command: "SELECT", Using: "true -- x"},
		"block comment": {Name: "x", Command: "SELECT", Using: "true /* x */"},
		"select needs":  {Name: "x", Command: "SELECT"},
		"insert needs":  {Name: "x", Command: "INSERT", Using: "true"},
		"update needs":  {Name: "x", Command: "UPDATE", Check: "true"},
		"control char":  {Name: "x\x01", Command: "SELECT", Using: "true"},
	}
	for n, s := range bad {
		if err := s.Validate(); err == nil {
			t.Errorf("%s: want an error", n)
		}
	}
}

func TestPolicySQL(t *testing.T) {
	s := PolicySpec{Name: `a "quoted" name`, Command: "ALL", Roles: []string{"authenticated"}, Using: "x = 1", Check: "x = 2"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	want := "create policy \"a \"\"quoted\"\" name\"\n  on storage.objects\n  for all\n  to \"authenticated\"\n  using (x = 1)\n  with check (x = 2);"
	if got := s.SQL(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	pub := PolicySpec{Name: "p", Command: "SELECT", Roles: []string{"public"}, Using: "true"}
	_ = pub.Validate()
	if !strings.Contains(pub.SQL(), "to public\n") {
		t.Errorf("public role is not quoted: %s", pub.SQL())
	}
	rs := PolicySpec{Name: "r", Behavior: "Restrictive", Command: "SELECT", Using: "true"}
	if err := rs.Validate(); err != nil || !strings.Contains(rs.SQL(), "\n  as restrictive\n  for select") {
		t.Errorf("restrictive: %v\n%s", err, rs.SQL())
	}
	if err := (&PolicySpec{Name: "r", Behavior: "weird", Command: "SELECT", Using: "true"}).Validate(); err == nil {
		t.Error("unknown behavior")
	}
	ins := PolicySpec{Name: "i", Command: "INSERT", Using: "ignored", Check: "true"}
	_ = ins.Validate()
	if strings.Contains(ins.SQL(), "using") {
		t.Errorf("INSERT must not carry USING: %s", ins.SQL())
	}
	if _, err := DropPolicySQL("users", "x"); err == nil {
		t.Error("drop on another table")
	}
	if q, _ := DropPolicySQL("objects", `a"b`); q != `drop policy "a""b" on storage.objects;` {
		t.Errorf("drop sql %q", q)
	}
}

func TestPolicyTemplates(t *testing.T) {
	ids := map[string]bool{}
	for _, tp := range PolicyTemplates() {
		ids[tp.ID] = true
		s, err := PolicyFromTemplate(tp.ID, "my bucket")
		if err != nil {
			t.Fatalf("%s: %v", tp.ID, err)
		}
		if err := s.Validate(); err != nil {
			t.Errorf("%s: %v", tp.ID, err)
		}
		if !strings.Contains(s.SQL(), "'my bucket'") {
			t.Errorf("%s: bucket not quoted: %s", tp.ID, s.SQL())
		}
	}
	for _, want := range []string{"public-read", "authenticated-upload", "owner-only"} {
		if !ids[want] {
			t.Errorf("template %s missing", want)
		}
	}
	if _, err := PolicyFromTemplate("nope", "b"); err == nil {
		t.Error("unknown template")
	}
	if _, err := PolicyFromTemplate("public-read", ".bad"); err == nil {
		t.Error("bad bucket id")
	}
}

func TestBucketRefRe(t *testing.T) {
	m := bucketRefRe.FindStringSubmatch(`(bucket_id = 'it''s'::text)`)
	if m == nil || strings.ReplaceAll(m[1], "''", "'") != "it's" {
		t.Errorf("match = %v", m)
	}
}

func TestFolderPrefix(t *testing.T) {
	if folderPrefix("/a/b/") != "a/b/" || folderPrefix("a") != "a/" || folderPrefix("") != "/" {
		t.Error("folderPrefix")
	}
}
