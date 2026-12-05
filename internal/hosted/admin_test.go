package hosted

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// adminDB is a database file shared, as in production, by the running server
// and the admin command.
type adminDB struct {
	path    string
	srv     *Server
	billing *fakeBilling
}

func newAdminDB(t *testing.T) *adminDB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "routemate.db")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	billing := &fakeBilling{}
	return &adminDB{path: path, srv: New(store, Options{BaseURL: testOrigin}), billing: billing}
}

// admin runs one command against the database and returns its output.
func (d *adminDB) admin(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out strings.Builder
	err := RunAdmin(t.Context(), append([]string{"--db", d.path}, args...), &out, Options{BillingHook: d.billing})
	return out.String(), err
}

func (d *adminDB) must(t *testing.T, args ...string) string {
	t.Helper()
	out, err := d.admin(t, args...)
	if err != nil {
		t.Fatalf("admin %v: %v", args, err)
	}
	return out
}

func (d *adminDB) user(t *testing.T, email string) User {
	t.Helper()
	user, err := d.srv.store.CreateUser(t.Context(), email)
	if err != nil {
		t.Fatalf("create %s: %v", email, err)
	}
	return user
}

func (d *adminDB) access(t *testing.T, userID string) Access {
	t.Helper()
	access, err := d.srv.store.Access(t.Context(), userID)
	if err != nil {
		t.Fatalf("access: %v", err)
	}
	return access
}

func TestAdminCompSuspendDelete(t *testing.T) {
	d := newAdminDB(t)
	user := d.user(t, "sam@example.com")
	other := d.user(t, "kim@example.com")

	d.must(t, "comp", " Sam@Example.com ")
	if got := d.access(t, user.ID); !got.Comped || got.Suspended {
		t.Fatalf("after comp: %+v", got)
	}
	if got := d.access(t, other.ID); got.Comped {
		t.Fatal("comp reached another account")
	}
	d.must(t, "uncomp", user.Email)
	if got := d.access(t, user.ID); got.Comped {
		t.Fatal("still complimentary after uncomp")
	}

	key, err := d.srv.CreateKey(t.Context(), user.ID, "agent")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	server := probeServer(budgetedClient(d.srv))
	server.AddReceivingMiddleware(d.srv.ToolCalls())
	session := hostedSession(t, d.srv, server, key)

	d.must(t, "suspend", user.Email)
	if text, isError := probe(t, session, "victoria"); !isError || strings.Contains(text, "all clear") {
		t.Fatalf("suspended tools/call = error %v %q, want a refusal", isError, text)
	}
	d.must(t, "unsuspend", user.Email)
	if text, isError := probe(t, session, "victoria"); isError {
		t.Fatalf("unsuspended tools/call refused: %s", text)
	}

	d.must(t, "delete", user.Email)
	if _, err := d.srv.store.GetUser(t.Context(), user.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user survives delete: %v", err)
	}
	if got := tokenGuardStatus(t, d.srv, key); got != http.StatusUnauthorized {
		t.Fatalf("deleted user's key = %d, want 401", got)
	}
	if len(d.billing.cancelled) != 1 || d.billing.cancelled[0] != user.ID {
		t.Fatalf("subscription cancellations = %v, want the deleted user", d.billing.cancelled)
	}
	if _, err := d.srv.store.GetUser(t.Context(), other.ID); err != nil {
		t.Fatalf("delete reached another account: %v", err)
	}
}

// signUps tries every way a new account is made and reports each outcome.
func signUps(t *testing.T, srv *Server, email string) (byLink, byFirebase error) {
	t.Helper()
	token := "rm_el_" + newID()
	if err := srv.store.CreateEmailLink(t.Context(), EmailLink{
		TokenHash: hashSecret(token), Email: email, ExpiresAt: srv.clock().Add(time.Hour),
	}); err != nil {
		t.Fatalf("create link: %v", err)
	}
	user, byLink := srv.CompleteEmailLink(t.Context(), token)
	if byLink == nil {
		if err := srv.store.DeleteUser(t.Context(), user.ID); err != nil {
			t.Fatalf("reset: %v", err)
		}
	}
	user, byFirebase = srv.UpsertUserFromFirebase(t.Context(), "uid-"+email, email, true)
	if byFirebase == nil {
		if err := srv.store.DeleteUser(t.Context(), user.ID); err != nil {
			t.Fatalf("reset: %v", err)
		}
	}
	return byLink, byFirebase
}

func TestAdminCapAndAllowlist(t *testing.T) {
	d := newAdminDB(t)
	d.user(t, "first@example.com")

	steps := []struct {
		name  string
		admin []string
		open  bool
	}{
		{"no cap set", nil, true},
		{"cap reached", []string{"cap", "1"}, false},
		{"room under the cap", []string{"cap", "2"}, true},
		{"invite only", []string{"cap", "0"}, false},
		{"allowlisted address", []string{"allow", " New@Example.com"}, true},
		{"taken off the list", []string{"disallow", "new@example.com"}, false},
		{"cap removed", []string{"cap", "off"}, true},
	}
	for _, step := range steps {
		if step.admin != nil {
			d.must(t, step.admin...)
		}
		byLink, byFirebase := signUps(t, d.srv, "new@example.com")
		for path, err := range map[string]error{"email link": byLink, "firebase": byFirebase} {
			if step.open && err != nil {
				t.Errorf("%s: %s sign-up refused: %v", step.name, path, err)
			}
			if !step.open && !errors.Is(err, ErrSignUpClosed) {
				t.Errorf("%s: %s sign-up = %v, want closed", step.name, path, err)
			}
		}
		// Existing accounts keep signing in whatever the cap says.
		if _, err := d.srv.UpsertUserFromFirebase(t.Context(), "uid-first", "first@example.com", true); err != nil {
			t.Errorf("%s: existing account refused: %v", step.name, err)
		}
	}

	d.must(t, "cap", "7")
	d.must(t, "allow", "pal@example.com")
	if got := d.must(t, "cap"); !strings.Contains(got, "7") {
		t.Errorf("cap shows %q, want the cap", got)
	}
	if got := d.must(t, "allowlist"); !strings.Contains(got, "pal@example.com") || strings.Contains(got, "new@example.com") {
		t.Errorf("allowlist shows %q", got)
	}
}

// A closed sign-up is explained to the visitor, not reported as a bad link.
func TestClosedSignUpPage(t *testing.T) {
	h := newSignInHarness(t)
	if _, err := h.srv.store.db.ExecContext(t.Context(),
		`INSERT INTO settings (key, value) VALUES ('signup_cap', '0')`); err != nil {
		t.Fatalf("close sign-ups: %v", err)
	}
	b := newBrowser(h.srv)
	link := requestLink(t, h, b, "sam@example.com", "/apps")
	rec := b.post("/signin/email/finish", formFields(t, b.get(link).Body.String(), "/signin/email/finish"))
	if rec.Code != http.StatusForbidden || b.signedIn() {
		t.Fatalf("email finish = %d signed in %v, want 403 and signed out", rec.Code, b.signedIn())
	}
	checkPage(t, h.srv, rec, false)

	form := formFields(t, b.get("/signin").Body.String(), "/signin/token")
	form.Set("id_token", h.idToken(t, "uid-sam", "sam@example.com", true, h.now.Add(time.Hour)))
	if rec := b.post("/signin/token", form); rec.Code != http.StatusForbidden || b.signedIn() {
		t.Fatalf("token sign-in = %d signed in %v, want 403 and signed out", rec.Code, b.signedIn())
	}
}

func TestAdminRefusals(t *testing.T) {
	d := newAdminDB(t)
	d.user(t, "sam@example.com")
	for _, args := range [][]string{
		nil,
		{"promote", "sam@example.com"},
		{"comp"},
		{"comp", "nobody@example.com"},
		{"suspend", "nobody@example.com"},
		{"delete", "nobody@example.com"},
		{"delete", "sam@example.com", "extra"},
		{"cap", "-1"},
		{"cap", "many"},
		{"allow", "not-an-address"},
	} {
		if _, err := d.admin(t, args...); err == nil {
			t.Errorf("admin %v succeeded", args)
		}
	}

	// A mistyped path must not quietly make an empty database.
	missing := filepath.Join(t.TempDir(), "typo.db")
	var out strings.Builder
	if err := RunAdmin(t.Context(), []string{"--db", missing, "cap", "5"}, &out, Options{}); err == nil {
		t.Error("admin on a missing database succeeded")
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("admin created %s", missing)
	}
}

// The admin command writes while the server holds the database, so a write
// waits for the other one instead of failing.
func TestAdminWaitsForTheServersWrite(t *testing.T) {
	d := newAdminDB(t)
	d.user(t, "sam@example.com")
	tx, err := d.srv.store.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.ExecContext(t.Context(), `UPDATE users SET firebase_uid = 'busy'`); err != nil {
		t.Fatalf("server write: %v", err)
	}
	committed := make(chan error, 1)
	time.AfterFunc(200*time.Millisecond, func() { committed <- tx.Commit() })
	_, adminErr := d.admin(t, "comp", "sam@example.com")
	if err := <-committed; err != nil {
		t.Fatalf("commit: %v", err)
	}
	if adminErr != nil {
		t.Fatalf("admin during a server write: %v", adminErr)
	}
}
