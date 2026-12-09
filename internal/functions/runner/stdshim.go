package runner

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// stdShimName is the file in RunDir that stands in for std/http/server.ts.
const stdShimName = "std_http_server.js"

// stdServeRe finds imports of the old std HTTP server, the way older Supabase
// examples start a function: import { serve } from "https://deno.land/std@0.168.0/http/server.ts".
var stdServeRe = regexp.MustCompile(`https://deno\.land/std(?:@[0-9A-Za-z.\-]+)?/http/server\.ts`)

// stdServeURLs lists the std/http server URLs that the function's own files and
// the project's _shared directory import. Remote modules are not scanned.
func stdServeURLs(projDir, fnDir string) []string {
	seen := map[string]bool{}
	scan := func(root string) {
		files := 0
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != root && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			switch filepath.Ext(p) {
			case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".mts":
			default:
				return nil
			}
			if files++; files > 500 {
				return filepath.SkipAll
			}
			if st, err := d.Info(); err != nil || st.Size() > 2<<20 {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return nil
			}
			for _, u := range stdServeRe.FindAllString(string(b), -1) {
				seen[u] = true
			}
			return nil
		})
	}
	scan(fnDir)
	scan(filepath.Join(projDir, "_shared"))
	out := make([]string, 0, len(seen))
	for u := range seen {
		out = append(out, u)
	}
	sort.Strings(out)
	return out
}

// writeShimImportMap writes an import map that sends each std/http server URL to
// the stand-in, merged with the function's own import map (base, may be "").
// Relative targets of the base map are made absolute, since the new file lives elsewhere.
func writeShimImportMap(runDir, ref, slug, base string, urls []string, shim string) (string, error) {
	imports := map[string]string{}
	scopes := map[string]map[string]string{}
	if base != "" {
		b, err := os.ReadFile(base)
		if err != nil {
			return "", err
		}
		var m struct {
			Imports map[string]string            `json:"imports"`
			Scopes  map[string]map[string]string `json:"scopes"`
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return "", errors.New("import map is not plain JSON (" + filepath.Base(base) + ")")
		}
		dir := filepath.Dir(base)
		abs := func(v string) string {
			if strings.HasPrefix(v, "./") || strings.HasPrefix(v, "../") || v == "." || v == ".." {
				p := filepath.Join(dir, v)
				if strings.HasSuffix(v, "/") {
					p += "/"
				}
				return (&url.URL{Scheme: "file", Path: p}).String()
			}
			return v
		}
		for k, v := range m.Imports {
			imports[k] = abs(v)
		}
		for sk, sm := range m.Scopes {
			out := map[string]string{}
			for k, v := range sm {
				out[k] = abs(v)
			}
			scopes[abs(sk)] = out
		}
	}
	target := (&url.URL{Scheme: "file", Path: shim}).String()
	for _, u := range urls {
		if _, own := imports[u]; !own { // the function's own mapping wins
			imports[u] = target
		}
	}
	doc := map[string]any{"imports": imports}
	if len(scopes) > 0 {
		doc["scopes"] = scopes
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	p := filepath.Join(runDir, "im-"+safeName(ref)+"-"+safeName(slug)+".json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		return "", err
	}
	return p, nil
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
}
