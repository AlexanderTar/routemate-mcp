package hosted

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// Email send caps. A sign-in link is one mail a user asked for, so the
// caps sit well above real use and only bite on loops: one address waits
// a minute between sends, one client sends a few, and the whole service
// sends a bounded burst per minute.
const (
	emailResendCooldown  = time.Minute
	emailPerIPPerMinute  = 10
	emailGlobalPerMinute = 30
)

// clientIP returns the client address behind proxies: the address the
// edge proxy reports. Railway's public edge overwrites X-Real-IP and
// X-Forwarded-For on every public request, replacing caller-supplied
// copies, so on edge traffic X-Real-IP is the client address and no
// forged copy survives (Railway Central Station networking answers;
// the specs note these details can change). The first X-Forwarded-For
// entry must still not be trusted on its own: a loop sending a different
// fake first entry each time would get a fresh per-client bucket. Prefer
// X-Real-IP, else the last X-Forwarded-For hop — proxies append after
// what they receive, so it is the entry the client controls least —
// else the connection's remote address without its port.
func clientIP(r *http.Request) string {
	if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
		return real
	}
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		parts := strings.Split(fwd, ",")
		if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
			return last
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// emailSendLimited reports whether a sign-in mail to email from ip must be
// refused. It prunes expired link rows first, then checks the per-address
// cooldown against email_links.created_at, the global per-minute count,
// and the per-client per-minute count. It records nothing: the handler
// calls noteEmailSend only after the mail goes out, so a bad address or
// a failed send never uses up the client's budget. A refusal records
// nothing either, so the handler can answer the same page as a send.
// The check and the later insert are not atomic: concurrent requests can
// each pass just under a cap and then all send. The caps sit far above
// real use and only bite on loops, so that overshoot is acceptable; a
// strict cap would need the count and the insert in one transaction.
func (s *Server) emailSendLimited(ctx context.Context, email, ip string) (bool, error) {
	now := s.clock().UTC()
	if err := s.store.PruneEmailLinks(ctx, now); err != nil {
		return false, err
	}
	if at, ok, err := s.store.LatestEmailLinkAt(ctx, email); err != nil {
		return false, err
	} else if ok && now.Sub(at) < emailResendCooldown {
		return true, nil
	}
	if n, err := s.store.RecentEmailLinkCount(ctx, now.Add(-time.Minute)); err != nil {
		return false, err
	} else if n >= emailGlobalPerMinute {
		return true, nil
	}
	s.emailMu.Lock()
	defer s.emailMu.Unlock()
	for key, hits := range s.emailIPHists {
		kept := hits[:0]
		for _, at := range hits {
			if now.Sub(at) < time.Minute {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(s.emailIPHists, key)
		} else {
			s.emailIPHists[key] = kept
		}
	}
	return len(s.emailIPHists[ip]) >= emailPerIPPerMinute, nil
}

// noteEmailSend records a mail that went out, charging the per-client
// cap. Call it only after a successful send.
func (s *Server) noteEmailSend(ip string) {
	now := s.clock().UTC()
	s.emailMu.Lock()
	defer s.emailMu.Unlock()
	if s.emailIPHists == nil {
		s.emailIPHists = map[string][]time.Time{}
	}
	s.emailIPHists[ip] = append(s.emailIPHists[ip], now)
}

// LatestEmailLinkAt returns when the newest link for email was minted.
func (s *Store) LatestEmailLinkAt(ctx context.Context, email string) (time.Time, bool, error) {
	var created string
	err := s.db.QueryRowContext(ctx,
		`SELECT created_at FROM email_links WHERE email = ? ORDER BY created_at DESC LIMIT 1`,
		email).Scan(&created)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("hosted: latest email link: %w", err)
	}
	return parseTime(created), true, nil
}

// RecentEmailLinkCount counts links minted after since.
func (s *Store) RecentEmailLinkCount(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM email_links WHERE created_at > ?`,
		since.UTC().Format(time.RFC3339Nano)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("hosted: recent email links: %w", err)
	}
	return n, nil
}

// PruneEmailLinks deletes expired link rows: they can never be redeemed,
// so keeping them only grows the table.
func (s *Store) PruneEmailLinks(ctx context.Context, before time.Time) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM email_links WHERE expires_at <= ?`,
		before.UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("hosted: prune email links: %w", err)
	}
	return nil
}

// DeleteEmailLink drops one link row, used when its mail never went out:
// the address must be able to retry without waiting out the cooldown.
func (s *Store) DeleteEmailLink(ctx context.Context, tokenHash string) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM email_links WHERE token_hash = ?`, tokenHash); err != nil {
		return fmt.Errorf("hosted: delete email link: %w", err)
	}
	return nil
}
