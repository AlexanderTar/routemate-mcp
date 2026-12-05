package plan

import (
	"archive/zip"
	"bytes"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/AlexanderTar/routemate-mcp/internal/ref"
)

func TestLabelOptions(t *testing.T) {
	fare := func(p int) *int { return &p }
	options := []CondensedOption{
		{ID: "A", DurationMin: 30, WalkingMin: 5, Changes: 1, Fare: fare(500)},
		{ID: "B", DurationMin: 20, WalkingMin: 0, Changes: 2},
		{ID: "C", DurationMin: 25, WalkingMin: 10, Changes: 1, Fare: fare(300)},
	}

	got := LabelOptions(options)
	labels := map[string][]string{}
	for _, option := range got {
		labels[option.ID] = option.Labels
	}
	for id, want := range map[string][]string{
		"A": {"fewest_changes"},
		"B": {"fastest", "least_walking"},
		"C": {"cheapest", "fewest_changes"},
	} {
		for _, label := range want {
			if !slices.Contains(labels[id], label) {
				t.Errorf("option %s labels = %v, want %q", id, labels[id], label)
			}
		}
	}
	if slices.Contains(labels["B"], "cheapest") {
		t.Errorf("option B labels = %v, want no cheapest: its fare is unknown", labels["B"])
	}
	if slices.Contains(labels["A"], "fastest") {
		t.Errorf("option A labels = %v, want no fastest", labels["A"])
	}

	tied := LabelOptions([]CondensedOption{
		{ID: "A", DurationMin: 20, Fare: fare(400)},
		{ID: "B", DurationMin: 20, Fare: fare(400)},
	})
	for _, option := range tied {
		if !slices.Contains(option.Labels, "fastest") || !slices.Contains(option.Labels, "cheapest") {
			t.Errorf("tied option %s labels = %v, want fastest and cheapest on both", option.ID, option.Labels)
		}
	}

	free := LabelOptions([]CondensedOption{
		{ID: "A", StepFree: stepFreeYes},
		{ID: "B", StepFree: stepFreeUnknown},
	})
	if !slices.Contains(free[0].Labels, "step_free") {
		t.Errorf("step-free option labels = %v, want step_free", free[0].Labels)
	}
	if slices.Contains(free[1].Labels, "step_free") {
		t.Errorf("unknown option labels = %v, want no step_free", free[1].Labels)
	}
}

// boardingZip builds a station feed where the northern line at King's
// Cross has published level-boarding detail and the Jubilee line does
// not.
func boardingZip(t *testing.T) []byte {
	t.Helper()
	files := map[string]string{
		"Stations.csv": "UniqueId,Name,FareZones,HubNaptanCode\n" +
			"940GZZLUKSX,King's Cross St. Pancras,,940GZZLUKSX\n",
		"Platforms.csv": "UniqueId,StationUniqueId,PlatformNaptanCode\n" +
			"HUB-Plat01-NB,940GZZLUKSX,\n",
		"PlatformServices.csv": "PlatformUniqueId,StopAreaNaptanCode,Line,DirectionTowards,DesignatedLevelAccessPoint,LocationOfLevelAccess,LevelAccessByManualRamp\n" +
			"HUB-Plat01-NB,940GZZLUKSX,northern,Camden Town,TRUE,2 centre doors on car 5,False\n",
		"Lifts.csv": "StationUniqueId,LiftUniqueId,FromAreas,IntermediateAreas,IntermediateAreas2,ToAreas\n",
	}
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := io.WriteString(f, body); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestStepFreeBoardingConfidence(t *testing.T) {
	now := time.Date(2026, time.December, 3, 15, 0, 0, 0, time.UTC)
	stepFree := Preferences{Access: []string{"step_free_to_train"}}
	plain := Preferences{}

	condense := func(t *testing.T, result Result, prefs Preferences, stations *ref.StationData) CondensedResult {
		t.Helper()
		res, err := CondenseResult(result, prefs, stations, now, testTokenStore(), "test")
		if err != nil {
			t.Fatalf("CondenseResult: %v", err)
		}
		return res
	}

	t.Run("step_free follows the request, the issues and the feeds", func(t *testing.T) {
		for _, tc := range []struct {
			name, fixture string
			prefs         Preferences
			down          []string
			want          string
		}{
			{name: "lift out, requested", fixture: "j_kx_cw.json", prefs: stepFree, want: stepFreeNo},
			{name: "lift out, not requested", fixture: "j_kx_cw.json", prefs: plain, want: stepFreeNo},
			{name: "clean trip, requested", fixture: "j_bus_only.json", prefs: stepFree, want: stepFreeYes},
			{name: "clean trip, not requested", fixture: "j_bus_only.json", prefs: plain, want: stepFreeUnknown},
			{name: "lift feed down", fixture: "j_bus_only.json", prefs: stepFree, down: []string{"/Disruptions/Lifts"}, want: stepFreeUnknown},
		} {
			t.Run(tc.name, func(t *testing.T) {
				planner, backend := testPlanner(t, tc.fixture)
				backend.fail = tc.down
				planner.Now = func() time.Time { return now }
				got, err := planner.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF",
					tc.prefs, Times{DepartAt: "2026-12-03T11:19:00+00:00"}, CallOptions{})
				if err != nil {
					t.Fatalf("Plan: %v", err)
				}
				options := condense(t, got, tc.prefs, nil).Options
				if len(options) == 0 {
					t.Fatalf("CondenseResult returned no options")
				}
				for _, option := range options {
					if option.StepFree != tc.want {
						t.Errorf("option %s step_free = %q, want %q", option.ID, option.StepFree, tc.want)
					}
					if labelled := slices.Contains(option.Labels, "step_free"); labelled != (tc.want == stepFreeYes) {
						t.Errorf("option %s labels = %v with step_free %q", option.ID, option.Labels, option.StepFree)
					}
				}
			})
		}
	})

	t.Run("boarding detail only when step-free requested and published", func(t *testing.T) {
		stations, err := ref.ParseStationData(boardingZip(t))
		if err != nil {
			t.Fatalf("ParseStationData: %v", err)
		}
		planner, _ := testPlanner(t, "j_kx_cw.json")
		planner.Now = func() time.Time { return now }
		got, err := planner.Plan(t.Context(), "940GZZLUKSX", "940GZZLUCYF",
			stepFree, Times{DepartAt: "2026-12-03T11:19:00+00:00"}, CallOptions{})
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		withDetail := condense(t, got, stepFree, stations).Options
		if len(withDetail) == 0 {
			t.Fatalf("CondenseResult returned no options")
		}
		if withDetail[0].Boarding == nil {
			t.Fatalf("first option boarding is nil, want the northern line detail")
		}
		if withDetail[0].Boarding.Line != "northern" {
			t.Errorf("boarding line = %q, want northern", withDetail[0].Boarding.Line)
		}
		withoutRequest := condense(t, got, plain, stations).Options
		if withoutRequest[0].Boarding != nil {
			t.Errorf("boarding = %+v without a step-free request, want nil", withoutRequest[0].Boarding)
		}
		withoutData := condense(t, got, stepFree, nil).Options
		if withoutData[0].Boarding != nil {
			t.Errorf("boarding = %+v without station data, want nil", withoutData[0].Boarding)
		}
	})

	t.Run("confidence follows the trip time", func(t *testing.T) {
		for depart, want := range map[string]string{
			"2026-12-03T15:30:00+00:00": ConfidenceLive,
			"2026-12-05T13:00:00+00:00": ConfidencePlanned,
			"2027-04-03T13:00:00+00:00": ConfidenceBeyond,
		} {
			planner, _ := testPlanner(t, "j_sat_dalston_canadawater.trimmed.json")
			planner.Now = func() time.Time { return now }
			got, err := planner.Plan(t.Context(), "910GDALS", "910GCNDAW",
				Preferences{}, Times{DepartAt: depart}, CallOptions{})
			if err != nil {
				t.Fatalf("Plan(%s): %v", depart, err)
			}
			res := condense(t, got, Preferences{}, nil)
			if len(res.Options) == 0 {
				t.Fatalf("depart %s condensed to no options", depart)
			}
			if res.Confidence != want {
				t.Errorf("depart %s confidence = %q, want %q", depart, res.Confidence, want)
			}
			if res.RetrievedAt == "" || res.ValidForMinutes <= 0 {
				t.Errorf("depart %s envelope = %+v, want retrieved_at and positive validity", depart, res)
			}
		}
	})
}
