package plugin

import (
	"os"
	"path/filepath"
	"strings"
)

// Lint checks a package (a directory or a .tar.gz) without a server: the
// manifest, the layout and the permissions. A .tar.gz is unpacked into a
// temporary directory that is removed again.
func Lint(src string) (*Manifest, Problems, error) {
	st, err := os.Stat(src)
	if err != nil {
		return nil, nil, err
	}
	dir := src
	if !st.IsDir() {
		if !strings.HasSuffix(src, ".tar.gz") && !strings.HasSuffix(src, ".tgz") {
			return nil, nil, pkgErr("%s: give a plugin directory or a .tar.gz", src)
		}
		tmp, err := os.MkdirTemp("", "kilerstack-plugin-")
		if err != nil {
			return nil, nil, err
		}
		defer os.RemoveAll(tmp)
		f, err := os.Open(src)
		if err != nil {
			return nil, nil, err
		}
		dir, err = ExtractTarGz(f, tmp)
		f.Close()
		if err != nil {
			return nil, Problems{{File: filepath.Base(src), Msg: err.Error()}}, nil
		}
	}
	p, ps := Load(dir)
	if ps != nil {
		return nil, ps, nil
	}
	return p.Manifest, nil, nil
}
