// Package scrub holds the one backend-key pattern every redaction uses:
// the client scrubbing response bodies and the logger scrubbing messages
// and fields. Echo shapes grow over time (query pairs, JSON members,
// header dumps, escaped and URL-encoded forms), and a second copy of the
// pattern would miss the next one.
package scrub

import "regexp"

// AppKeyValue matches a backend key value in any common echo shape: a query
// pair (app_key=...), a JSON member ("app_key":"..."), a header dump
// (app_key: ...), a backslash-escaped JSON member
// ({{\"app_key\":\"...\"}}), or a URL-encoded separator (app_key%3D...,
// app_key%3A...). The value capture excludes REDACTED only by replacement:
// scrubbing text that already holds the placeholder is a no-op.
var AppKeyValue = regexp.MustCompile(`(?i)(app_key)(\\?"?\s*(?:=|:|%3D|%3A)\s*\\?"?)([^"'\\\s&,}]+)`)
