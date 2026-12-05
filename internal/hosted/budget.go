package hosted

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/AlexanderTar/routemate-mcp/internal/tfl"
)

// Each user's upstream calls are limited to these unless the budgets table
// holds their own.
const (
	defaultMinuteLimit = 60
	defaultDayLimit    = 1000
)

const day = 24 * time.Hour

// BudgetError says a user's upstream budget is spent and when it frees up.
// Its message is what the agent reads.
type BudgetError struct {
	Limit   int
	Window  time.Duration
	RetryIn time.Duration
}

func (e *BudgetError) Error() string {
	per, wait := "minute", e.RetryIn.Round(time.Second)
	if e.Window == day {
		per, wait = "day", e.RetryIn.Round(time.Minute)
	}
	return fmt.Sprintf("You have used your %d journey data lookups for this %s. "+
		"Wait %s before calling a tool again, and do not retry sooner.", e.Limit, per, max(wait, time.Second))
}

// window counts calls from its first one until it runs out.
type window struct {
	start time.Time
	used  int
}

func (w *window) roll(now time.Time, length time.Duration) {
	if now.Sub(w.start) >= length {
		*w = window{start: now}
	}
}

// usage is one user's spending, and the refusals it has led to.
type usage struct {
	minute, day window
	refusals    int
	refusal     error
}

// budgets holds every user's spending.
// ponytail: in memory on the single replica, so a restart forgets today's
// count; persist it if restarts become a way around the limit.
type budgets struct {
	mu    sync.Mutex
	users map[string]*usage
}

func (b *budgets) of(userID string) *usage {
	if b.users == nil {
		b.users = map[string]*usage{}
	}
	u := b.users[userID]
	if u == nil {
		u = &usage{}
		b.users[userID] = u
	}
	return u
}

// refused returns how often the user has been refused and the last refusal.
func (b *budgets) refused(userID string) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	u := b.of(userID)
	return u.refusals, u.refusal
}

// SpendUpstream counts one upstream call against the caller's budget. It is
// the upstream client's gate: give it to tfl.WithGate.
func (s *Server) SpendUpstream(ctx context.Context, userID string) error {
	limits, err := s.store.GetBudget(ctx, userID)
	switch {
	case errors.Is(err, ErrNotFound):
		limits = Budget{MinuteLimit: defaultMinuteLimit, DayLimit: defaultDayLimit}
	case err != nil:
		return err
	}
	now := s.clock()
	s.budgets.mu.Lock()
	defer s.budgets.mu.Unlock()
	u := s.budgets.of(userID)
	u.minute.roll(now, time.Minute)
	u.day.roll(now, day)
	var spent *BudgetError
	// The day is checked first: it is the longer wait.
	switch {
	case u.day.used >= limits.DayLimit:
		spent = &BudgetError{Limit: limits.DayLimit, Window: day, RetryIn: u.day.start.Add(day).Sub(now)}
	case u.minute.used >= limits.MinuteLimit:
		spent = &BudgetError{Limit: limits.MinuteLimit, Window: time.Minute, RetryIn: u.minute.start.Add(time.Minute).Sub(now)}
	default:
		u.minute.used++
		u.day.used++
		return nil
	}
	u.refusals++
	u.refusal = spent
	return spent
}

// CallGate decides whether a signed-in user may call a tool; its error is
// the answer the agent gets.
type CallGate func(ctx context.Context, userID string) error

// notSuspended is the gate every hosted tool call passes first.
func (s *Server) notSuspended(ctx context.Context, userID string) error {
	access, err := s.store.Access(ctx, userID)
	if err != nil {
		return errors.New("your account could not be checked: try again shortly")
	}
	if access.Suspended {
		return errors.New("this account is suspended, so its tools are switched off")
	}
	return nil
}

// hasPlan is the gate billing adds: an active or past_due subscription, or
// complimentary access.
func (s *Server) hasPlan(ctx context.Context, userID string) error {
	plan, err := s.planOf(ctx, userID)
	if err != nil {
		return errors.New("your plan could not be checked: try again shortly")
	}
	if plan.State == planNew {
		return fmt.Errorf("this account has no active plan, so the journey tools are switched off. "+
			"Ask the user to subscribe or fix their payment at %s/account, then call the tool again", s.issuer())
	}
	return nil
}

// ToolCalls is the hosted request path for tools/call, added to the MCP
// server with AddReceivingMiddleware behind RequireAuth. A suspended
// account is refused, then, with billing on, one without a plan; then each
// of gates may refuse the call before the tool runs. The tool's upstream calls are then
// counted to the user, and a call that ran over budget answers with that
// instead of an answer built on part of the data. Other methods pass.
func (s *Server) ToolCalls(gates ...CallGate) mcp.Middleware {
	required := []CallGate{s.notSuspended}
	if s.billing != nil {
		required = append(required, s.hasPlan)
	}
	gates = append(required, gates...)
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			userID := callUser(req)
			if userID == "" {
				return toolError(errors.New("sign in to use this tool")), nil
			}
			for _, gate := range gates {
				if err := gate(ctx, userID); err != nil {
					return toolError(err), nil
				}
			}
			before, _ := s.budgets.refused(userID)
			result, err := next(tfl.WithCaller(ctx, userID), method, req)
			if after, refusal := s.budgets.refused(userID); after != before {
				return toolError(refusal), nil
			}
			return result, err
		}
	}
}

// callUser is the user the bearer guard identified for this request.
func callUser(req mcp.Request) string {
	extra := req.GetExtra()
	if extra == nil || extra.TokenInfo == nil {
		return ""
	}
	return extra.TokenInfo.UserID
}

// toolError is a tool answer the agent reads as a failure.
func toolError(err error) *mcp.CallToolResult {
	result := &mcp.CallToolResult{}
	result.SetError(err)
	return result
}
