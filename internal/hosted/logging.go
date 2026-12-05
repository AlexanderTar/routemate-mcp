package hosted

import (
	"io"
	"log/slog"

	"github.com/AlexanderTar/routemate-mcp/internal/logging"
)

// SetupLogging returns the hosted logger writing to w and installs it as
// the slog default, so every handler logs JSON with scrubbing. runHosted
// calls it at startup; tests call it to capture handler logs.
func SetupLogging(w io.Writer) *slog.Logger {
	logger := logging.New(w)
	slog.SetDefault(logger)
	return logger
}
