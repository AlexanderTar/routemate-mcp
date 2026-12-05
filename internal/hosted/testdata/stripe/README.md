# Stripe fixtures

Recorded on 2026-12-03 from a Stripe sandbox (test mode, API version
`2026-11-18.endive`) with a throwaway customer, since deleted. Account ids,
links, and client
secrets are redacted or replaced with placeholders.

- `subscription_*.json` and the `event_subscription_*.json` and
  `event_invoice_paid.json` events are as Stripe sent them.
- `checkout_session_open.json` is a real session that was then expired.
- `checkout_session_complete.json`, `event_checkout_completed.json` and
  `event_invoice_payment_failed.json` are derived from the recordings: no one
  paid in a browser.
