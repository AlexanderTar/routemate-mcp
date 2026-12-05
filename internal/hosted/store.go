package hosted

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound reports a missing row.
var ErrNotFound = errors.New("hosted: not found")

// Token kinds stored in oauth_tokens.
const (
	TokenAccess  = "access"
	TokenRefresh = "refresh"
)

// User is one hosted account row.
type User struct {
	ID          string
	Email       string
	FirebaseUID string
	CreatedAt   time.Time
}

// Session is a sign-in session row. Only hashes reach the database.
type Session struct {
	IDHash    string
	UserID    string
	CSRFHash  string
	ExpiresAt time.Time
	CreatedAt time.Time
}

// Client is a registered OAuth client with exact redirect URIs.
type Client struct {
	ID           string
	Name         string
	RedirectURIs []string
	CreatedAt    time.Time
}

// Grant is a single-use authorization code grant. Only the code hash is
// stored. FamilyID links the grant to the token family its exchange minted,
// so a replayed code can burn that family.
type Grant struct {
	CodeHash      string
	ClientID      string
	UserID        string
	RedirectURI   string
	CodeChallenge string
	FamilyID      string
	ExpiresAt     time.Time
	UsedAt        *time.Time
	CreatedAt     time.Time
}

// Token is an access or refresh token row. Only the hash is stored.
type Token struct {
	TokenHash  string
	Kind       string
	UserID     string
	ClientID   string
	FamilyID   string
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	ReplacedBy string
	CreatedAt  time.Time
}

// APIKey is a personal key row. Only the hash is stored.
type APIKey struct {
	KeyHash    string
	UserID     string
	Name       string
	CreatedAt  time.Time
	RevokedAt  *time.Time
	LastUsedAt *time.Time
}

// Budget is a per-user upstream call budget.
type Budget struct {
	UserID      string
	MinuteLimit int
	DayLimit    int
	UpdatedAt   time.Time
}

// Subscription is the cached Stripe subscription state for a user.
type Subscription struct {
	UserID           string
	SubscriptionID   string
	Status           string
	CurrentPeriodEnd *time.Time
	// Plan is "monthly" or "yearly".
	Plan string
	// CancelAt is when a subscription that was cancelled but still runs ends.
	CancelAt  *time.Time
	UpdatedAt time.Time
}

// Store is the hosted SQLite store. It owns the whole hosted schema.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open connects to the SQLite database at path (use ":memory:" for tests).
// The pool stays at one connection so in-memory databases are shared and
// foreign keys (including ON DELETE CASCADE) are enforced on it.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("hosted: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		// The admin command writes while the server runs: wait for the
		// other writer. First, so switching the journal mode waits too.
		`PRAGMA busy_timeout = 5000`,
		`PRAGMA journal_mode = WAL`,
		`PRAGMA foreign_keys = ON`,
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("hosted: pragma: %w", err)
		}
	}
	return &Store{db: db, now: time.Now}, nil
}

// Close releases the database.
func (s *Store) Close() error {
	return s.db.Close()
}
