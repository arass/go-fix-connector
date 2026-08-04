package main

// This file contains the run-scoped certification result collector. It owns
// scenario correlation and expectation evaluation; the reusable fix package
// remains unaware of certification scenarios or business expectations.

import (
	"fmt"
	"log"
	"sort"
	"sync"
	"time"
)

type certificationEvent struct {
	ReceivedAt  time.Time
	Kind        certificationEventKind
	ClOrdID     string
	OrigClOrdID string
	OrderID     string
	ExecID      string
	Text        string
}

type scenarioStatus string

const (
	scenarioPending  scenarioStatus = "PENDING"
	scenarioPassed   scenarioStatus = "PASS"
	scenarioFailed   scenarioStatus = "FAIL"
	scenarioTimedOut scenarioStatus = "TIMEOUT"
)

type scenarioResult struct {
	Definition scenarioDefinition
	StartedAt  time.Time
	Status     scenarioStatus
	Events     []certificationEvent
	Seen       map[certificationEventKind]int
	Problems   []string
}

// certificationCollector is safe for the asynchronous FIX event dispatcher
// and the scenario-sending goroutine to use concurrently. It exists only for
// one certification run, so retaining its small, bounded set of scenario
// histories does not create a production order registry in the public API.
type certificationCollector struct {
	mu sync.Mutex

	byScenarioID map[string]*scenarioResult
	byClientID   map[string]*scenarioResult
	byOrderID    map[string]*scenarioResult
	unmatched    []certificationEvent
}

func newCertificationCollector() *certificationCollector {
	return &certificationCollector{
		byScenarioID: make(map[string]*scenarioResult),
		byClientID:   make(map[string]*scenarioResult),
		byOrderID:    make(map[string]*scenarioResult),
	}
}

// registerRequest creates the result on the first request in a scenario and
// attaches later cancel/replace IDs to the same result. It must be called before
// the corresponding FIX send so an immediate response can always be found.
func (c *certificationCollector) registerRequest(scenario scenarioDefinition, clientOrderID string, now time.Time) error {
	if err := validateScenarioDefinition(scenario); err != nil {
		return err
	}
	if clientOrderID == "" {
		return fmt.Errorf("scenario %s client order ID is required", scenario.ID)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	result := c.byScenarioID[scenario.ID]
	if result == nil {
		result = &scenarioResult{
			Definition: scenario,
			StartedAt:  now,
			Status:     scenarioPending,
			Seen:       make(map[certificationEventKind]int),
		}
		c.byScenarioID[scenario.ID] = result
	}
	if existing := c.byClientID[clientOrderID]; existing != nil && existing != result {
		return fmt.Errorf("client order ID %q is already registered to scenario %s", clientOrderID, existing.Definition.ID)
	}
	c.byClientID[clientOrderID] = result
	return nil
}

// record correlates an inbound event by reliable FIX identifiers only. It
// never guesses from the most recently sent or displayed scenario.
func (c *certificationCollector) record(event certificationEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()

	result := c.findResultLocked(event)
	if result == nil {
		c.unmatched = append(c.unmatched, event)
		log.Printf(
			"Certification UNMATCHED: event=%s ClOrdID=%q OrigClOrdID=%q OrderID=%q",
			event.Kind,
			event.ClOrdID,
			event.OrigClOrdID,
			event.OrderID,
		)
		return
	}

	result.Events = append(result.Events, event)
	result.Seen[event.Kind]++
	if event.OrderID != "" {
		c.byOrderID[event.OrderID] = result
	}

	expectation := result.Definition.Expectation
	if !containsEventKind(expectation.Allowed, event.Kind) {
		problem := fmt.Sprintf(
			"unexpected %s; allowed: %s",
			event.Kind,
			eventKindsString(expectation.Allowed),
		)
		result.Problems = append(result.Problems, problem)
		result.Status = scenarioFailed
		log.Printf(
			"Certification FAIL %s (%s): %s; actual history: %s",
			result.Definition.ID,
			result.Definition.Name,
			problem,
			resultHistory(result),
		)
		return
	}

	if containsEventKind(expectation.Terminal, event.Kind) {
		missing := missingRequiredEvents(result)
		if len(missing) > 0 {
			problem := fmt.Sprintf("terminal %s arrived but required events are missing: %s", event.Kind, eventKindsString(missing))
			result.Problems = append(result.Problems, problem)
			result.Status = scenarioFailed
			log.Printf(
				"Certification FAIL %s (%s): %s; actual history: %s",
				result.Definition.ID,
				result.Definition.Name,
				problem,
				resultHistory(result),
			)
			return
		}

		if result.Status != scenarioFailed {
			result.Status = scenarioPassed
			log.Printf(
				"Certification PASS %s (%s): expected terminal [%s]; actual history: %s",
				result.Definition.ID,
				result.Definition.Name,
				eventKindsString(expectation.Terminal),
				resultHistory(result),
			)
		}
	}
}

func (c *certificationCollector) findResultLocked(event certificationEvent) *scenarioResult {
	if event.ClOrdID != "" {
		if result := c.byClientID[event.ClOrdID]; result != nil {
			return result
		}
	}
	if event.OrigClOrdID != "" {
		if result := c.byClientID[event.OrigClOrdID]; result != nil {
			return result
		}
	}
	if event.OrderID != "" {
		return c.byOrderID[event.OrderID]
	}
	return nil
}

// finalize marks only unfinished scenarios as timed out. Failures never stop
// another scenario, and a final summary can therefore describe the entire run.
func (c *certificationCollector) finalize(now time.Time) []scenarioResult {
	c.mu.Lock()
	defer c.mu.Unlock()

	results := make([]scenarioResult, 0, len(c.byScenarioID))
	for _, result := range c.byScenarioID {
		if result.Status == scenarioPending && !now.Before(result.StartedAt.Add(result.Definition.Expectation.Timeout)) {
			missing := missingRequiredEvents(result)
			problem := "no terminal event arrived before timeout"
			if len(missing) > 0 {
				problem += "; missing required events: " + eventKindsString(missing)
			}
			result.Problems = append(result.Problems, problem)
			result.Status = scenarioTimedOut
			log.Printf(
				"Certification TIMEOUT %s (%s): %s; actual history: %s",
				result.Definition.ID,
				result.Definition.Name,
				problem,
				resultHistory(result),
			)
		}
		results = append(results, *result)
	}
	return results
}

// logSummary finalizes silent scenarios and prints one deterministic run-wide
// summary. It deliberately does not terminate the process: all scenarios have
// already had an opportunity to run, and main can stop the FIX client normally.
func (c *certificationCollector) logSummary(now time.Time) {
	results := c.finalize(now)
	sort.Slice(results, func(i, j int) bool {
		return results[i].Definition.ID < results[j].Definition.ID
	})

	counts := map[scenarioStatus]int{}
	for _, result := range results {
		counts[result.Status]++
		log.Printf(
			"Certification RESULT %-7s %s (%s): %s",
			result.Status,
			result.Definition.ID,
			result.Definition.Name,
			resultHistory(&result),
		)
	}

	c.mu.Lock()
	unmatchedCount := len(c.unmatched)
	c.mu.Unlock()
	log.Printf(
		"Certification SUMMARY: passed=%d failed=%d timed_out=%d pending=%d unmatched=%d",
		counts[scenarioPassed],
		counts[scenarioFailed],
		counts[scenarioTimedOut],
		counts[scenarioPending],
		unmatchedCount,
	)
}

func missingRequiredEvents(result *scenarioResult) []certificationEventKind {
	missing := make([]certificationEventKind, 0)
	for _, required := range result.Definition.Expectation.Required {
		if result.Seen[required] == 0 {
			missing = append(missing, required)
		}
	}
	return missing
}

func resultHistory(result *scenarioResult) string {
	if len(result.Events) == 0 {
		return "no events"
	}
	kinds := make([]certificationEventKind, 0, len(result.Events))
	for _, event := range result.Events {
		kinds = append(kinds, event.Kind)
	}
	return eventKindsString(kinds)
}
