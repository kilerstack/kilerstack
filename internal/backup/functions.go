package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/kilerstack/kilerstack/internal/functions"
)

// functionsArchive packs functions/<ref>/ (dir "" when the project has no
// function files), the snapshot of the function rows and settings, and the
// files of the registered parts (plugins) into dest. It returns the size of
// the archive.
func (s *Service) functionsArchive(ctx context.Context, ref, dir, dest string, extra map[string][]byte) (int64, error) {
	snap, err := functions.TakeSnapshot(ctx, s.a.Manager, ref)
	if err != nil {
		return 0, err
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return 0, err
	}
	files := map[string][]byte{functions.SnapshotFile: data}
	for k, v := range extra {
		files[k] = v
	}
	return tarGzExtra(ctx, dir, dest, files)
}

// restoreFunctions unpacks a functions archive under the new ref and records
// its functions. The files of the old ref are at the top of the archive, so
// the old ref does not matter. It returns the secret names to set again.
func (s *Service) restoreFunctions(ctx context.Context, tarPath, ref string) ([]string, error) {
	dir := filepath.Join(s.a.Cfg.DataDir, "functions", ref)
	// The runtime container reads the files as another user: keep them readable.
	if err := untarGzMode(tarPath, dir, 0o755, 0o644); err != nil {
		return nil, err
	}
	snapPath := filepath.Join(dir, functions.SnapshotFile)
	data, err := os.ReadFile(snapPath)
	if os.IsNotExist(err) {
		return nil, nil // files only
	}
	if err != nil {
		return nil, err
	}
	_ = os.Remove(snapPath)
	var snap functions.Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("functions snapshot: %w", err)
	}
	return functions.RestoreSnapshot(ctx, s.a.Manager, ref, &snap)
}
