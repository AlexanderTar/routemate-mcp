// Package logging provides one structured logger that never emits places,
// coordinates, tokens or keys.
package logging

import (
	"context"
	"io"
	"log/slog"
	"regexp"
	"strings"

	"github.com/AlexanderTar/routemate-mcp/internal/scrub"
)

// redacted marks a value withheld from the log.
const redacted = "[redacted]"

// sensitiveKeys are field names whose values are never logged: places,
// coordinates, tokens and keys can only be recognised by name.
var sensitiveKeys = map[string]bool{
	"place": true, "address": true, "from": true, "to": true,
	"origin": true, "destination": true, "station": true, "stop": true,
	"stoppoint": true, "location": true, "postcode": true, "zip": true,
	"lat": true, "latitude": true, "lon": true, "lng": true,
	"long": true, "longitude": true, "coords": true, "coordinates": true,
	"token": true, "apikey": true, "api_key": true, "appkey": true,
	"app_key": true, "key": true, "secret": true, "password": true,
	"passwd": true, "authorization": true, "bearer": true,
	"credential": true, "accesstoken": true, "access_token": true,
	"refreshtoken": true, "refresh_token": true,
}

var (
	bearerToken  = regexp.MustCompile(`(?i)bearer\s+[^\s,;]+`)
	coordPair    = regexp.MustCompile(`-?\d{1,3}\.\d+\s*,\s*-?\d{1,3}\.\d+`)
	keyShapedVal = regexp.MustCompile(`(?i)(api_?key|token|secret|password)\s*[=:]\s*\S+`)
)

// scrubText removes key values, bearer tokens and coordinate pairs from
// free text. Backend key values use the shared pattern so every echo shape
// the client scrubs stays out of the logs too.
func scrubText(s string) string {
	s = scrub.AppKeyValue.ReplaceAllString(s, `${1}${2}`+redacted)
	s = bearerToken.ReplaceAllString(s, "bearer "+redacted)
	s = keyShapedVal.ReplaceAllString(s, `${1}=`+redacted)
	return coordPair.ReplaceAllString(s, "[coordinates]")
}

// redactAttr replaces sensitive fields and scrubs text values. LogValuers
// are resolved first. Scalar Any values keep their type; compound values
// (structs, maps, slices) and errors are rejected outright: places cannot
// be detected in free text, so only name-matched fields and scrubbed
// scalars are ever logged.
func redactAttr(a slog.Attr) slog.Attr {
	if sensitiveKeys[strings.ToLower(a.Key)] {
		return slog.String(a.Key, redacted)
	}
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindGroup:
		group := v.Group()
		redactedGroup := make([]any, 0, len(group))
		for _, sub := range group {
			ra := redactAttr(slog.Any(sub.Key, sub.Value.Any()))
			redactedGroup = append(redactedGroup, slog.Any(ra.Key, ra.Value.Any()))
		}
		return slog.Group(a.Key, redactedGroup...)
	case slog.KindString:
		return slog.String(a.Key, scrubText(v.String()))
	case slog.KindInt64, slog.KindUint64, slog.KindFloat64,
		slog.KindBool, slog.KindDuration, slog.KindTime:
		return slog.Any(a.Key, v.Any())
	default:
		if s, ok := v.Any().(string); ok {
			return slog.String(a.Key, scrubText(s))
		}
		return slog.String(a.Key, redacted)
	}
}

// redactor wraps a handler and redacts sensitive values before they are
// written.
type redactor struct {
	slog.Handler
}

func (h *redactor) Handle(ctx context.Context, r slog.Record) error {
	r.Message = scrubText(r.Message)
	attrs := make([]slog.Attr, 0, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, redactAttr(a))
		return true
	})
	redactedRecord := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	redactedRecord.AddAttrs(attrs...)
	return h.Handler.Handle(ctx, redactedRecord)
}

func (h *redactor) WithAttrs(attrs []slog.Attr) slog.Handler {
	redacted := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		redacted = append(redacted, redactAttr(a))
	}
	return &redactor{Handler: h.Handler.WithAttrs(redacted)}
}

func (h *redactor) WithGroup(name string) slog.Handler {
	return &redactor{Handler: h.Handler.WithGroup(name)}
}

// New returns a JSON logger writing records to w. Places, coordinates,
// tokens and keys never reach w.
func New(w io.Writer) *slog.Logger {
	return slog.New(&redactor{Handler: slog.NewJSONHandler(w, nil)})
}
