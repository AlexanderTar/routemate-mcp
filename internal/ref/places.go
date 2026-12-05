package ref

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	json "encoding/json/v2"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// postcodeMaxDriftM prefers the postcode point when the address match lies
// further than this from it: the planner has silently resolved to the wrong
// place (a Shard query planning to Redbridge, in the spec).
const postcodeMaxDriftM = 400

// Place is one resolved place: a station, stop, postcode point, address or
// coordinate. ICS is a station's numeric code, which the journey planner
// accepts where it does not accept a hub id. Borough is the area label,
// set only when the backend record carries one (planner candidates do;
// stop records and identified planner places do not, so they leave it
// empty rather than echoing the stop name).
type Place struct {
	ID      string
	ICS     string
	Name    string
	Kind    string
	Borough string
	Lat     float64
	Lon     float64
	Modes   []string
}

// Resolution is a resolved input. Assumed is true when the server chose
// between candidates (postcode preference, disambiguation pick) and Note
// says why, for the assumed_places report.
type Resolution struct {
	Place   Place
	Assumed bool
	Note    string
	// RetrievedAt is when the oldest backend data behind the place was
	// retrieved, zero when no answer carries a time (coordinates, a
	// disambiguation list). Stale marks data served after a backend failure.
	RetrievedAt time.Time
	Stale       bool
}

// read is the part of a backend answer that dates the resolution.
func (r Resolution) read() tfl.Response {
	return tfl.Response{RetrievedAt: r.RetrievedAt, Stale: r.Stale}
}

// from dates the resolution by a backend answer it used, keeping the
// oldest.
func (r Resolution) from(resp tfl.Response) Resolution {
	if !resp.RetrievedAt.IsZero() && (r.RetrievedAt.IsZero() || resp.RetrievedAt.Before(r.RetrievedAt)) {
		r.RetrievedAt = resp.RetrievedAt
	}
	r.Stale = r.Stale || resp.Stale
	return r
}

// Candidate is one journey-planner disambiguation option.
type Candidate struct {
	ParameterValue string
	Name           string
	PlaceType      string
	Borough        string
	MatchQuality   int
	Lat            float64
	Lon            float64
}

// resolveAnchor is a station NaPTAN that always resolves, so one input is
// resolved through a single journey query from the input to the anchor.
const resolveAnchor = "940GZZLUKSX"

// Resolver resolves place inputs through the backend: ids and names via
// StopPoint endpoints, postcodes and addresses via the journey planner.
type Resolver struct {
	client *tfl.Client
}

// NewResolver returns a Resolver over client.
func NewResolver(client *tfl.Client) *Resolver { return &Resolver{client: client} }

// Resolve resolves an id, postcode, lat,lon or free text to a place.
// Coordinates pass through with no fetch. Free text holding a UK postcode
// is resolved twice — the whole text and the postcode alone — and the
// postcode point wins when the address match drifts further than
// postcodeMaxDriftM from it.
func (r *Resolver) Resolve(ctx context.Context, input string) (Resolution, error) {
	query := strings.TrimSpace(input)
	if query == "" {
		return Resolution{}, fmt.Errorf("ref: empty place: give a postcode or lat,lon coordinates")
	}
	if lat, lon, ok := parseCoordinates(query); ok {
		return Resolution{Place: Place{Kind: "coordinates", Name: query, Lat: lat, Lon: lon}}, nil
	}
	if postcode := findPostcode(query); postcode != "" {
		return r.resolveWithPostcode(ctx, query, postcode)
	}
	// Single tokens shaped like stop ids (Hubbard, Bikeworks) go down the
	// id path first, but fall back to name search when no such stop exists.
	if looksLikeID(query) {
		if resolved, err := r.resolveID(ctx, query); err == nil {
			return resolved, nil
		}
		return r.resolveName(ctx, query)
	}
	return r.resolveName(ctx, query)
}

// resolveWithPostcode resolves the whole text and the postcode alone through
// the planner, then applies the drift rule: StopPoint/Search never geocodes
// postcodes or addresses, but the planner identifies both (or lists
// candidates for an ambiguous address).
func (r *Resolver) resolveWithPostcode(ctx context.Context, query, postcode string) (Resolution, error) {
	if rest := strings.Trim(postcodeRe.ReplaceAllString(query, ""), " \t,"); rest == "" {
		resolved, err := r.planResolve(ctx, postcode, "postcode")
		if err == nil {
			return resolved, nil
		}
		return Resolution{}, failed(query, err)
	}
	var (
		wg                   sync.WaitGroup
		postPoint, addrPoint Resolution
		postErr, addrErr     error
	)
	wg.Go(func() { postPoint, postErr = r.planResolve(ctx, postcode, "postcode") })
	wg.Go(func() { addrPoint, addrErr = r.planResolve(ctx, query, "address") })
	wg.Wait()
	if addrErr == nil && postErr == nil {
		// The drift check reads both, so both date whichever is picked.
		addrPoint, postPoint = addrPoint.from(postPoint.read()), postPoint.from(addrPoint.read())
	}
	switch {
	case addrErr == nil && postErr == nil:
		if distanceM(addrPoint.Place.Lat, addrPoint.Place.Lon, postPoint.Place.Lat, postPoint.Place.Lon) > postcodeMaxDriftM {
			postPoint.Assumed = true
			postPoint.Note = fmt.Sprintf("address match is %s from postcode %s; using the postcode point",
				formatDist(distanceM(addrPoint.Place.Lat, addrPoint.Place.Lon, postPoint.Place.Lat, postPoint.Place.Lon)), postcode)
			return postPoint, nil
		}
		return addrPoint, nil
	case addrErr == nil:
		return addrPoint, nil
	case postErr == nil:
		postPoint.Assumed = true
		postPoint.Note = fmt.Sprintf("address %q not found; using postcode %s", query, postcode)
		return postPoint, nil
	default:
		return Resolution{}, failed(query, postErr, addrErr)
	}
}

// planResolve resolves one input through the journey planner: the point it
// identifies, or the pick among its disambiguation candidates.
func (r *Resolver) planResolve(ctx context.Context, input, kind string) (Resolution, error) {
	found, opts, err := r.locate(ctx, input, kind)
	if err != nil || opts == nil {
		return found, err
	}
	return PickDisambiguation(input, opts)
}

// locate asks the journey planner for one input with a query from the input
// to the anchor. A 200 answer identifies the input and its departure point
// carries the resolved coordinates; a 300 answer lists disambiguation
// candidates; anything else is no match, except that no answer from the
// backend at all is passed on as it is.
func (r *Resolver) locate(ctx context.Context, input, kind string) (Resolution, []Candidate, error) {
	resp, err := r.client.Get(ctx, "/Journey/JourneyResults/"+url.PathEscape(input)+"/to/"+resolveAnchor)
	if err == nil {
		resolved, err := journeyDeparture(resp.Body, kind)
		return resolved.from(resp), nil, err
	}
	if errors.Is(err, tfl.ErrUnavailable) {
		return Resolution{}, nil, err
	}
	statusErr, ok := errors.AsType[*tfl.StatusError](err)
	if !ok || statusErr.Status != http.StatusMultipleChoices {
		return Resolution{}, nil, errNoMatch
	}
	opts, err := ParseDisambiguation(statusErr.Body, "from")
	if err != nil || len(opts) == 0 {
		return Resolution{}, nil, errNoMatch
	}
	return Resolution{}, opts, nil
}

// journeyDeparture reads the resolved input's coordinates from a 200 journey
// answer: the first leg's departure point is where the planner located it.
func journeyDeparture(body []byte, kind string) (Resolution, error) {
	var result struct {
		Journeys []struct {
			Legs []struct {
				DeparturePoint struct {
					CommonName string  `json:"commonName"`
					Lat        float64 `json:"lat"`
					Lon        float64 `json:"lon"`
				} `json:"departurePoint"`
			} `json:"legs"`
		} `json:"journeys"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return Resolution{}, fmt.Errorf("ref: planner departure: %w", err)
	}
	if len(result.Journeys) == 0 || len(result.Journeys[0].Legs) == 0 {
		return Resolution{}, errNoMatch
	}
	dep := result.Journeys[0].Legs[0].DeparturePoint
	return Resolution{Place: Place{
		Kind: kind, Name: dep.CommonName, Lat: dep.Lat, Lon: dep.Lon,
	}}, nil
}

// resolveID resolves a station or stop id to its record.
func (r *Resolver) resolveID(ctx context.Context, id string) (Resolution, error) {
	resp, err := r.client.Get(ctx, "/StopPoint/"+url.PathEscape(id))
	if err != nil {
		return Resolution{}, instructive(id)
	}
	var record struct {
		ID         string   `json:"id"`
		CommonName string   `json:"commonName"`
		PlaceType  string   `json:"placeType"`
		Lat        float64  `json:"lat"`
		Lon        float64  `json:"lon"`
		Modes      []string `json:"modes"`
		ICSCode    string   `json:"icsCode"`
	}
	if err := json.Unmarshal(resp.Body, &record); err != nil {
		return Resolution{}, fmt.Errorf("ref: stop record: %w", err)
	}
	return Resolution{Place: Place{
		ID: record.ID, ICS: record.ICSCode, Name: record.CommonName, Kind: "stop",
		Lat: record.Lat, Lon: record.Lon, Modes: record.Modes,
	}}.from(resp), nil
}

// errNoMatch marks a well-formed search with no candidates.
var errNoMatch = fmt.Errorf("no match")

// search returns every StopPoint/Search match for query, best first, with
// the answer they came from; no match is an error.
func (r *Resolver) search(ctx context.Context, query string) ([]Place, tfl.Response, error) {
	resp, err := r.client.Get(ctx, "/StopPoint/Search/"+url.PathEscape(query))
	if err != nil {
		return nil, resp, err
	}
	var answered struct {
		Matches []struct {
			ID    string   `json:"id"`
			ICSID string   `json:"icsId"`
			Name  string   `json:"name"`
			Lat   float64  `json:"lat"`
			Lon   float64  `json:"lon"`
			Modes []string `json:"modes"`
		} `json:"matches"`
	}
	if err := json.Unmarshal(resp.Body, &answered); err != nil {
		return nil, resp, fmt.Errorf("ref: place search: %w", err)
	}
	if len(answered.Matches) == 0 {
		return nil, resp, errNoMatch
	}
	places := make([]Place, 0, len(answered.Matches))
	for _, match := range answered.Matches {
		places = append(places, Place{
			ID: match.ID, ICS: match.ICSID, Name: match.Name, Kind: "stop",
			Lat: match.Lat, Lon: match.Lon, Modes: match.Modes,
		})
	}
	return places, resp, nil
}

// Find lists the places an input may mean: every station and stop match
// for a name, and otherwise the one place Resolve gives (coordinates, a
// postcode, an id, or the planner's address match). Text that cannot be
// pinned to one place but names part of several lists those instead.
func (r *Resolver) Find(ctx context.Context, input string) ([]Resolution, error) {
	query := strings.TrimSpace(input)
	_, _, coordinates := parseCoordinates(query)
	if query != "" && !coordinates && findPostcode(query) == "" && !looksLikeID(query) {
		if places, resp, err := r.search(ctx, query); err == nil {
			found := make([]Resolution, 0, len(places))
			for _, place := range places {
				found = append(found, Resolution{Place: place}.from(resp))
			}
			return found, nil
		}
	}
	one, err := r.Resolve(ctx, query)
	if err != nil {
		if miss, ok := errors.AsType[*unresolvedError](err); ok && len(miss.candidates) > 0 {
			return miss.candidates, nil
		}
		return nil, err
	}
	return []Resolution{one}, nil
}

// failed says why input did not resolve: the backend giving no answer is
// worth a retry, anything else asks for a better input. The backend's own
// error names the request, so it is not passed on.
func failed(input string, causes ...error) error {
	for _, cause := range causes {
		if errors.Is(cause, tfl.ErrUnavailable) {
			return fmt.Errorf("ref: place lookup is unavailable for %q: retry in a minute, or give lat,lon coordinates", input)
		}
	}
	return instructive(input)
}

// instructive asks for a better input, naming the one given.
func instructive(input string) error {
	return &unresolvedError{input: input}
}

// whatToGive is the advice every unresolved place carries.
const whatToGive = "a postcode, a street address with its postcode, or lat,lon coordinates"

// coordinatesRe matches a bare lat,lon pair.
var coordinatesRe = regexp.MustCompile(`^(-?\d+(?:\.\d+)?)\s*,\s*(-?\d+(?:\.\d+)?)$`)

// parseCoordinates parses a bare lat,lon pair, range-checked.
func parseCoordinates(s string) (float64, float64, bool) {
	m := coordinatesRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, 0, false
	}
	var lat, lon float64
	if _, err := fmt.Sscanf(m[1], "%f", &lat); err != nil {
		return 0, 0, false
	}
	if _, err := fmt.Sscanf(m[2], "%f", &lon); err != nil {
		return 0, 0, false
	}
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return 0, 0, false
	}
	return lat, lon, true
}

// postcodeRe extracts a UK postcode: outward code, optional space, inward code.
var postcodeRe = regexp.MustCompile(`(?i)\b([A-Z]{1,2}\d[A-Z\d]?)\s*(\d[A-Z]{2})\b`)

// findPostcode returns the first UK postcode in s, normalised to upper case
// with one space, or "" when there is none.
func findPostcode(s string) string {
	m := postcodeRe.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	return strings.ToUpper(m[1]) + " " + strings.ToUpper(m[2])
}

// idPrefixes marks single tokens resolved as stop ids rather than searched.
var idPrefixes = []string{"HUB", "940", "490", "910", "100", "Bike"}

// looksLikeID reports whether s is a stop id: one token, all digits or a
// known stop prefix. Plain names fall through to search.
func looksLikeID(s string) bool {
	if strings.ContainsAny(s, " \t,;") {
		return false
	}
	if s == "" {
		return false
	}
	allDigits := true
	for _, r := range s {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return true
	}
	upper := strings.ToUpper(s)
	for _, prefix := range idPrefixes {
		if strings.HasPrefix(upper, strings.ToUpper(prefix)) {
			return true
		}
	}
	return false
}

// boroughOf takes the leading area label: "London Borough of Lambeth, HMP
// Brixton" gives Lambeth.
func boroughOf(commonName string) string {
	area, _, _ := strings.Cut(commonName, ",")
	area = strings.TrimSpace(area)
	if rest, ok := strings.CutPrefix(area, "London Borough of "); ok {
		return rest
	}
	return area
}

// distanceM is the haversine distance in metres.
func distanceM(aLat, aLon, bLat, bLon float64) float64 {
	const earthM = 6371000
	toRad := math.Pi / 180
	dLat := (bLat - aLat) * toRad
	dLon := (bLon - aLon) * toRad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(aLat*toRad)*math.Cos(bLat*toRad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthM * math.Asin(math.Sqrt(a))
}

// formatDist renders metres as "450 m" or "9.5 km".
func formatDist(m float64) string {
	if m < 1000 {
		return fmt.Sprintf("%d m", int(m+0.5))
	}
	return fmt.Sprintf("%.1f km", m/1000)
}

// disambiguationSide is one side of a 300 journey-planner response.
type disambiguationSide struct {
	Options []struct {
		ParameterValue string `json:"parameterValue"`
		MatchQuality   int    `json:"matchQuality"`
		Place          struct {
			CommonName string  `json:"commonName"`
			PlaceType  string  `json:"placeType"`
			Lat        float64 `json:"lat"`
			Lon        float64 `json:"lon"`
		} `json:"place"`
	} `json:"disambiguationOptions"`
}

// ParseDisambiguation parses the disambiguation options for one side
// (from, to or via) of a 300 journey-planner response.
func ParseDisambiguation(body []byte, side string) ([]Candidate, error) {
	var key string
	switch side {
	case "from":
		key = "fromLocationDisambiguation"
	case "to":
		key = "toLocationDisambiguation"
	case "via":
		key = "viaLocationDisambiguation"
	default:
		return nil, fmt.Errorf("ref: disambiguation side %q: want from, to or via", side)
	}
	var response struct {
		From *disambiguationSide `json:"fromLocationDisambiguation"`
		To   *disambiguationSide `json:"toLocationDisambiguation"`
		Via  *disambiguationSide `json:"viaLocationDisambiguation"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("ref: disambiguation: %w", err)
	}
	var sided *disambiguationSide
	switch key {
	case "fromLocationDisambiguation":
		sided = response.From
	case "toLocationDisambiguation":
		sided = response.To
	default:
		sided = response.Via
	}
	if sided == nil {
		return nil, nil
	}
	opts := make([]Candidate, 0, len(sided.Options))
	for _, opt := range sided.Options {
		opts = append(opts, Candidate{
			ParameterValue: opt.ParameterValue,
			Name:           opt.Place.CommonName,
			PlaceType:      opt.Place.PlaceType,
			Borough:        boroughOf(opt.Place.CommonName),
			MatchQuality:   opt.MatchQuality,
			Lat:            opt.Place.Lat,
			Lon:            opt.Place.Lon,
		})
	}
	return opts, nil
}

// PickDisambiguation picks the best candidate: an exact name match first,
// then a station, then match quality. The pick is reported as an assumed
// place with the reason, for assumed_places. Empty candidates, or a top pick
// that names nothing from the query, are an instructive error asking for a
// postcode or coordinates.
func PickDisambiguation(query string, opts []Candidate) (Resolution, error) {
	if len(opts) == 0 {
		return Resolution{}, fmt.Errorf("ref: no matches for %q: give a postcode or lat,lon coordinates", query)
	}
	best := -1
	for i, opt := range opts {
		if best == -1 || preferred(query, opt, opts[best]) {
			best = i
		}
	}
	top := opts[best]
	if !usablePick(query, top) {
		return Resolution{}, fmt.Errorf("ref: no usable match for %q: give a postcode or lat,lon coordinates", query)
	}
	resolved := candidatePlace(top)
	resolved.Assumed = true
	resolved.Note = fmt.Sprintf("assuming %q for %q", top.Name, query)
	return resolved, nil
}

// candidatePlace is the place a disambiguation candidate stands for.
func candidatePlace(top Candidate) Resolution {
	kind := strings.ToLower(top.PlaceType)
	if kind == "stoppoint" {
		kind = "station"
	}
	return Resolution{Place: Place{
		ID: top.ParameterValue, Name: top.Name, Kind: kind,
		Borough: top.Borough, Lat: top.Lat, Lon: top.Lon,
	}}
}

// usablePick reports whether the picked candidate actually names something
// from the query. An exact name (with or without the area label, with or
// without a trailing 'Station') is always usable, whatever its length, so
// 'The Shard', 'Big Ben' and 'Soho' resolve when the planner offers them.
// Otherwise every distinctive query token — four or more letters or digits,
// ignoring street words — must appear in the name after the area label. The
// planner returns fuzzy options even for garbage input (a live probe:
// 'zzz-no-such-place' scores 576 against 'Norland Place School'), and a
// partial token can name the wrong place ('Dishoom Shoreditch' matching
// 'Shoreditch Fish & Chips'), so match quality and single tokens alone
// cannot tell a wrong place from a right one.
func usablePick(query string, top Candidate) bool {
	name := nameAfterArea(top.Name)
	if isExactName(query, name) {
		return true
	}
	lowered := strings.ToLower(name)
	tokens := distinctiveTokens(query)
	if len(tokens) == 0 {
		return false
	}
	for _, token := range tokens {
		if !strings.Contains(lowered, token) {
			return false
		}
	}
	return true
}

// isExactName reports whether the query names the place: equal to the name
// after the area label, or to it without a trailing 'Station' ('Brixton'
// for 'Brixton Station'), either way.
func isExactName(query, name string) bool {
	if strings.EqualFold(strings.TrimSpace(query), name) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(query), stripStationSuffix(name))
}

// distinctiveTokens splits the query into lower-case tokens of four or more
// letters or digits, dropping street words that describe any address.
func distinctiveTokens(query string) []string {
	var out []string
	for token := range strings.FieldsFuncSeq(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len(token) >= 4 && !streetWords[token] {
			out = append(out, token)
		}
	}
	return out
}

// streetWords are generic address words, never distinctive: they appear in
// almost any street address, so they prove nothing about a match.
var streetWords = map[string]bool{
	"street": true, "road": true, "lane": true, "avenue": true,
	"drive": true, "close": true, "place": true, "square": true,
	"terrace": true, "crescent": true, "way": true, "court": true,
	"garden": true, "gardens": true, "grove": true, "parade": true,
	"circus": true, "mews": true, "embankment": true, "quay": true,
	"wharf": true, "passage": true, "yard": true, "row": true,
}

// preferred reports whether a outranks b: a station the query names exactly
// first, then an exact name, then a station, then higher match quality. A
// station exact beats a same-named point of interest ('Brixton' plans from
// Brixton Station, not a place in Croydon); a precise address still beats a
// nearby stop; stations beat fuzzy points of interest so a hub wins over a
// same-named place elsewhere. Inside one class a backend id outranks a raw
// coordinate, so the station complex wins over a road point near it.
func preferred(query string, a, b Candidate) bool {
	pa, pb := priority(query, a), priority(query, b)
	if pa != pb {
		return pa < pb
	}
	aID, bID := isBackendID(a.ParameterValue), isBackendID(b.ParameterValue)
	if aID != bID {
		return aID
	}
	return a.MatchQuality > b.MatchQuality
}

// isBackendID reports whether a disambiguation value is a backend id rather
// than a raw lat,lon coordinate.
func isBackendID(value string) bool {
	return !strings.Contains(value, ",")
}

// priority classes candidates: a station the query names exactly, then an
// exact name, then a station, then the rest.
func priority(query string, c Candidate) int {
	name := nameAfterArea(c.Name)
	if strings.EqualFold(c.PlaceType, "StopPoint") && isExactName(query, name) {
		return 0
	}
	if isExactName(query, name) {
		return 1
	}
	if strings.EqualFold(c.PlaceType, "StopPoint") {
		return 2
	}
	return 3
}

// stripStationSuffix drops a trailing 'Station' from a stop name, so
// 'Brixton Station' counts as naming 'Brixton'. Names without the suffix
// come back unchanged.
func stripStationSuffix(name string) string {
	trimmed := strings.TrimSpace(name)
	if len(trimmed) > len("station") && strings.EqualFold(trimmed[len(trimmed)-len(" station"):], " station") {
		return strings.TrimSpace(trimmed[:len(trimmed)-len(" station")])
	}
	return trimmed
}

// nameAfterArea drops the backend's area label: 'London Borough of Hackney,
// Dishoom Shoreditch' gives 'Dishoom Shoreditch'. Planner candidates always
// carry the label; names without one come back unchanged.
func nameAfterArea(commonName string) string {
	if _, rest, ok := strings.Cut(commonName, ","); ok {
		if stripped := strings.TrimSpace(rest); stripped != "" {
			return stripped
		}
	}
	return strings.TrimSpace(commonName)
}
