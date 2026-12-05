package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// RailLines are the 20 rail line ids covered by one ranged status call.
// There is no by-mode ranged form, so the ids are named explicitly.
var RailLines = []string{
	"bakerloo", "central", "circle", "district", "dlr", "elizabeth",
	"hammersmith-city", "jubilee", "liberty", "lioness", "metropolitan",
	"mildmay", "northern", "piccadilly", "suffragette", "tram",
	"victoria", "waterloo-city", "weaver", "windrush",
}

// AffectedRoute is one disrupted section: the direction it applies to, the
// stops in it in backend order, and the names of the two bounding it.
type AffectedRoute struct {
	Direction string
	StopIDs   []string
	From      string
	To        string
	Entire    bool
}

// LineStatus is one parsed lineStatuses entry: the backend's own numbers
// and text plus the validity window and the affected sections.
type LineStatus struct {
	Line         string
	Mode         string
	Severity     int
	SeverityText string
	Reason       string
	Category     string
	Validity     []ref.Span
	Routes       []AffectedRoute
	Stops        []string
}

// FetchNow returns the current status with detail for the given line ids.
func FetchNow(ctx context.Context, client *tfl.Client, lineIDs []string) ([]LineStatus, error) {
	if len(lineIDs) == 0 {
		return nil, nil
	}
	return fetchStatus(ctx, client, "/Line/"+escapeIDs(lineIDs)+"/Status?detail=true")
}

// FetchWindow returns planned works over the trip span for the given line
// ids. The span always uses full timestamps: date-only ends land at
// midnight opening the end date, dropping works later that day.
func FetchWindow(ctx context.Context, client *tfl.Client, lineIDs []string, start, end time.Time) ([]LineStatus, error) {
	if len(lineIDs) == 0 {
		return nil, nil
	}
	loc := ref.London()
	s, e := start.In(loc), end.In(loc)
	from, to := s.Format("2006-01-02T15:04:05"), e.Format("2006-01-02T15:04:05")
	return fetchStatus(ctx, client, "/Line/"+escapeIDs(lineIDs)+"/Status/"+from+"/to/"+to+"?detail=true")
}

// FetchModeNow returns the current status with detail for every line of
// the given modes.
func FetchModeNow(ctx context.Context, client *tfl.Client, modes []string) ([]LineStatus, error) {
	if len(modes) == 0 {
		return nil, nil
	}
	return fetchStatus(ctx, client, "/Line/Mode/"+escapeIDs(modes)+"/Status?detail=true")
}

// escapeIDs escapes each id for one path segment; the comma joining the
// ids stays literal.
func escapeIDs(ids []string) string {
	escaped := make([]string, len(ids))
	for i, id := range ids {
		escaped[i] = url.PathEscape(id)
	}
	return strings.Join(escaped, ",")
}

func fetchStatus(ctx context.Context, client *tfl.Client, path string) ([]LineStatus, error) {
	resp, err := client.Get(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("issues: status: %w", err)
	}
	return parseLineStatus(resp.Body)
}

// linePayload mirrors the backend's line status shape; only the fields the
// joins read are kept.
type linePayload struct {
	ID           string `json:"id"`
	Mode         string `json:"modeName"`
	LineStatuses []struct {
		StatusSeverity            int    `json:"statusSeverity"`
		StatusSeverityDescription string `json:"statusSeverityDescription"`
		Reason                    string `json:"reason"`
		Disruption                *struct {
			Category       string `json:"category"`
			AffectedRoutes []struct {
				Direction                       string `json:"direction"`
				IsEntireRouteSection            bool   `json:"isEntireRouteSection"`
				RouteSectionNaptanEntrySequence []struct {
					StopPoint struct {
						NaptanID string `json:"naptanId"`
						Name     string `json:"commonName"`
					} `json:"stopPoint"`
				} `json:"routeSectionNaptanEntrySequence"`
			} `json:"affectedRoutes"`
			AffectedStops []struct {
				NaptanID string `json:"naptanId"`
			} `json:"affectedStops"`
		} `json:"disruption"`
		ValidityPeriods []struct {
			FromDate string `json:"fromDate"`
			ToDate   string `json:"toDate"`
		} `json:"validityPeriods"`
	} `json:"lineStatuses"`
}

func parseLineStatus(body []byte) ([]LineStatus, error) {
	var lines []linePayload
	if err := json.Unmarshal(body, &lines); err != nil {
		return nil, fmt.Errorf("issues: status: %w", err)
	}
	var out []LineStatus
	for _, line := range lines {
		for _, entry := range line.LineStatuses {
			status := LineStatus{
				Line:         line.ID,
				Mode:         line.Mode,
				Severity:     entry.StatusSeverity,
				SeverityText: entry.StatusSeverityDescription,
				Reason:       entry.Reason,
			}
			for _, period := range entry.ValidityPeriods {
				span, err := ref.ParseSpan(period.FromDate, period.ToDate)
				if err != nil {
					continue
				}
				status.Validity = append(status.Validity, span)
			}
			if len(entry.ValidityPeriods) > 0 && len(status.Validity) == 0 {
				// The window is unknown, not everywhere: an entry with
				// only unparseable periods must not join as always-on.
				continue
			}
			if entry.Disruption != nil {
				status.Category = entry.Disruption.Category
				for _, route := range entry.Disruption.AffectedRoutes {
					affected := AffectedRoute{Direction: route.Direction, Entire: route.IsEntireRouteSection}
					if sequence := route.RouteSectionNaptanEntrySequence; len(sequence) > 0 {
						affected.From = sequence[0].StopPoint.Name
						affected.To = sequence[len(sequence)-1].StopPoint.Name
					}
					for _, stop := range route.RouteSectionNaptanEntrySequence {
						if id := stop.StopPoint.NaptanID; id != "" {
							affected.StopIDs = append(affected.StopIDs, id)
						}
					}
					status.Routes = append(status.Routes, affected)
				}
				for _, stop := range entry.Disruption.AffectedStops {
					if id := stop.NaptanID; id != "" {
						status.Stops = append(status.Stops, id)
					}
				}
			}
			out = append(out, status)
		}
	}
	return out, nil
}
