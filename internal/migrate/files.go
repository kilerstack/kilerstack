package migrate

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// File is one migration script.
type File struct {
	Name string `json:"name"` // base file name, for example 20240101000000_init.sql
	SQL  string `json:"sql"`
}

// stdName is the Supabase CLI file name pattern: <digits>_<name>.sql.
var stdName = regexp.MustCompile(`^([0-9]+)_(.*)\.sql$`)

// Version and name of a file as the Supabase CLI records them in
// supabase_migrations.schema_migrations. A file that does not follow the
// <digits>_<name>.sql pattern (sayitup: complete_scheme_new.sql) uses its
// name without ".sql" as both version and name.
func versionAndName(fileName string) (version, name string) {
	base := filepath.Base(fileName)
	if m := stdName.FindStringSubmatch(base); m != nil {
		return m[1], m[2]
	}
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	return stem, stem
}

// Collect reads migration files from local paths. A path is either a
// directory (the Supabase CLI layout: only <digits>_<name>.sql files, sorted
// by version) or a single .sql file (any name). Files from several paths keep
// the order of the arguments, so a non-standard layout works:
//
//	kilerstack db push <ref> complete_scheme_new.sql 006_a.sql 007_b.sql
//
// Warnings list directory entries that were ignored.
func Collect(paths []string) (files []File, warnings []string, err error) {
	if len(paths) == 0 {
		return nil, nil, fmt.Errorf("no migration path given")
	}
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			return nil, nil, err
		}
		if !st.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, nil, err
			}
			files = append(files, File{Name: filepath.Base(p), SQL: string(b)})
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, nil, err
		}
		var dir []File
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if !stdName.MatchString(e.Name()) {
				if strings.HasSuffix(e.Name(), ".sql") {
					warnings = append(warnings, fmt.Sprintf("%s: ignored (name is not <version>_<name>.sql; pass the file path to apply it)", filepath.Join(p, e.Name())))
				}
				continue
			}
			b, err := os.ReadFile(filepath.Join(p, e.Name()))
			if err != nil {
				return nil, nil, err
			}
			dir = append(dir, File{Name: e.Name(), SQL: string(b)})
		}
		sort.SliceStable(dir, func(i, j int) bool { return lessVersion(dir[i].Name, dir[j].Name) })
		files = append(files, dir...)
	}
	if len(files) == 0 {
		return nil, warnings, fmt.Errorf("no migration files found")
	}
	return files, warnings, nil
}

// lessVersion orders by numeric version, then by name.
func lessVersion(a, b string) bool {
	va, _ := versionAndName(a)
	vb, _ := versionAndName(b)
	ta, tb := strings.TrimLeft(va, "0"), strings.TrimLeft(vb, "0")
	if len(ta) != len(tb) {
		return len(ta) < len(tb)
	}
	if ta != tb {
		return ta < tb
	}
	return a < b
}
