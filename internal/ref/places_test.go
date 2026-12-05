package ref_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
	"github.com/AlexanderTar/routemate-mcp/internal/tfl/tfltest"
)

// placeBackend serves a station search fixture, a stop record and recorded
// journey-planner resolutions: 200 answers identifying a postcode or an
// address, 300 disambiguation lists, and an empty 300.
func placeBackend(t *testing.T) *httptest.Server {
	t.Helper()
	brixton := tfltest.Load(t, "stop_search_brixton.json")
	postcode := tfltest.Load(t, "journey_resolve_postcode.json")
	shard := tfltest.Load(t, "journey_resolve_shard.json")
	cut := tfltest.Load(t, "journey_resolve_cut.json")
	postcode8 := tfltest.Load(t, "journey_resolve_postcode8.json")
	dishoom := tfltest.Load(t, "journey_resolve_dishoom.json")
	baker := tfltest.Load(t, "journey_resolve_221b.json")
	garbage := tfltest.Load(t, "journey_resolve_garbage.json")
	o2Search := tfltest.Load(t, "stop_search_o2_centre.json")
	gymboreeSearch := tfltest.Load(t, "stop_search_gymboree_o2.json")
	gymboreePlan := tfltest.Load(t, "journey_resolve_gymboree_o2.json")
	kilburn := tfltest.Load(t, "journey_resolve_kilburn_grange.json")
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/StopPoint/Search/Brixton":
			_, _ = w.Write(brixton)
		case "/StopPoint/Search/zzz-no-such-place":
			_, _ = io.WriteString(w, `{"$type":"SearchResponse","query":"zzz","total":0,"matches":[]}`)
		case "/StopPoint/HUBXYZ":
			_, _ = io.WriteString(w, `{"id":"HUBXYZ","commonName":"Cross Hub","placeType":"StopPoint","lat":51.5,"lon":-0.12,"modes":["victoria"]}`)
		case "/StopPoint/HUBNOPE":
			http.Error(w, "not found", http.StatusNotFound)
		case "/StopPoint/Hubbard":
			http.Error(w, "not found", http.StatusNotFound)
		case "/StopPoint/Search/Hubbard":
			_, _ = io.WriteString(w, `{"$type":"SearchResponse","query":"Hubbard","total":1,"matches":[{"id":"HUBHUB","name":"Hubbard Hall","lat":51.5,"lon":-0.12,"modes":["victoria"]}]}`)
		case "/Journey/JourneyResults/SE1 9SG/to/940GZZLUKSX":
			_, _ = w.Write(postcode)
		case "/Journey/JourneyResults/The Shard, 32 London Bridge St, SE1 9SG/to/940GZZLUKSX":
			_, _ = w.Write(shard)
		case "/Journey/JourneyResults/The Cut, SE1 8LL/to/940GZZLUKSX":
			_, _ = w.Write(cut)
		case "/Journey/JourneyResults/SE1 8LL/to/940GZZLUKSX":
			_, _ = w.Write(postcode8)
		case "/Journey/JourneyResults/Dishoom Shoreditch/to/940GZZLUKSX":
			w.WriteHeader(http.StatusMultipleChoices)
			_, _ = w.Write(dishoom)
		case "/Journey/JourneyResults/221B Baker Street/to/940GZZLUKSX":
			w.WriteHeader(http.StatusMultipleChoices)
			_, _ = w.Write(baker)
		case "/Journey/JourneyResults/zzz-no-such-place/to/940GZZLUKSX":
			w.WriteHeader(http.StatusMultipleChoices)
			_, _ = w.Write(garbage)
		case "/StopPoint/Search/Gymboree O2 Centre":
			_, _ = w.Write(gymboreeSearch)
		case "/Journey/JourneyResults/Gymboree O2 Centre/to/940GZZLUKSX":
			w.WriteHeader(http.StatusMultipleChoices)
			_, _ = w.Write(gymboreePlan)
		case "/StopPoint/Search/O2 Centre":
			_, _ = w.Write(o2Search)
		case "/Journey/JourneyResults/Kilburn Grange/to/940GZZLUKSX":
			w.WriteHeader(http.StatusMultipleChoices)
			_, _ = w.Write(kilburn)
		// Two same-named places 8 km apart: no single answer.
		case "/StopPoint/Search/Twin Hall":
			_, _ = io.WriteString(w, `{"matches":[{"id":"490A","name":"Twin Hall","lat":51.50,"lon":-0.12},{"id":"490B","name":"Twin Hall","lat":51.57,"lon":-0.12}]}`)
		// An exact street name, which must not stand in for an address on it.
		case "/StopPoint/Search/Baker Street":
			_, _ = io.WriteString(w, `{"matches":[{"id":"940GZZLUBST","name":"Baker Street","lat":51.5226,"lon":-0.1571}]}`)
		// The planner "identifies" a phrase as an unrelated place, as it
		// does live for 'Gymboree' (Jamboree).
		case "/Journey/JourneyResults/Little Gymboree/to/940GZZLUKSX":
			_, _ = io.WriteString(w, `{"journeys":[{"legs":[{"departurePoint":{"commonName":"Southwark, Jamboree","lat":51.5,"lon":-0.1}}]}]}`)
		// A generic ending matches an unrelated station.
		case "/StopPoint/Search/Road Underground Station":
			_, _ = io.WriteString(w, `{"matches":[{"id":"940GZZLUTCR","name":"Tottenham Court Road Underground Station","lat":51.5165,"lon":-0.1306}]}`)
		case "/StopPoint/Search/Outage Hall":
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
}

// A business inside a venue, or a trailing city, still names the venue;
// what cannot be pinned to one place says what was found and what to try.
func TestResolveVenueNames(t *testing.T) {
	srv := placeBackend(t)
	t.Cleanup(srv.Close)
	resolver := ref.NewResolver(tfl.New("test-key", tfl.WithBaseURL(srv.URL)))

	resolved := []struct{ input, id string }{
		{"Gymboree O2 Centre", "490G00000307"},
		{"Gymboree O2 Centre, London", "490G00000307"},
		{"Gymboree, O2 Centre, London, UK", "490G00000307"},
		{"O2 Centre, London", "490G00000307"},
		{"Baby sensory class at O2 Centre", "490G00000307"},
		{"O2 Centre soft play", "490G00000307"},
	}
	for _, tc := range resolved {
		t.Run(tc.input, func(t *testing.T) {
			got, err := resolver.Resolve(t.Context(), tc.input)
			if err != nil {
				t.Fatalf("Resolve(%q): %v", tc.input, err)
			}
			if got.Place.ID != tc.id || got.Place.Name != "O2 Centre" {
				t.Errorf("Resolve(%q) = %+v, want the O2 Centre", tc.input, got.Place)
			}
		})
	}

	t.Run("a dropped business name is reported as an assumption", func(t *testing.T) {
		got, err := resolver.Resolve(t.Context(), "Gymboree O2 Centre")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if !got.Assumed || !strings.Contains(got.Note, `"O2 Centre"`) || !strings.Contains(got.Note, `"Gymboree O2 Centre"`) {
			t.Errorf("Resolve = %+v, want the shortened match reported as assumed", got)
		}
	})

	unresolved := []struct{ input, hint string }{
		{"Gymboree Kilburn Grange", "did you mean Kilburn Grange Park, "},
		{"Gymboree Twin Hall", "did you mean Twin Hall?"},
		{"221B Baker Street", "did you mean Baker Street?"},
		{"12 O2 Centre", "did you mean O2 Centre?"},
		{"Dishoom Shoreditch", "did you mean Shoreditch"},
	}
	for _, tc := range unresolved {
		t.Run(tc.input, func(t *testing.T) {
			got, err := resolver.Resolve(t.Context(), tc.input)
			if err == nil {
				t.Fatalf("Resolve(%q) = %+v, want an error", tc.input, got.Place)
			}
			for _, want := range []string{tc.hint, "postcode", "street address"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Resolve(%q) error = %q, want it to hold %q", tc.input, err, want)
				}
			}
		})
	}

	t.Run("nothing alike gives no guess", func(t *testing.T) {
		for _, input := range []string{"zzz-no-such-place", "Little Gymboree Classes", "Finchley Road Underground Station"} {
			got, err := resolver.Resolve(t.Context(), input)
			if err == nil {
				t.Fatalf("Resolve(%q) = %+v, want an error", input, got.Place)
			}
			if strings.Contains(err.Error(), "did you mean") || !strings.Contains(err.Error(), "postcode") {
				t.Errorf("Resolve(%q) error = %q, want a postcode asked for and no guess", input, err)
			}
		}
	})

	t.Run("find lists the candidates for an ambiguous venue", func(t *testing.T) {
		for input, want := range map[string]string{"Gymboree Twin Hall": "Twin Hall", "Gymboree Kilburn Grange": "Kilburn Grange"} {
			got, err := resolver.Find(t.Context(), input)
			if err != nil {
				t.Fatalf("Find(%q): %v", input, err)
			}
			if len(got) < 2 {
				t.Fatalf("Find(%q) = %+v, want several candidates", input, got)
			}
			for _, one := range got {
				if !strings.Contains(one.Place.Name, want) || !one.Assumed {
					t.Errorf("Find(%q) holds %+v, want only assumed %s candidates", input, one, want)
				}
			}
		}
	})

	t.Run("an outage while shortening asks to retry", func(t *testing.T) {
		_, err := resolver.Resolve(t.Context(), "Gymboree Outage Hall")
		if err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Errorf("Resolve error = %v, want it to say the lookup is unavailable", err)
		}
	})
}

func TestResolvePlaces(t *testing.T) {
	srv := placeBackend(t)
	t.Cleanup(srv.Close)
	resolver := ref.NewResolver(tfl.New("test-key", tfl.WithBaseURL(srv.URL)))

	t.Run("coordinates pass through with no fetch", func(t *testing.T) {
		got, err := resolver.Resolve(t.Context(), "51.5035,-0.0868")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if got.Assumed || got.Place.Lat != 51.5035 || got.Place.Lon != -0.0868 {
			t.Errorf("Resolve = %+v, want the point as-is, not assumed", got)
		}
	})

	t.Run("id resolves to the stop record with no borough", func(t *testing.T) {
		got, err := resolver.Resolve(t.Context(), "HUBXYZ")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if got.Place.ID != "HUBXYZ" || got.Place.Name != "Cross Hub" {
			t.Errorf("Resolve = %+v, want the Cross Hub record", got)
		}
		if got.Place.Borough != "" {
			t.Errorf("Resolve borough = %q, want it empty: stop records carry no area label", got.Place.Borough)
		}
	})

	t.Run("postcode resolves alone through the planner", func(t *testing.T) {
		got, err := resolver.Resolve(t.Context(), "SE1 9SG")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if got.Place.Lat != 51.504961831706005 || got.Place.Lon != -0.087650639942 {
			t.Errorf("Resolve = %+v, want the recorded postcode point", got)
		}
		if got.Place.Kind != "postcode" {
			t.Errorf("Resolve kind = %q, want postcode", got.Place.Kind)
		}
	})

	t.Run("address far from its postcode prefers the postcode", func(t *testing.T) {
		got, err := resolver.Resolve(t.Context(), "The Shard, 32 London Bridge St, SE1 9SG")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if !got.Assumed || got.Place.Lat != 51.504961831706005 || got.Place.Lon != -0.087650639942 {
			t.Errorf("Resolve = %+v, want the postcode point, assumed", got)
		}
		if !strings.Contains(got.Note, "SE1 9SG") {
			t.Errorf("Note = %q, want it to name the postcode", got.Note)
		}
	})

	t.Run("address near its postcode keeps the address", func(t *testing.T) {
		got, err := resolver.Resolve(t.Context(), "The Cut, SE1 8LL")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if got.Assumed || got.Place.Name != "THE CUT, Lambeth" {
			t.Errorf("Resolve = %+v, want the address match, not assumed", got)
		}
		if got.Place.Lat != 51.502581855321 || got.Place.Lon != -0.10835478752199999 {
			t.Errorf("Resolve = %+v, want the recorded address point", got)
		}
	})

	t.Run("fixture name resolves to the top search match", func(t *testing.T) {
		got, err := resolver.Resolve(t.Context(), "Brixton")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if got.Place.ID != "HUBBRX" || got.Place.Name != "Brixton" {
			t.Errorf("Resolve = %+v, want the Brixton hub from the fixture", got)
		}
		if got.Place.Borough != "" {
			t.Errorf("Resolve borough = %q, want it empty: search matches carry no area label", got.Place.Borough)
		}
	})

	t.Run("address with no usable candidate asks for a postcode or coordinates", func(t *testing.T) {
		_, err := resolver.Resolve(t.Context(), "Dishoom Shoreditch")
		if err == nil || !strings.Contains(err.Error(), "postcode") || !strings.Contains(err.Error(), "coordinates") {
			t.Errorf("Resolve(Dishoom Shoreditch) error = %v, want an instructive one: the planner lists no Dishoom place", err)
		}
	})

	t.Run("id-shaped name falls back to search", func(t *testing.T) {
		got, err := resolver.Resolve(t.Context(), "Hubbard")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if got.Place.ID != "HUBHUB" || got.Place.Name != "Hubbard Hall" {
			t.Errorf("Resolve = %+v, want the Hubbard Hall search match, not an id error", got)
		}
	})

	t.Run("empty, unknown and unusable inputs ask for a postcode or coordinates", func(t *testing.T) {
		for _, input := range []string{"", "   ", "zzz-no-such-place", "221B Baker Street"} {
			_, err := resolver.Resolve(t.Context(), input)
			if err == nil {
				t.Errorf("Resolve(%q) = nil error, want an instructive one", input)
				continue
			}
			if !strings.Contains(err.Error(), "postcode") || !strings.Contains(err.Error(), "coordinates") {
				t.Errorf("Resolve(%q) error = %q, want it to ask for a postcode or coordinates", input, err)
			}
		}
	})

	t.Run("unknown id asks for a postcode or coordinates", func(t *testing.T) {
		_, err := resolver.Resolve(t.Context(), "HUBNOPE")
		if err == nil || !strings.Contains(err.Error(), "postcode") {
			t.Errorf("Resolve(HUBNOPE) error = %v, want an instructive one", err)
		}
	})
}

func TestPickDisambiguation(t *testing.T) {
	raw := tfltest.Load(t, "journey_300_freetext.json")
	opts, err := ref.ParseDisambiguation(raw, "from")
	if err != nil {
		t.Fatalf("ParseDisambiguation: %v", err)
	}
	if len(opts) != 20 {
		t.Fatalf("ParseDisambiguation = %d options, want the fixture's 20", len(opts))
	}

	t.Run("station exact beats an exact-name point of interest", func(t *testing.T) {
		got, err := ref.PickDisambiguation("Brixton", opts)
		if err != nil {
			t.Fatalf("PickDisambiguation: %v", err)
		}
		if got.Place.ID != "1000031" {
			t.Errorf("Pick = %+v, want Brixton Station over the same-named place in Croydon", got)
		}
		if !got.Assumed || !strings.Contains(got.Note, "Brixton") {
			t.Errorf("Pick = %+v, want the pick reported as assumed", got)
		}
		if got.Place.Borough != "Brixton (London)" {
			t.Errorf("Pick borough = %q, want the area label from the candidate", got.Place.Borough)
		}
	})

	t.Run("station wins without an exact name", func(t *testing.T) {
		got, err := ref.PickDisambiguation("Brixton Station", opts)
		if err != nil {
			t.Fatalf("PickDisambiguation: %v", err)
		}
		if got.Place.ID != "1000031" {
			t.Errorf("Pick = %+v, want the Brixton station over higher-quality points of interest", got)
		}
		if got.Place.Borough == "" || got.Place.Lat == 0 {
			t.Errorf("Pick = %+v, want borough and coordinates for assumed_places", got)
		}
	})

	if _, err := ref.PickDisambiguation("Brixton", nil); err == nil ||
		!strings.Contains(err.Error(), "postcode") {
		t.Errorf("empty Pick error = %v, want it to ask for a postcode or coordinates", err)
	}

	t.Run("fuzzy options for garbage are unusable", func(t *testing.T) {
		raw := tfltest.Load(t, "journey_resolve_garbage.json")
		junk, err := ref.ParseDisambiguation(raw, "from")
		if err != nil {
			t.Fatalf("ParseDisambiguation: %v", err)
		}
		if _, err := ref.PickDisambiguation("zzz-no-such-place", junk); err == nil ||
			!strings.Contains(err.Error(), "postcode") {
			t.Errorf("garbage Pick error = %v, want it to ask for a postcode or coordinates", err)
		}
	})

	t.Run("exact address beats a higher-quality station", func(t *testing.T) {
		opts := []ref.Candidate{
			{ParameterValue: "1000001", Name: "Lambeth, Somewhere Station", PlaceType: "StopPoint", MatchQuality: 900},
			{ParameterValue: "51.5,-0.1", Name: "London Borough of Hackney, Dishoom Shoreditch", PlaceType: "PointOfInterest", MatchQuality: 800},
			{ParameterValue: "51.6,-0.2", Name: "London Borough of Hackney, Shoreditch Park", PlaceType: "PointOfInterest", MatchQuality: 1000},
		}
		got, err := ref.PickDisambiguation("Dishoom Shoreditch", opts)
		if err != nil {
			t.Fatalf("PickDisambiguation: %v", err)
		}
		if got.Place.ID != "51.5,-0.1" {
			t.Errorf("Pick = %+v, want the exact address over the station", got)
		}
	})

	t.Run("station beats a higher-quality point of interest", func(t *testing.T) {
		opts := []ref.Candidate{
			{ParameterValue: "51.6,-0.2", Name: "London Borough of Hackney, Shoreditch Park", PlaceType: "PointOfInterest", MatchQuality: 1000},
			{ParameterValue: "1000001", Name: "Lambeth, SHOREDITCH STATION", PlaceType: "StopPoint", MatchQuality: 900},
		}
		got, err := ref.PickDisambiguation("Shoreditch", opts)
		if err != nil {
			t.Fatalf("PickDisambiguation: %v", err)
		}
		if got.Place.ID != "1000001" {
			t.Errorf("Pick = %+v, want the station over the higher-quality point of interest", got)
		}
	})

	t.Run("short exact names are usable", func(t *testing.T) {
		opts := []ref.Candidate{
			{ParameterValue: "51.5,-0.13", Name: "Westminster, Soho", PlaceType: "PointOfInterest", MatchQuality: 900},
		}
		got, err := ref.PickDisambiguation("Soho", opts)
		if err != nil {
			t.Fatalf("PickDisambiguation: %v", err)
		}
		if got.Place.Name != "Westminster, Soho" {
			t.Errorf("Pick = %+v, want the exact Soho place, not an error", got)
		}
	})
}
