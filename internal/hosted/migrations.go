package hosted

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
)

// migration is one numbered schema step. Later hosted packages add a new
// numbered migration only when a column is missing.
type migration struct {
	version string
	sql     string
}

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrations loads every numbered schema step in apply order from
// migrations/*.sql. Later hosted packages add a new numbered file only
// when a column is missing.
func migrations() []migration {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return nil
	}
	var out []migration
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		raw, err := migrationFiles.ReadFile("migrations/" + e.Name())
		if err != nil {
			continue
		}
		out = append(out, migration{version: e.Name(), sql: string(raw)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out
}

// Migrate applies pending migrations in order. It is safe to re-run.
// Each migration runs in one transaction with its schema_migrations row,
// so a half-applied version is never recorded.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("hosted: migrate bookkeeping: %w", err)
	}
	for _, m := range migrations() {
		var one int
		err := s.db.QueryRowContext(ctx,
			`SELECT 1 FROM schema_migrations WHERE version = ?`, m.version).Scan(&one)
		if err == nil {
			continue
		}
		if err := s.applyMigration(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

// applyMigration runs one migration and its bookkeeping row in a single
// transaction, so a failure never leaves a half-applied version recorded.
func (s *Store) applyMigration(ctx context.Context, m migration) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("hosted: migrate %s begin: %w", m.version, err)
	}
	rollback := func() { _ = tx.Rollback() }
	for _, stmt := range splitStatements(m.sql) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			rollback()
			return fmt.Errorf("hosted: migrate %s: %w", m.version, err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (?, datetime('now'))`,
		m.version); err != nil {
		rollback()
		return fmt.Errorf("hosted: migrate %s record: %w", m.version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("hosted: migrate %s commit: %w", m.version, err)
	}
	return nil
}

// splitStatements splits a migration file into single statements. Files
// hold no procedures or triggers, so a semicolon split is enough; comment
// lines are dropped first.
func splitStatements(sqlText string) []string {
	var kept []string
	for line := range strings.Lines(strings.TrimSpace(sqlText)) {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		kept = append(kept, line)
	}
	var stmts []string
	for stmt := range strings.SplitSeq(strings.Join(kept, "\n"), ";") {
		if trimmed := strings.TrimSpace(stmt); trimmed != "" {
			stmts = append(stmts, trimmed)
		}
	}
	return stmts
}

// newID returns a random url-safe id suffix.
func newID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
