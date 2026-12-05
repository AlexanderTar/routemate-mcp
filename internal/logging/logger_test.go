package logging

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

// keyValuer carries a key-shaped value through the LogValuer path.
type keyValuer struct{ key string }

func (k keyValuer) LogValue() slog.Value { return slog.StringValue("app_key=" + k.key) }

// The logger must never emit places, coordinates, tokens or keys, whether
// they arrive in the message or in fields.
func TestLoggerDropsSensitiveValues(t *testing.T) {
	cases := []struct {
		name   string
		msg    string
		fields []any
		leaked []string
	}{
		{
			name:   "place in field",
			msg:    "resolving stop",
			fields: []any{slog.String("station", "King's Cross St Pancras")},
			leaked: []string{"King's Cross"},
		},
		{
			name:   "coordinates in message",
			msg:    "near 51.5308,-0.1224",
			fields: nil,
			leaked: []string{"51.5308", "-0.1224"},
		},
		{
			name:   "coordinate fields",
			msg:    "resolved",
			fields: []any{slog.Float64("lat", 51.5308), slog.Float64("lon", -0.1224)},
			leaked: []string{"51.5308", "-0.1224"},
		},
		{
			name:   "bearer token in message",
			msg:    "auth Bearer tok-abc-123",
			fields: nil,
			leaked: []string{"tok-abc-123"},
		},
		{
			name:   "key value in message",
			msg:    "backend said app_key=live-secret-1",
			fields: nil,
			leaked: []string{"live-secret-1"},
		},
		{
			name:   "key in field",
			msg:    "calling backend",
			fields: []any{slog.String("app_key", "live-secret-2")},
			leaked: []string{"live-secret-2"},
		},
		{
			name:   "url-encoded key in message",
			msg:    "redirect ?app_key%3Dlive-secret-4&x=1",
			fields: nil,
			leaked: []string{"live-secret-4"},
		},
		{
			name:   "escaped json key in message",
			msg:    `{\"app_key\":\"live-secret-5\"}`,
			fields: nil,
			leaked: []string{"live-secret-5"},
		},
		{
			name:   "key through logvaluer",
			msg:    "calling backend",
			fields: []any{slog.Any("detail", keyValuer{"live-secret-3"})},
			leaked: []string{"live-secret-3"},
		},
		{
			// Places cannot be detected in free text, so a compound
			// value that may hold them is rejected outright.
			name:   "struct with places rejected",
			msg:    "resolving route",
			fields: []any{slog.Any("route", struct{ From, To string }{"Kings Cross", "Waterloo"})},
			leaked: []string{"Kings Cross", "Waterloo"},
		},
		{
			name:   "error with place rejected",
			msg:    "resolving route",
			fields: []any{slog.Any("err", errors.New("no route from Kings Cross"))},
			leaked: []string{"Kings Cross"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			log := New(&buf)
			log.Info(tc.msg, tc.fields...)
			out := buf.String()
			for _, leak := range tc.leaked {
				if strings.Contains(out, leak) {
					t.Errorf("log output leaks %q: %q", leak, out)
				}
			}
		})
	}
}

// Ordinary operational fields still come through.
func TestLoggerKeepsOrdinaryFields(t *testing.T) {
	var buf bytes.Buffer
	log := New(&buf)
	log.Info("backend call", slog.String("endpoint", "status"), slog.Int("attempt", 2))
	out := buf.String()
	for _, want := range []string{"backend call", "status", "2"} {
		if !strings.Contains(out, want) {
			t.Errorf("log output = %q, want it to contain %q", out, want)
		}
	}
}
