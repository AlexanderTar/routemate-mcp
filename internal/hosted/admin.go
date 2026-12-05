package hosted

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// ErrSignUpClosed refuses a new account: the cap is reached and the address
// is not on the allowlist.
var ErrSignUpClosed = errors.New("hosted: sign-ups are closed")

// signUpCapKey is the settings row holding the cap; no row means no cap.
const signUpCapKey = "signup_cap"

// insertUser adds a new account if the operator's sign-up cap allows it. An
// allowlisted address is always let in. Every way of creating an account
// goes through here, and the check and the insert are one statement.
func (s *Store) insertUser(ctx context.Context, u User) error {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (id, email, firebase_uid, created_at)
		 SELECT ?, ?, ?, ?
		 WHERE NOT EXISTS (SELECT 1 FROM settings WHERE key = ?)
		    OR EXISTS (SELECT 1 FROM signup_allowlist WHERE email = lower(?))
		    OR (SELECT COUNT(*) FROM users) < (SELECT CAST(value AS INTEGER) FROM settings WHERE key = ?)`,
		u.ID, u.Email, u.FirebaseUID, u.CreatedAt.Format(time.RFC3339Nano),
		signUpCapKey, u.Email, signUpCapKey)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrSignUpClosed
	}
	return nil
}

// Access is the operator's standing decision about an account.
type Access struct {
	// Comped is complimentary access: the only record of it.
	Comped bool
	// Suspended accounts may not call tools.
	Suspended bool
}

// Access returns the user's access flags.
func (s *Store) Access(ctx context.Context, userID string) (Access, error) {
	var a Access
	err := s.db.QueryRowContext(ctx,
		`SELECT comped_at IS NOT NULL, suspended_at IS NOT NULL FROM users WHERE id = ? AND deleted_at IS NULL`,
		userID).Scan(&a.Comped, &a.Suspended)
	if errors.Is(err, sql.ErrNoRows) {
		return Access{}, ErrNotFound
	}
	if err != nil {
		return Access{}, fmt.Errorf("hosted: access: %w", err)
	}
	return a, nil
}

// SetComped gives or takes away complimentary access, keeping the date it
// was first given.
func (s *Store) SetComped(ctx context.Context, userID string, on bool) error {
	return s.exec(ctx, `UPDATE users SET comped_at = CASE WHEN ? THEN COALESCE(comped_at, ?) END WHERE id = ?`,
		on, s.now().UTC().Format(time.RFC3339Nano), userID)
}

// SetSuspended suspends or restores an account.
func (s *Store) SetSuspended(ctx context.Context, userID string, on bool) error {
	return s.exec(ctx, `UPDATE users SET suspended_at = CASE WHEN ? THEN COALESCE(suspended_at, ?) END WHERE id = ?`,
		on, s.now().UTC().Format(time.RFC3339Nano), userID)
}

func (s *Store) exec(ctx context.Context, query string, args ...any) error {
	if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("hosted: admin: %w", err)
	}
	return nil
}

// SignUpCap returns the cap on accounts, and whether one is set.
func (s *Store) SignUpCap(ctx context.Context) (limit int, capped bool, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT CAST(value AS INTEGER) FROM settings WHERE key = ?`, signUpCapKey).Scan(&limit)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("hosted: sign-up cap: %w", err)
	}
	return limit, true, nil
}

// SetSignUpCap caps the number of accounts; zero admits only the allowlist.
func (s *Store) SetSignUpCap(ctx context.Context, limit int) error {
	return s.exec(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, signUpCapKey, strconv.Itoa(limit))
}

// ClearSignUpCap opens sign-ups to everyone.
func (s *Store) ClearSignUpCap(ctx context.Context) error {
	return s.exec(ctx, `DELETE FROM settings WHERE key = ?`, signUpCapKey)
}

// Allow lets an address sign up whatever the cap.
func (s *Store) Allow(ctx context.Context, email string) error {
	return s.exec(ctx, `INSERT INTO signup_allowlist (email, created_at) VALUES (?, ?)
		ON CONFLICT (email) DO NOTHING`, email, s.now().UTC().Format(time.RFC3339Nano))
}

// Disallow takes an address off the allowlist.
func (s *Store) Disallow(ctx context.Context, email string) error {
	return s.exec(ctx, `DELETE FROM signup_allowlist WHERE email = ?`, email)
}

// Allowlist returns the allowlisted addresses in order.
func (s *Store) Allowlist(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT email FROM signup_allowlist ORDER BY email`)
	if err != nil {
		return nil, fmt.Errorf("hosted: allowlist: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return nil, fmt.Errorf("hosted: allowlist: %w", err)
		}
		out = append(out, email)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("hosted: allowlist: %w", err)
	}
	return out, nil
}

// databaseEnv names the database file when --db is not given.
const databaseEnv = "ROUTEMATE_DB"

const adminUsage = `usage: routemate admin [--db PATH] COMMAND
  comp EMAIL | uncomp EMAIL        give or take away complimentary access
  suspend EMAIL | unsuspend EMAIL  stop or restore the account's tool calls
  delete EMAIL                     delete the account and everything it owns
  cap [N|off]                      show or set the cap on accounts (0: allowlist only)
  allow EMAIL | disallow EMAIL     let an address sign up whatever the cap
  allowlist                        show the allowlisted addresses
The database is --db, or ` + databaseEnv

// RunAdmin runs one admin command against the hosted database, alongside a
// running server. opts are the server's, so deleting an account does what it
// does on the account page.
func RunAdmin(ctx context.Context, args []string, out io.Writer, opts Options) (err error) {
	fs := flag.NewFlagSet("admin", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("db", os.Getenv(databaseEnv), "database file")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w\n%s", err, adminUsage)
	}
	command, rest := fs.Arg(0), fs.Args()
	if len(rest) > 0 {
		rest = rest[1:]
	}
	run, err := adminCommand(command, rest)
	if err != nil {
		return err
	}
	// Opening would create the file: a mistyped path must fail instead.
	if _, err := os.Stat(*path); err != nil {
		return fmt.Errorf("database %q: %w", *path, err)
	}
	store, err := Open(*path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	if err := store.Migrate(ctx); err != nil {
		return err
	}
	return run(ctx, New(store, opts), out)
}

type adminRun func(ctx context.Context, s *Server, out io.Writer) error

// adminCommand checks a command and its arguments before the database is
// touched.
func adminCommand(command string, args []string) (adminRun, error) {
	usage := errors.New(adminUsage)
	switch command {
	case "comp", "uncomp", "suspend", "unsuspend", "delete":
		if len(args) != 1 {
			return nil, usage
		}
		return accountCommand(command, normalEmail(args[0])), nil
	case "allow", "disallow":
		if len(args) != 1 {
			return nil, usage
		}
		email := normalEmail(args[0])
		if !validEmail(email) {
			return nil, fmt.Errorf("%q is not an email address", args[0])
		}
		return func(ctx context.Context, s *Server, out io.Writer) error {
			change, done := s.store.Allow, "allowed"
			if command == "disallow" {
				change, done = s.store.Disallow, "disallowed"
			}
			if err := change(ctx, email); err != nil {
				return err
			}
			_, err := fmt.Fprintf(out, "%s %s\n", done, email)
			return err
		}, nil
	case "allowlist":
		if len(args) != 0 {
			return nil, usage
		}
		return func(ctx context.Context, s *Server, out io.Writer) error {
			emails, err := s.store.Allowlist(ctx)
			if err != nil {
				return err
			}
			for _, email := range emails {
				if _, err := fmt.Fprintln(out, email); err != nil {
					return err
				}
			}
			return nil
		}, nil
	case "cap":
		return capCommand(args)
	default:
		return nil, usage
	}
}

func normalEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func accountCommand(command, email string) adminRun {
	return func(ctx context.Context, s *Server, out io.Writer) error {
		user, err := s.store.GetUserByEmail(ctx, email)
		if errors.Is(err, ErrNotFound) {
			return fmt.Errorf("no account for %q", email)
		}
		if err != nil {
			return err
		}
		switch command {
		case "comp", "uncomp":
			err = s.store.SetComped(ctx, user.ID, command == "comp")
		case "suspend", "unsuspend":
			err = s.store.SetSuspended(ctx, user.ID, command == "suspend")
		case "delete":
			err = s.DeleteAccount(ctx, user.ID)
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s %s: done\n", command, email)
		return err
	}
}

func capCommand(args []string) (adminRun, error) {
	show := func(ctx context.Context, s *Server, out io.Writer) error {
		limit, capped, err := s.store.SignUpCap(ctx)
		if err != nil {
			return err
		}
		value := "off"
		if capped {
			value = strconv.Itoa(limit)
		}
		_, err = fmt.Fprintf(out, "sign-up cap: %s\n", value)
		return err
	}
	if len(args) == 0 {
		return show, nil
	}
	if len(args) != 1 {
		return nil, errors.New(adminUsage)
	}
	var change func(context.Context, *Server) error
	if args[0] == "off" {
		change = func(ctx context.Context, s *Server) error { return s.store.ClearSignUpCap(ctx) }
	} else {
		limit, err := strconv.Atoi(args[0])
		if err != nil || limit < 0 {
			return nil, fmt.Errorf("cap %q: give a number of accounts, or off", args[0])
		}
		change = func(ctx context.Context, s *Server) error { return s.store.SetSignUpCap(ctx, limit) }
	}
	return func(ctx context.Context, s *Server, out io.Writer) error {
		if err := change(ctx, s); err != nil {
			return err
		}
		return show(ctx, s, out)
	}, nil
}
