package tfl

import "github.com/AlexanderTar/routemate-mcp/internal/scrub"

// ScrubAppKey replaces every app_key value in data with REDACTED, keeping
// the surrounding quoting and separators intact. The pattern lives in the
// shared scrub package so the logger redacts the same echo shapes.
func ScrubAppKey(data []byte) []byte {
	return scrub.AppKeyValue.ReplaceAll(data, []byte(`${1}${2}REDACTED`))
}
