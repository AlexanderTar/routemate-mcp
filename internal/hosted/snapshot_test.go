package hosted

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A snapshot keeps what the store knew: what a snapshot round-trips, a
// restore reads back.
func TestSnapshotRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "routemate.db")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	ctx := context.Background()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	made, err := store.CreateUser(ctx, "snapshot@example.com")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	snapDir := filepath.Join(dir, "snapshots")
	name, err := SnapshotOnce(ctx, store, snapDir, 7, time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if name == "" {
		t.Fatal("snapshot = empty name, want the file taken")
	}
	info, err := os.Stat(filepath.Join(snapDir, name))
	if err != nil || info.Size() == 0 {
		t.Fatalf("snapshot file = %v, size %d, want a non-empty file", err, func() int64 {
			if info != nil {
				return info.Size()
			}
			return 0
		}())
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	restored, err := Open(filepath.Join(snapDir, name))
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer func() { _ = restored.Close() }()
	got, err := restored.GetUser(ctx, made.ID)
	if err != nil {
		t.Fatalf("snapshot user: %v", err)
	}
	if got.Email != "snapshot@example.com" {
		t.Errorf("snapshot user email = %q, want the row taken", got.Email)
	}
}

// The boot take is skipped when the newest snapshot is fresher than the
// interval: seven restarts in a crash loop must not push out every daily
// snapshot in favour of copies of a bad state.
func TestBootSnapshotDue(t *testing.T) {
	now := time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC)
	interval := 24 * time.Hour
	seedSnap := func(t *testing.T, dir, name string, age time.Duration) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("seed"), 0o600); err != nil {
			t.Fatalf("seed: %v", err)
		}
		mtime := now.Add(-age)
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
	}

	cases := []struct {
		name  string
		seed  func(t *testing.T, dir string)
		snaps string
		want  bool
	}{
		{
			name:  "missing directory is due",
			seed:  func(t *testing.T, dir string) {},
			snaps: "no-such-dir",
			want:  true,
		},
		{
			name: "no snapshots is due",
			seed: func(t *testing.T, dir string) {},
			want: true,
		},
		{
			name: "fresh snapshot skips the boot take",
			seed: func(t *testing.T, dir string) {
				seedSnap(t, dir, "snapshot-20261203-010000.db", time.Hour)
			},
			want: false,
		},
		{
			name: "stale snapshot takes the boot snapshot",
			seed: func(t *testing.T, dir string) {
				seedSnap(t, dir, "snapshot-20261101-020000.db", 48*time.Hour)
			},
			want: true,
		},
		{
			name: "exactly interval old takes the boot snapshot",
			seed: func(t *testing.T, dir string) {
				seedSnap(t, dir, "snapshot-20261202-020000.db", interval)
			},
			want: true,
		},
		{
			name: "non-snapshot files are ignored",
			seed: func(t *testing.T, dir string) {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				if err := os.WriteFile(filepath.Join(dir, "routemate.db"), []byte("live"), 0o600); err != nil {
					t.Fatalf("seed: %v", err)
				}
			},
			want: true,
		},
		{
			name: "other files do not stop a fresh snapshot skipping",
			seed: func(t *testing.T, dir string) {
				seedSnap(t, dir, "snapshot-20261203-010000.db", time.Hour)
				if err := os.WriteFile(filepath.Join(dir, "routemate.db"), []byte("live"), 0o600); err != nil {
					t.Fatalf("seed: %v", err)
				}
			},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			snapDir := filepath.Join(dir, "snapshots")
			if tc.snaps != "" {
				snapDir = filepath.Join(dir, tc.snaps)
			}
			switch tc.name {
			case "missing directory is due":
				// snapDir was never created.
			case "no snapshots is due":
				if err := os.MkdirAll(snapDir, 0o700); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
			default:
				tc.seed(t, snapDir)
			}
			if got := bootSnapshotDue(snapDir, now, interval); got != tc.want {
				t.Errorf("bootSnapshotDue = %v, want %v", got, tc.want)
			}
		})
	}
}

// The loop still takes a boot snapshot when the newest one is stale: the
// table above covers the decision, this covers the wiring.
func TestStartSnapshotLoopTakesStaleBoot(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "routemate.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := store.CreateUser(ctx, "boot@example.com"); err != nil {
		t.Fatalf("create user: %v", err)
	}
	snapDir := filepath.Join(dir, "snapshots")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seed := filepath.Join(snapDir, "snapshot-20261101-020000.db")
	if err := os.WriteFile(seed, []byte("seed"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(seed, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	countSnaps := func() int {
		entries, err := os.ReadDir(snapDir)
		if err != nil {
			return -1
		}
		return len(entries)
	}
	loopCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSnapshotLoop(loopCtx, store, snapDir, 7, 24*time.Hour, time.Now, nil)
	deadline := time.Now().Add(5 * time.Second)
	for countSnaps() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if got := countSnaps(); got < 2 {
		t.Errorf("snapshots after boot with a stale snapshot = %d, want at least 2", got)
	}
}

// Retention keeps the newest snapshots and nothing else it owns: older
// snapshots go, files that are not snapshots stay.
func TestPruneSnapshots(t *testing.T) {
	cases := []struct {
		name  string
		files []string
		keep  int
		want  []string
	}{
		{
			name:  "prunes the oldest",
			files: []string{"snapshot-20261130-020000.db", "snapshot-20261201-020000.db", "snapshot-20261202-020000.db", "snapshot-20261203-020000.db"},
			keep:  2,
			want:  []string{"snapshot-20261202-020000.db", "snapshot-20261203-020000.db"},
		},
		{
			name:  "keeps everything under the limit",
			files: []string{"snapshot-20261202-020000.db", "snapshot-20261203-020000.db"},
			keep:  7,
			want:  []string{"snapshot-20261202-020000.db", "snapshot-20261203-020000.db"},
		},
		{
			name:  "leaves other files alone",
			files: []string{"snapshot-20261202-020000.db", "snapshot-20261203-020000.db", "routemate.db"},
			keep:  1,
			want:  []string{"routemate.db", "snapshot-20261203-020000.db"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte("data"), 0o600); err != nil {
					t.Fatalf("seed %s: %v", f, err)
				}
			}
			if err := PruneSnapshots(dir, tc.keep); err != nil {
				t.Fatalf("prune: %v", err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("read dir: %v", err)
			}
			var got []string
			for _, e := range entries {
				got = append(got, e.Name())
			}
			if len(got) != len(tc.want) {
				t.Fatalf("after prune = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("after prune = %v, want %v", got, tc.want)
				}
			}
		})
	}
}
