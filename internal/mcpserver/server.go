// Package mcpserver exposes the journey planner as read-only MCP tools,
// ready-made prompts, and completions for their arguments.
package mcpserver

import (
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/issues"
	"github.com/AlexanderTar/routemate-mcp/internal/plan"
	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// attribution is the open data credit every tool response carries, and
// nationalRailCredit is added when a response includes National Rail legs.
const (
	attribution        = "Powered by TfL Open Data. Contains OS data © Crown copyright and database rights 2016 and Geomni UK Map data © and database rights [2019]."
	nationalRailCredit = " National Rail data from National Rail Enquiries."
)

// locationForms is what a location can be, said the same way wherever a
// description mentions one.
const locationForms = "a postcode, place or station name, street address, venue or business name, or lat,lon coordinates"

// instructions is what a client reads about the server as a whole.
const instructions = "London journey planning with every known issue on each leg. " +
	"To let you re-check a route, the lines, stations, stops, and times of a planned journey are kept in server memory for up to 2 hours. " +
	"A start or end at a station or stop is kept as that stop, while a home address, postcode, or coordinates are not. " +
	"They are never written to disk or logs and are lost when the server restarts. " +
	"Pass the traveller's standing preferences on every plan_journey call. " +
	"plan_journey options span time, changes and cost: fastest, fewest changes and cheapest are labelled. " +
	"A location can be " + locationForms + "; prefer lat,lon when you have it. " + attribution +
	" Not affiliated with or endorsed by Transport for London."

// Config is what the tools run on.
type Config struct {
	Client   *tfl.Client
	TokenKey []byte
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// website and icons are how a client may show the server and its tools.
// Icons and websiteUrl arrived in protocol 2025-11-25; older clients skip
// fields they do not know.
const website = "https://routemate.city"

var icons = []mcp.Icon{
	{Source: website + "/static/img/icon-512.png", MIMEType: "image/png", Sizes: []string{"512x512"}},
	{Source: website + "/favicon.svg", MIMEType: "image/svg+xml", Sizes: []string{"any"}},
}

// ToolNames lists every tool New registers. The hosted MCP log line checks
// tool names against it, so an attacker-chosen tools/call name can never
// reach the log; keep it beside AddTool.
func ToolNames() []string {
	return []string{
		"find_places",
		"plan_journey",
		"check_route",
		"get_departures",
		"get_line_status",
		"get_station_access",
	}
}

// New returns the MCP server with its tools.
func New(cfg Config) *mcp.Server {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	// The tool and prompt lists are static, so the server advertises no
	// listChanged for either: a non-nil Tools or Prompts capability overrides the SDK's inferred
	// {listChanged:true}, which would invite clients to hold a
	// subscriptions/listen stream open for the whole session. Logging stays
	// unadvertised too: the feature is deprecated (SEP-2577), the server
	// never sends log messages, and naming it trips staticcheck SA1019.
	t := &tools{
		cfg:      cfg,
		stations: ref.NewStationLoader(cfg.Client, clock(cfg.Now)),
		crowd:    issues.NewCrowdCache(cfg.Client, clock(cfg.Now)),
		tokens:   plan.NewTokenStore(cfg.TokenKey),
	}
	server := mcp.NewServer(
		&mcp.Implementation{Name: "routemate", Title: "RouteMate", Version: "1.1.0", WebsiteURL: website, Icons: icons},
		&mcp.ServerOptions{Instructions: instructions,
			CompletionHandler: t.complete,
			Capabilities: &mcp.ServerCapabilities{
				Completions: &mcp.CompletionCapabilities{},
				Tools:       &mcp.ToolCapabilities{},
				Prompts:     &mcp.PromptCapabilities{},
			}},
	)
	mcp.AddTool(server, readOnly("find_places", "Find places",
		"Find a London location, given as "+locationForms+", to get the id other tools take. "+
			"Not needed before plan_journey, which takes any of these itself. "+
			`For hire bike docks give the place as query and types ["bike_dock"]: bikes, e-bikes and empty docks now.`),
		t.findPlaces)
	mcp.AddTool(server, readOnly("plan_journey", "Plan a journey",
		"Route options between two London places with every known issue on each leg, now or for a later time. "+
			"from, to, and via each take "+locationForms+", directly. "+
			"Options span time, changes and cost: fastest, fewest changes and cheapest are labelled; "+
			"ask preferences optimise cheapest or fewest_changes when the traveller wants those. "+
			"Each leg already carries its closures, delays, diversions in that direction, lift faults, road works and crowding, "+
			"so there is no need to check its lines or stations separately; a leg with no issues has none known, "+
			"unless it is status_unknown or unavailable_feeds names a feed that could not be read. "+
			"Read an issue's text: it may apply only at some hours or stops. "+
			"Times are ISO 8601; without an offset they are London time. Give arrive_by for a calendar event (its start minus your buffer). "+
			"Send only places and times, never event titles, attendees or notes."),
		t.planJourney)
	mcp.AddTool(server, readOnly("check_route", "Check a planned route",
		"Re-check a planned route shortly before leaving: pass the option's route_token copied exactly "+
			"(a short id, kept for up to 2 hours and lost on restart), "+
			"or legs (mode, line, from, to, start) if you do not have it. Read the issue texts, not only the status. "+
			"A leg's from and to take station or stop ids or station names: find_places gets one from "+locationForms+"."),
		t.checkRoute)
	mcp.AddTool(server, readOnly("get_departures", "Live departures",
		"Next live departures at a London stop or station, soonest first. Pass its id: find_places gets it from "+
			locationForms+". "+
			"Narrow with line (a line id such as northern or 133) or towards (part of a destination)."),
		t.getDepartures)
	mcp.AddTool(server, readOnly("get_line_status", "Line and network status",
		"Status of London lines with our severity, now or for later dates (published works), plus network-wide notices such as strikes. "+
			"affected gives only the two ends of a section: every station between them is affected too, so to know whether "+
			"one trip is hit, call plan_journey for it. A line under status_unknown_lines is not known to be running well."),
		t.getLineStatus)
	mcp.AddTool(server, readOnly("get_station_access", "Station step-free access",
		"Step-free access at one station as it stands now: level by line, lifts out, closures and notices, "+
			"where to board for level access, and how crowded it is. Pass a station id from find_places; "+
			"a platform id from an issue leads to its station. "+
			"For a step-free journey, give plan_journey the accessibility preference instead."),
		t.getStationAccess)
	addPrompts(server)
	return server
}

// readOnly describes a tool that only reads from the outside world: it
// changes nothing there, so repeating a call is safe. (plan_journey keeps
// the routes it planned in memory for check_route, and nothing else.)
func readOnly(name, title, description string) *mcp.Tool {
	return &mcp.Tool{
		Name:        name,
		Title:       title,
		Description: description,
		Icons:       icons,
		Annotations: &mcp.ToolAnnotations{
			Title:           title,
			ReadOnlyHint:    true,
			DestructiveHint: new(false),
			IdempotentHint:  true,
			OpenWorldHint:   new(true),
		},
	}
}

// Handler serves server over stateless streamable HTTP.
func Handler(server *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true},
	)
}

// tools holds the handlers' shared state.
type tools struct {
	cfg      Config
	stations *ref.Loader
	crowd    *issues.CrowdCache
	tokens   *plan.TokenStore
}
