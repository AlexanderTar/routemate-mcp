package main

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"time"
)

// The evaluation talks to this endpoint only, with the key in keyEnv.
const (
	modelEndpoint = "https://opencode.ai/inference/go/v1"
	keyEnv        = "OPENCODE_API_KEY"
	parallel      = 4
)

// result is one scenario played by one model.
type result struct {
	Scenario   string     `json:"scenario"`
	Model      string     `json:"model"`
	Run        int        `json:"run"`
	Passed     bool       `json:"passed"`
	Reasons    []string   `json:"reasons,omitempty"`
	Error      string     `json:"error,omitempty"`
	Transcript Transcript `json:"transcript"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "eval: "+err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	models := fs.String("models", "", "comma-separated model names on the endpoint")
	runs := fs.Int("runs", 1, "times each model plays each scenario")
	only := fs.String("only", "", "play only scenarios whose name holds this")
	record := fs.String("out", "", "file to write every transcript to, as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	key := os.Getenv(keyEnv)
	if key == "" || *models == "" {
		return fmt.Errorf("set %s and give -models", keyEnv)
	}
	var results []result
	for name := range strings.SplitSeq(*models, ",") {
		for _, scenario := range scenarios {
			if !strings.Contains(scenario.Name, *only) {
				continue
			}
			for n := range *runs {
				results = append(results, result{Scenario: scenario.Name, Model: name, Run: n + 1})
			}
		}
	}
	httpClient := &http.Client{Timeout: 3 * time.Minute}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	slots := make(chan struct{}, parallel)
	for i := range results {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			one := &results[i]
			model := Model{BaseURL: modelEndpoint, Key: key, Name: one.Model, HTTP: httpClient}
			if err := play(ctx, model, one); err != nil {
				one.Error = err.Error()
				if errors.Is(err, errUnauthorised) {
					cancel(err)
				}
			}
		})
	}
	wg.Wait()
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if *record != "" {
		raw, err := json.Marshal(results, jsontext.WithIndent("  "), json.Deterministic(true))
		if err != nil {
			return err
		}
		if err := os.WriteFile(*record, raw, 0o600); err != nil {
			return err
		}
	}
	return summarise(out, results)
}

// play runs one scenario with one model and scores it.
func play(ctx context.Context, model Model, one *result) error {
	at := slices.IndexFunc(scenarios, func(s Scenario) bool { return s.Name == one.Scenario })
	session, err := startSession(ctx, scenarios[at])
	if err != nil {
		return err
	}
	defer func() { _ = session.Close() }()
	one.Transcript, err = model.Play(ctx, session, scenarios[at])
	if err != nil {
		return err
	}
	one.Reasons = Score(scenarios[at].Rule, one.Transcript)
	one.Passed = len(one.Reasons) == 0
	return nil
}

// summarise writes the scores as Markdown: a line per scenario and model,
// then why each failure failed.
func summarise(out io.Writer, results []result) error {
	var b strings.Builder
	var models []string
	for _, r := range results {
		if !slices.Contains(models, r.Model) {
			models = append(models, r.Model)
		}
	}
	b.WriteString("| Scenario | " + strings.Join(models, " | ") + " |\n|---" + strings.Repeat("|---", len(models)) + "|\n")
	for _, scenario := range scenarios {
		cells := make([]string, len(models))
		played := false
		for i, model := range models {
			passed, total := 0, 0
			for _, r := range results {
				if r.Scenario == scenario.Name && r.Model == model {
					total++
					if r.Passed {
						passed++
					}
				}
			}
			played = played || total > 0
			cells[i] = fmt.Sprintf("%d/%d", passed, total)
		}
		if played {
			fmt.Fprintf(&b, "| %s | %s |\n", scenario.Name, strings.Join(cells, " | "))
		}
	}
	b.WriteString("| **total** |")
	for _, model := range models {
		passed, total, errored, calls, rejected, planTokens, plans, largest, read, wrote := 0, 0, 0, 0, 0, 0, 0, 0, 0, 0
		for _, r := range results {
			if r.Model != model {
				continue
			}
			total++
			read += r.Transcript.PromptTokens
			wrote += r.Transcript.CompletionTokens
			if r.Passed {
				passed++
			}
			if r.Error != "" {
				errored++
			}
			for _, call := range r.Transcript.Calls {
				calls++
				if call.Error != "" {
					rejected++
				}
				if call.Tool == "plan_journey" && call.Error == "" {
					plans++
					planTokens += call.Tokens
					largest = max(largest, call.Tokens)
				}
			}
		}
		fmt.Fprintf(&b, " **%d/%d**; %d tool calls, %d refused; plan answer %d tokens on average, %d at most; %d in, %d out; %d runs errored |",
			passed, total, calls, rejected, planTokens/max(plans, 1), largest, read, wrote, errored)
	}
	b.WriteString("\n\n")
	for _, r := range results {
		if r.Passed {
			continue
		}
		var calls []string
		for _, call := range r.Transcript.Calls {
			args, err := json.Marshal(call.Args, json.Deterministic(true))
			if err != nil {
				return err
			}
			said := call.Tool + " " + string(args)
			if call.Error != "" {
				said += " -> " + call.Error
			}
			calls = append(calls, said)
		}
		answer := "none"
		if r.Transcript.Answer != nil {
			answer = fmt.Sprintf("%+v", *r.Transcript.Answer)
		}
		fmt.Fprintf(&b, "- %s, %s, run %d: %s %s\n  - calls: %s\n  - answer: %s\n",
			r.Scenario, r.Model, r.Run, strings.Join(r.Reasons, "; "), r.Error, strings.Join(calls, "; "), answer)
	}
	_, err := io.WriteString(out, b.String())
	return err
}
