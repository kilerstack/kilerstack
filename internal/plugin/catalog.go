package plugin

// The plugin catalog (docs/plugins.md, "Install sources"):
//
//   - the catalog embedded in the binary (plugins/ of the repository), or the
//     directory in KILERSTACK_PLUGINS_DIR with the same layout;
//   - optional: KILERSTACK_PLUGIN_CATALOG_URL, an index.json on a web server,
//     with the packages next to it at <base>/<id>-<version>.tar.gz.
//
// index.json lists id, name, version, summary, permissions, sha256 and size
// per plugin. A package is checked against its SHA-256 before anything is
// unpacked; a mismatch is refused.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/plugins"
)

// IndexFile is the name of the catalog index.
const IndexFile = "index.json"

// Catalog sources.
const (
	SourceBuiltin = "builtin" // embedded in the binary
	SourceDir     = "dir"     // KILERSTACK_PLUGINS_DIR
	SourceURL     = "url"     // KILERSTACK_PLUGIN_CATALOG_URL
)

const (
	maxIndexBytes  = 1 << 20
	catalogTimeout = 20 * time.Second
	indexCacheTTL  = time.Minute
)

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// IndexEntry is one plugin of index.json.
type IndexEntry struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Summary     string   `json:"summary"`
	Permissions []string `json:"permissions"`
	SHA256      string   `json:"sha256"`
	Size        int64    `json:"size"`
}

func (e IndexEntry) check() error {
	if !ValidID(e.ID) {
		return fmt.Errorf("%q is not a plugin id", e.ID)
	}
	if _, err := ParseVersion(e.Version); err != nil {
		return fmt.Errorf("%s: %v", e.ID, err)
	}
	if !sha256Re.MatchString(e.SHA256) {
		return fmt.Errorf("%s: sha256 must be 64 lower-case hex digits", e.ID)
	}
	if e.Size <= 0 || e.Size > MaxPackageBytes {
		return fmt.Errorf("%s: size must be between 1 and %d", e.ID, MaxPackageBytes)
	}
	return nil
}

// BuildIndex packs and lints every plugin directory of a catalog file
// system and returns its index, sorted by id. A directory without a manifest
// is skipped. The directory name must be the plugin id.
func BuildIndex(fsys fs.FS) ([]IndexEntry, error) {
	ents, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	out := []IndexEntry{}
	for _, d := range ents {
		if !d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			continue
		}
		if _, err := fs.Stat(fsys, d.Name()+"/"+ManifestFile); err != nil {
			continue
		}
		sub, err := fs.Sub(fsys, d.Name())
		if err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		if err := PackFS(sub, &buf); err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name(), err)
		}
		m, err := lintArchive(buf.Bytes())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name(), err)
		}
		if m.ID != d.Name() {
			return nil, fmt.Errorf("%s: the directory name must be the plugin id (%s)", d.Name(), m.ID)
		}
		perms := []string{}
		for _, p := range m.Perms() {
			perms = append(perms, p.String())
		}
		out = append(out, IndexEntry{ID: m.ID, Name: m.Name, Version: m.Version, Summary: m.Summary, Permissions: perms,
			SHA256: checksum(buf.Bytes()), Size: int64(buf.Len())})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// MarshalIndex is the text of index.json.
func MarshalIndex(entries []IndexEntry) []byte {
	if entries == nil {
		entries = []IndexEntry{}
	}
	b, _ := json.MarshalIndent(entries, "", "  ")
	return append(b, '\n')
}

// lintArchive unpacks a package into a temporary directory and lints it.
func lintArchive(b []byte) (*Manifest, error) {
	tmp, err := os.MkdirTemp("", "kilerstack-plugin-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	root, err := ExtractTarGz(bytes.NewReader(b), tmp)
	if err != nil {
		return nil, err
	}
	p, ps := Load(root)
	if ps != nil {
		return nil, ps
	}
	return p.Manifest, nil
}

func parseIndex(b []byte) ([]IndexEntry, error) {
	var out []IndexEntry
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("index.json is not a JSON list: %v", err)
	}
	for _, e := range out {
		if err := e.check(); err != nil {
			return nil, fmt.Errorf("index.json: %v", err)
		}
	}
	return out, nil
}

// CatalogEntry is a catalog plugin as the API lists it.
type CatalogEntry struct {
	IndexEntry
	Source string `json:"source"`
	// Per project (GET .../catalog?ref=): the installed version and status.
	Installed       string `json:"installed_version,omitempty"`
	Status          string `json:"status,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
}

// SourceInfo describes one catalog source and whether it could be read.
type SourceInfo struct {
	Kind    string `json:"kind"`
	Where   string `json:"where,omitempty"`
	Plugins int    `json:"plugins"`
	Error   string `json:"error,omitempty"`
}

// catalog reads the catalog sources.
type catalog struct {
	local     fs.FS
	localKind string
	localDir  string
	url       string
	client    *http.Client

	mu      sync.Mutex
	remote  []IndexEntry
	remErr  string
	fetched time.Time
}

var (
	catOnce sync.Once
	cat     *catalog
)

// sharedCatalog builds the catalog from the environment once.
func sharedCatalog() *catalog {
	catOnce.Do(func() {
		cat = newCatalog(strings.TrimSpace(names.Getenv("KILERSTACK_PLUGINS_DIR")),
			strings.TrimSpace(names.Getenv("KILERSTACK_PLUGIN_CATALOG_URL")))
	})
	return cat
}

func newCatalog(dir, rawURL string) *catalog {
	c := &catalog{local: plugins.FS, localKind: SourceBuiltin, url: rawURL, client: &http.Client{Timeout: catalogTimeout}}
	if dir != "" {
		c.local, c.localKind, c.localDir = os.DirFS(dir), SourceDir, dir
	}
	return c
}

func (c *catalog) localIndex() ([]IndexEntry, error) {
	b, err := fs.ReadFile(c.local, IndexFile)
	if errors.Is(err, fs.ErrNotExist) {
		return []IndexEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	return parseIndex(b)
}

// remoteIndex fetches the index of the URL source, cached for a minute.
func (c *catalog) remoteIndex(ctx context.Context) ([]IndexEntry, error) {
	if c.url == "" {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.fetched) < indexCacheTTL {
		if c.remErr != "" {
			return nil, errors.New(c.remErr)
		}
		return c.remote, nil
	}
	b, err := c.fetch(ctx, c.url, maxIndexBytes)
	var list []IndexEntry
	if err == nil {
		list, err = parseIndex(b)
	}
	c.fetched, c.remote, c.remErr = time.Now(), list, ""
	if err != nil {
		c.remErr = err.Error()
	}
	return list, err
}

// fetch GETs a URL with a size limit.
func (c *catalog) fetch(ctx context.Context, u string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("catalog %s: %v", redactURL(u), err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("catalog %s: HTTP %d", redactURL(u), res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("catalog %s: %v", redactURL(u), err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("catalog %s: larger than %d bytes", redactURL(u), limit)
	}
	return b, nil
}

// redactURL drops a user:password part from a URL for messages.
func redactURL(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return "(bad URL)"
	}
	return p.Redacted()
}

// packageURL is <base>/<id>-<version>.tar.gz next to the index.
func (c *catalog) packageURL(e IndexEntry) (string, error) {
	base, err := url.Parse(c.url)
	if err != nil {
		return "", err
	}
	return base.ResolveReference(&url.URL{Path: path.Base(e.ID + "-" + e.Version + ".tar.gz")}).String(), nil
}

// list returns every catalog entry with its source, and the state of the sources.
func (c *catalog) list(ctx context.Context) ([]CatalogEntry, []SourceInfo) {
	var out []CatalogEntry
	var infos []SourceInfo
	where := c.localDir
	loc, err := c.localIndex()
	info := SourceInfo{Kind: c.localKind, Where: where, Plugins: len(loc)}
	if err != nil {
		info.Error = err.Error()
	}
	infos = append(infos, info)
	for _, e := range loc {
		out = append(out, CatalogEntry{IndexEntry: e, Source: c.localKind})
	}
	if c.url != "" {
		rem, err := c.remoteIndex(ctx)
		info := SourceInfo{Kind: SourceURL, Where: redactURL(c.url), Plugins: len(rem)}
		if err != nil {
			info.Error = err.Error()
		}
		infos = append(infos, info)
		for _, e := range rem {
			out = append(out, CatalogEntry{IndexEntry: e, Source: SourceURL})
		}
	}
	return out, infos
}

// latest keeps one entry per id: the highest version; the local catalog wins a tie.
func latest(all []CatalogEntry) []CatalogEntry {
	best := map[string]int{}
	var out []CatalogEntry
	for _, e := range all {
		i, ok := best[e.ID]
		if !ok {
			best[e.ID] = len(out)
			out = append(out, e)
			continue
		}
		if newer(e.Version, out[i].Version) {
			out[i] = e
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// newer reports whether version a is higher than b.
func newer(a, b string) bool {
	va, err1 := ParseVersion(a)
	vb, err2 := ParseVersion(b)
	return err1 == nil && err2 == nil && va.Compare(vb) > 0
}

// find returns the entry of id: the exact version, or the latest one.
func (c *catalog) find(ctx context.Context, id, version string) (*CatalogEntry, error) {
	all, infos := c.list(ctx)
	var hit *CatalogEntry
	for i := range all {
		e := all[i]
		if e.ID != id || (version != "" && e.Version != version) {
			continue
		}
		if hit == nil || newer(e.Version, hit.Version) {
			hit = &e
		}
	}
	if hit == nil {
		for _, s := range infos {
			if s.Error != "" {
				return nil, refuse(404, "plugin %s is not in the catalog (the %s catalog could not be read: %s)", id, s.Kind, s.Error)
			}
		}
		if version != "" {
			return nil, refuse(404, "plugin %s %s is not in the catalog", id, version)
		}
		return nil, refuse(404, "plugin %s is not in the catalog", id)
	}
	return hit, nil
}

// archive returns the .tar.gz of a catalog entry, checked against the
// SHA-256 and size of the index. Nothing is unpacked before that check.
func (c *catalog) archive(ctx context.Context, e *CatalogEntry) ([]byte, error) {
	var b []byte
	switch e.Source {
	case SourceURL:
		u, err := c.packageURL(e.IndexEntry)
		if err != nil {
			return nil, err
		}
		if b, err = c.fetch(ctx, u, MaxPackageBytes); err != nil {
			return nil, refuse(502, "%v", err)
		}
	default:
		sub, err := fs.Sub(c.local, e.ID)
		if err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		if err := PackFS(sub, &buf); err != nil {
			return nil, refuse(500, "catalog package %s: %v", e.ID, err)
		}
		b = buf.Bytes()
	}
	sum := sha256.Sum256(b)
	if got := hex.EncodeToString(sum[:]); got != e.SHA256 || int64(len(b)) != e.Size {
		hint := "the package was changed after the index was written"
		if e.Source != SourceURL {
			hint = "index.json is out of date: run kilerstack plugin index"
		}
		return nil, refuse(502, "package %s %s from the %s catalog does not match its SHA-256 in index.json (%s); nothing was installed",
			e.ID, e.Version, e.Source, hint)
	}
	return b, nil
}
