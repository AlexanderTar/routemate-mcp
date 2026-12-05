package hosted

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	htmltmpl "html/template"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	texttmpl "text/template"
	"time"

	jsonv2 "encoding/json/v2"
)

//go:embed templates/email/signin.html templates/email/signin.txt
var emailFiles embed.FS

const logoContentID = "routemate-logo"

const logoDarkContentID = "routemate-logo-on-dark"

// logoStandardPNG is the small retina PNG embedded as an inline attachment,
// so the mail needs no remote image: the site domain may not serve it yet,
// and many clients block remote images until the reader allows them.
//
//go:embed static/img/routemate-logo-standard.png
var logoStandardPNG []byte

// logoDarkPNG is the on-dark variant, swapped in where the client honours
// the dark colour scheme.
//
//go:embed static/img/routemate-logo-on-dark.png
var logoDarkPNG []byte

// EmailLinkLifetime bounds how long a sign-in link stays usable.
const EmailLinkLifetime = time.Hour

var (
	errInvalidEmail = errors.New("hosted: email link: invalid email")
	errInvalidLink  = errors.New("hosted: email link: invalid link")
)

// EmailLink is a single-use sign-in link row. Only the token hash reaches
// the database.
type EmailLink struct {
	TokenHash string
	Email     string
	ExpiresAt time.Time
	UsedAt    *time.Time
	CreatedAt time.Time
}

// EmailSender delivers a sign-in link to an inbox.
type EmailSender interface {
	SendSignInLink(ctx context.Context, email, link string) error
}

// ResendSender delivers sign-in links through the Resend API.
type ResendSender struct {
	APIKey string
	From   string
	Client *http.Client
	// Name is the product name in the subject and body; empty means RouteMate.
	Name string
	// BaseURL is the public origin for the logo and footer links; empty
	// means the site default.
	BaseURL string
}

// siteName is the product name the mail states.
func (s *ResendSender) siteName() string {
	return cmp.Or(strings.TrimSpace(s.Name), defaultName)
}

// siteBase is the public origin the mail links to.
func (s *ResendSender) siteBase() string {
	if base := strings.TrimSuffix(strings.TrimSpace(s.BaseURL), "/"); base != "" {
		return base
	}
	return defaultBaseURL
}

// signInSubject names the product, so the mail is findable in an inbox.
func (s *ResendSender) signInSubject() string {
	return "Your " + s.siteName() + " sign-in link"
}

// fromHeader is the configured sender with a display name. Mail apps show
// the name part, so a bare address gains the product name.
func (s *ResendSender) fromHeader() string {
	addr, err := mail.ParseAddress(strings.TrimSpace(s.From))
	if err != nil || addr.Address == "" {
		return s.From
	}
	if addr.Name != "" {
		return s.From
	}
	return s.siteName() + " <" + addr.Address + ">"
}

// emailExpiryText says how long a link lasts, from the actual constant.
func emailExpiryText() string {
	lifetime := EmailLinkLifetime
	if lifetime%time.Hour == 0 {
		hours := int(lifetime / time.Hour)
		if hours == 1 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", hours)
	}
	minutes := int(lifetime / time.Minute)
	if minutes <= 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", minutes)
}

// signInEmailData is what both mail parts render.
type signInEmailData struct {
	Name, BaseURL, LogoCID, LogoDarkCID, Link, Expiry, Subject, CompanyLine string
	// CompanyLineHTML is companyLine for the HTML part, with the street
	// address in a nowrap span. The text part uses CompanyLine.
	CompanyLineHTML htmltmpl.HTML
}

var (
	signInHTML = htmltmpl.Must(htmltmpl.ParseFS(emailFiles, "templates/email/signin.html"))
	signInText = texttmpl.Must(texttmpl.ParseFS(emailFiles, "templates/email/signin.txt"))
)

// buildSignInEmail renders the subject and both parts for link. The HTML
// template escapes the link; the text part carries it verbatim.
func (s *ResendSender) buildSignInEmail(link string) (subject, htmlBody, textBody string, err error) {
	data := signInEmailData{
		Name:            s.siteName(),
		BaseURL:         s.siteBase(),
		LogoCID:         logoContentID,
		LogoDarkCID:     logoDarkContentID,
		Link:            link,
		Expiry:          emailExpiryText(),
		CompanyLine:     companyLine,
		CompanyLineHTML: htmltmpl.HTML(companyLineHTML()),
	}
	data.Subject = s.signInSubject()
	var htmlBuf bytes.Buffer
	if err := signInHTML.Execute(&htmlBuf, data); err != nil {
		return "", "", "", fmt.Errorf("hosted: resend: %w", err)
	}
	var textBuf bytes.Buffer
	if err := signInText.Execute(&textBuf, data); err != nil {
		return "", "", "", fmt.Errorf("hosted: resend: %w", err)
	}
	return data.Subject, htmlBuf.String(), textBuf.String(), nil
}

// client returns the configured HTTP client or a bounded default: a hung
// Resend call must never block a sign-in request forever.
func (s *ResendSender) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 10 * time.Second}
}

// SendSignInLink posts one transactional email carrying the sign-in link.
// The link travels in the message body, never in logs.
func (s *ResendSender) SendSignInLink(ctx context.Context, email, link string) error {
	subject, htmlBody, textBody, err := s.buildSignInEmail(link)
	if err != nil {
		return err
	}
	body, err := jsonv2.Marshal(map[string]any{
		"from":    s.fromHeader(),
		"to":      email,
		"subject": subject,
		"html":    htmlBody,
		"text":    textBody,
		"attachments": []map[string]string{{
			"filename":     "routemate-logo.png",
			"content":      base64.StdEncoding.EncodeToString(logoStandardPNG),
			"content_id":   logoContentID,
			"content_type": "image/png",
		}, {
			"filename":     "routemate-logo-on-dark.png",
			"content":      base64.StdEncoding.EncodeToString(logoDarkPNG),
			"content_id":   logoDarkContentID,
			"content_type": "image/png",
		}},
	})
	if err != nil {
		return fmt.Errorf("hosted: resend: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("hosted: resend: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+s.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client().Do(req)
	if err != nil {
		return fmt.Errorf("hosted: resend: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("hosted: resend: status %d", resp.StatusCode)
	}
	return nil
}

// RequestEmailLink mints a single-use sign-in link, stores only its hash,
// and sends it through the configured sender.
func (s *Server) RequestEmailLink(ctx context.Context, email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	// Exactly one bare address: no display name, no list.
	if !validEmail(email) {
		return "", errInvalidEmail
	}
	if s.emailSender == nil {
		return "", fmt.Errorf("hosted: email link: sender not configured")
	}
	token, err := randomSecret("rm_el_")
	if err != nil {
		return "", err
	}
	now := s.clock().UTC()
	link := EmailLink{
		TokenHash: hashSecret(token),
		Email:     email,
		ExpiresAt: now.Add(EmailLinkLifetime),
		CreatedAt: now,
	}
	if err := s.store.CreateEmailLink(ctx, link); err != nil {
		return "", err
	}
	dest := s.issuer() + "/signin/email/complete?token=" + token
	if err := s.emailSender.SendSignInLink(ctx, email, dest); err != nil {
		// The sender's error carries the delivery status, never the
		// address, so it is safe to log. It goes as a string: the
		// redacting logger drops non-scalar values outright. The row
		// goes too: its mail never went out, so the address must be
		// able to retry without waiting out the cooldown.
		slog.Error("email send failed", "error", err.Error())
		_ = s.store.DeleteEmailLink(ctx, hashSecret(token))
		return "", fmt.Errorf("hosted: email link: %w", err)
	}
	return dest, nil
}

// openEmailLink returns a link that can still be redeemed: known, unused and
// unexpired. It changes nothing.
func (s *Server) openEmailLink(ctx context.Context, token string) (EmailLink, error) {
	link, err := s.store.GetEmailLink(ctx, hashSecret(strings.TrimSpace(token)))
	if err != nil || link.UsedAt != nil || s.clock().UTC().After(link.ExpiresAt) {
		return EmailLink{}, errInvalidLink
	}
	return link, nil
}

// CompleteEmailLink redeems a sign-in link exactly once and returns the
// users row for its email, creating the row on first sign-in.
func (s *Server) CompleteEmailLink(ctx context.Context, token string) (User, error) {
	link, err := s.openEmailLink(ctx, token)
	if err != nil {
		return User{}, err
	}
	if err := s.store.ConsumeEmailLink(ctx, link.TokenHash); err != nil {
		return User{}, errInvalidLink
	}
	if u, err := s.store.GetUserByEmail(ctx, link.Email); err == nil {
		return u, nil
	} else if !errors.Is(err, ErrNotFound) {
		return User{}, err
	}
	return s.store.CreateUser(ctx, link.Email)
}

// CreateEmailLink stores an email sign-in link by token hash.
func (s *Store) CreateEmailLink(ctx context.Context, link EmailLink) error {
	if link.CreatedAt.IsZero() {
		link.CreatedAt = s.now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO email_links (token_hash, email, expires_at, used_at, created_at)
		 VALUES (?, ?, ?, NULL, ?)`,
		link.TokenHash, link.Email,
		link.ExpiresAt.UTC().Format(time.RFC3339Nano),
		link.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("hosted: create email link: %w", err)
	}
	return nil
}

// GetEmailLink returns the email link row for a token hash.
func (s *Store) GetEmailLink(ctx context.Context, tokenHash string) (EmailLink, error) {
	var link EmailLink
	var expires, created string
	var used sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT token_hash, email, expires_at, used_at, created_at FROM email_links WHERE token_hash = ?`,
		tokenHash).Scan(&link.TokenHash, &link.Email, &expires, &used, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return EmailLink{}, ErrNotFound
	}
	if err != nil {
		return EmailLink{}, fmt.Errorf("hosted: get email link: %w", err)
	}
	link.ExpiresAt = parseTime(expires)
	link.UsedAt = scanNullTime(used)
	link.CreatedAt = parseTime(created)
	return link, nil
}

// ConsumeEmailLink marks a link used, atomically: only the first
// redemption wins, so a raced or replayed link fails.
func (s *Store) ConsumeEmailLink(ctx context.Context, tokenHash string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE email_links SET used_at = ? WHERE token_hash = ? AND used_at IS NULL`,
		s.now().UTC().Format(time.RFC3339Nano), tokenHash)
	if err != nil {
		return fmt.Errorf("hosted: use email link: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("hosted: use email link: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// validEmail reports whether email is a bare address with a dotted domain,
// with no display name. The sign-in page says so, and the mail would go
// nowhere useful without one.
func validEmail(email string) bool {
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return false
	}
	_, domain, ok := strings.Cut(addr.Address, "@")
	return ok && strings.Contains(domain, ".")
}
