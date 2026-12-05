package hosted

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The ids the fake's prices carry; the code must look them up, not know them.
const (
	fakeMonthlyPrice = "price_fake_monthly"
	fakeYearlyPrice  = "price_fake_yearly"
)

// stripeCall is one request the server sent to Stripe.
type stripeCall struct {
	method, path, idempotency string
	form                      url.Values
}

// fakeStripe holds the subscriptions and Checkout Sessions of a pretend
// account and answers in the recorded shapes under testdata/stripe.
type fakeStripe struct {
	t *testing.T

	mu            sync.Mutex
	calls         []stripeCall
	customers     int
	subscriptions map[string]map[string]any
	sessions      map[string]map[string]any
	// down makes every call fail as an outage.
	down bool
	// onCancel runs as a subscription is cancelled.
	onCancel func()

	url string
}

func newFakeStripe(t *testing.T) *fakeStripe {
	t.Helper()
	f := &fakeStripe{t: t, subscriptions: map[string]map[string]any{}, sessions: map[string]map[string]any{}}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

// fixture reads one recorded object.
func fixture(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/stripe/" + name + ".json")
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return out
}

// setSubscription makes the fake report a subscription, from the recorded
// shape named (active, cancelling or canceled), with the status given.
func (f *fakeStripe) setSubscription(id, customer, shape, status string) {
	sub := fixture(f.t, "subscription_"+shape)
	sub["id"], sub["customer"], sub["status"] = id, customer, status
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subscriptions[id] = sub
}

// setSession makes the fake report a Checkout Session; an empty
// subscription is one nobody has paid.
func (f *fakeStripe) setSession(id, customer, userID, subscription string) {
	name := "checkout_session_complete"
	if subscription == "" {
		name = "checkout_session_open"
	}
	session := fixture(f.t, name)
	session["id"], session["customer"], session["client_reference_id"] = id, customer, userID
	if subscription != "" {
		session["subscription"] = subscription
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[id] = session
}

func (f *fakeStripe) status(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	status, _ := f.subscriptions[id]["status"].(string)
	return status
}

func (f *fakeStripe) sessionStatus(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	status, _ := f.sessions[id]["status"].(string)
	return status
}

func (f *fakeStripe) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

// sent returns the calls made to one method and path.
func (f *fakeStripe) sent(method, path string) []stripeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []stripeCall
	for _, c := range f.calls {
		if c.method == method && c.path == path {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeStripe) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeStripe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		f.t.Errorf("fake stripe: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	form := r.PostForm
	if r.Method != http.MethodPost {
		form = r.URL.Query()
	}
	f.calls = append(f.calls, stripeCall{r.Method, r.URL.Path, r.Header.Get("Idempotency-Key"), form})
	if f.down {
		fakeError(w, http.StatusInternalServerError, "api_error")
		return
	}
	switch route := r.Method + " " + r.URL.Path; {
	case route == "GET /v1/prices":
		var data []any
		for key, price := range map[string]string{"routemate_monthly": fakeMonthlyPrice, "routemate_yearly": fakeYearlyPrice} {
			if form.Get("lookup_keys[0]") == key {
				data = append(data, map[string]any{"id": price, "object": "price", "lookup_key": key})
			}
		}
		writeList(w, r.URL.Path, data)
	case route == "POST /v1/customers":
		f.customers++
		writeStripe(w, map[string]any{"id": "cus_fake" + strconv.Itoa(f.customers), "object": "customer"})
	case route == "POST /v1/checkout/sessions":
		writeStripe(w, map[string]any{"id": "cs_test_new", "object": "checkout.session", "url": "https://checkout.stripe.example/c/pay/new"})
	case route == "GET /v1/checkout/sessions":
		var data []any
		for _, session := range f.sessions {
			if session["customer"] == form.Get("customer") && session["status"] == form.Get("status") {
				data = append(data, session)
			}
		}
		writeList(w, r.URL.Path, data)
	case strings.HasPrefix(route, "GET /v1/checkout/sessions/"):
		writeFound(w, f.sessions[path.Base(r.URL.Path)])
	case strings.HasPrefix(route, "POST /v1/checkout/sessions/") && path.Base(r.URL.Path) == "expire":
		session := f.sessions[path.Base(path.Dir(r.URL.Path))]
		if session != nil {
			session["status"] = "expired"
		}
		writeFound(w, session)
	case route == "POST /v1/billing_portal/sessions":
		writeStripe(w, map[string]any{"id": "bps_fake", "object": "billing_portal.session", "url": "https://billing.stripe.example/p/session/new"})
	case route == "GET /v1/subscriptions":
		var data []any
		for _, sub := range f.subscriptions {
			if sub["customer"] == form.Get("customer") {
				data = append(data, sub)
			}
		}
		writeList(w, r.URL.Path, data)
	case strings.HasPrefix(route, "GET /v1/subscriptions/"):
		writeFound(w, f.subscriptions[path.Base(r.URL.Path)])
	case strings.HasPrefix(route, "DELETE /v1/subscriptions/"):
		sub := f.subscriptions[path.Base(r.URL.Path)]
		// As recorded: cancelling an ended subscription is "no such subscription".
		if sub == nil || sub["status"] == "canceled" {
			fakeError(w, http.StatusNotFound, "resource_missing")
			return
		}
		if f.onCancel != nil {
			f.onCancel()
		}
		sub["status"] = "canceled"
		writeStripe(w, sub)
	default:
		f.t.Errorf("fake stripe: unexpected %s", route)
		fakeError(w, http.StatusNotFound, "resource_missing")
	}
}

func writeStripe(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.MarshalWrite(w, v)
}

func writeList(w http.ResponseWriter, path string, data []any) {
	if data == nil {
		data = []any{}
	}
	writeStripe(w, map[string]any{"object": "list", "url": path, "has_more": false, "data": data})
}

func writeFound(w http.ResponseWriter, v map[string]any) {
	if v == nil {
		fakeError(w, http.StatusNotFound, "resource_missing")
		return
	}
	writeStripe(w, v)
}

func fakeError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": code, "message": "fake"}})
}
