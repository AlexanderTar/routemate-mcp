package hosted

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// snapshotName names the snapshot taken at t. Names sort in the order the
// snapshots were taken, which is what retention prunes by.
func snapshotName(t time.Time) string {
	return "snapshot-" + t.UTC().Format("20060102-150405") + ".db"
}

// SnapshotOnce takes one consistent snapshot of the store into dir,
// keeping the newest keep files, and returns the file taken. VACUUM INTO
// reads a consistent view while the server keeps writing, so snapshots
// need no downtime.
func SnapshotOnce(ctx context.Context, s *Store, dir string, keep int, now time.Time) (string, error) {
	if keep < 1 {
		return "", fmt.Errorf("hosted: snapshot: keep %d, want at least 1", keep)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("hosted: snapshot: %w", err)
	}
	dest := filepath.Join(dir, snapshotName(now))
	quoted := "'" + strings.ReplaceAll(dest, "'", "''") + "'"
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO "+quoted); err != nil {
		return "", fmt.Errorf("hosted: snapshot: %w", err)
	}
	if err := PruneSnapshots(dir, keep); err != nil {
		return "", err
	}
	return filepath.Base(dest), nil
}

// PruneSnapshots deletes all but the newest keep snapshots in dir. Files
// that are not snapshots are left alone.
func PruneSnapshots(dir string, keep int) error {
	if keep < 1 {
		return fmt.Errorf("hosted: snapshot: keep %d, want at least 1", keep)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("hosted: snapshot: %w", err)
	}
	var snaps []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "snapshot-") || !strings.HasSuffix(name, ".db") {
			continue
		}
		snaps = append(snaps, name)
	}
	slices.Sort(snaps)
	for _, name := range snaps[:max(0, len(snaps)-keep)] {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("hosted: snapshot: %w", err)
		}
	}
	return nil
}

// bootSnapshotDue reports whether the boot snapshot should be taken. It is
// skipped when the newest snapshot in dir is newer than interval, so
// restarts in a crash loop cannot push out every daily snapshot in favour
// of copies of a bad state. A missing directory or no snapshots means due.
func bootSnapshotDue(dir string, now time.Time, interval time.Duration) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	var newest time.Time
	found := false
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "snapshot-") || !strings.HasSuffix(name, ".db") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if !found || info.ModTime().After(newest) {
			newest = info.ModTime()
			found = true
		}
	}
	if !found {
		return true
	}
	return now.Sub(newest) >= interval
}

// StartSnapshotLoop takes a snapshot at boot when the newest snapshot is at
// least interval old, and then every interval until ctx ends. A failed
// snapshot is logged and retried on the next tick: it never stops the
// server. Snapshots sit on the same volume as the database: they protect
// against bad writes, not against losing the volume.
func StartSnapshotLoop(ctx context.Context, s *Store, dir string, keep int, interval time.Duration, clock func() time.Time, logger *slog.Logger) {
	go func() {
		take := func() {
			if _, err := SnapshotOnce(ctx, s, dir, keep, clock()); err != nil && logger != nil {
				logger.Error("snapshot failed", "error", err)
			}
		}
		if bootSnapshotDue(dir, clock(), interval) {
			take()
		}
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				take()
			}
		}
	}()
}
