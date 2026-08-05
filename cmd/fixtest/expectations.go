package main

// This file defines the small vocabulary used to describe certification
// outcomes. Scenario functions should place an expectation immediately beside
// the request that it describes. That keeps future additions and corrections
// local to the test instead of hiding them in a distant switch statement.

import (
	"fmt"
	"strings"
	"time"

	"github.com/arass/fix-protocol-go-example/fix"
)

// certificationEventKind is a business-level interpretation of an inbound FIX
// event. Several kinds, including Accepted and Filled, arrive as the same FIX
// MsgType=8 and are distinguished by ExecType and OrdStatus.
type certificationEventKind string

const (
	eventAccepted             certificationEventKind = "accepted"
	eventPartialFill          certificationEventKind = "partial fill"
	eventFilled               certificationEventKind = "filled"
	eventCanceled             certificationEventKind = "canceled"
	eventReplaced             certificationEventKind = "replaced"
	eventRejected             certificationEventKind = "rejected"
	eventCancelRejected       certificationEventKind = "cancel rejected"
	eventSessionReject        certificationEventKind = "session rejected"
	eventInfrastructureReject certificationEventKind = "infrastructure rejected"
	eventUnknown              certificationEventKind = "unknown"
)

// scenarioExpectation states what may happen, what must happen, and which
// events complete a scenario. Repeated events are allowed; for example, an
// order may produce any number of partial fills before its final fill.
type scenarioExpectation struct {
	Allowed  []certificationEventKind
	Required []certificationEventKind
	Terminal []certificationEventKind
	Timeout  time.Duration
}

// scenarioDefinition keeps the stable ID, readable name, and expected outcome
// together. It is intentionally a value that can be declared beside a send.
type scenarioDefinition struct {
	ID          string
	Name        string
	Expectation scenarioExpectation
}

const defaultScenarioTimeout = 10 * time.Second

// expectFilled accepts either an immediate fill or one or more partial fills
// before the final fill. A separate New acknowledgement is allowed but is not
// mandatory because counterparties may report an immediate fill directly.
func expectFilled() scenarioExpectation {
	return scenarioExpectation{
		Allowed:  []certificationEventKind{eventAccepted, eventPartialFill, eventFilled},
		Required: []certificationEventKind{eventFilled},
		Terminal: []certificationEventKind{eventFilled},
		Timeout:  defaultScenarioTimeout,
	}
}

// expectAccepted is for orders intended to remain working. Receipt of the New
// acknowledgement completes the certification assertion; later lifecycle
// events are still retained by the collector.
func expectAccepted() scenarioExpectation {
	return scenarioExpectation{
		Allowed:  []certificationEventKind{eventAccepted, eventPartialFill, eventFilled, eventCanceled},
		Required: []certificationEventKind{eventAccepted},
		Terminal: []certificationEventKind{eventAccepted},
		Timeout:  defaultScenarioTimeout,
	}
}

// expectPartialFill is used where the certification assertion specifically
// requires evidence of fractional or partial execution but not a final fill
// within the scenario window.
func expectPartialFill() scenarioExpectation {
	return scenarioExpectation{
		Allowed:  []certificationEventKind{eventAccepted, eventPartialFill, eventFilled},
		Required: []certificationEventKind{eventPartialFill},
		Terminal: []certificationEventKind{eventPartialFill},
		Timeout:  defaultScenarioTimeout,
	}
}

// expectRejected accepts the rejection category without tying the test to one
// exact server error code or text. Exact reason matching should be added only
// for a certification case that explicitly requires it.
func expectRejected() scenarioExpectation {
	return scenarioExpectation{
		Allowed:  []certificationEventKind{eventRejected},
		Required: []certificationEventKind{eventRejected},
		Terminal: []certificationEventKind{eventRejected},
		Timeout:  defaultScenarioTimeout,
	}
}

// expectCanceled permits fills while a cancel is in flight but requires the
// scenario to finish with a canceled order.
func expectCanceled(requirePartialFill bool) scenarioExpectation {
	required := []certificationEventKind{eventCanceled}
	if requirePartialFill {
		required = append([]certificationEventKind{eventPartialFill}, required...)
	}
	return scenarioExpectation{
		Allowed:  []certificationEventKind{eventAccepted, eventPartialFill, eventCanceled},
		Required: required,
		Terminal: []certificationEventKind{eventCanceled},
		Timeout:  defaultScenarioTimeout,
	}
}

// expectReplaced requires a replace acknowledgement. A fill after replacement
// is allowed because a marketable replacement may execute immediately.
func expectReplaced() scenarioExpectation {
	return scenarioExpectation{
		Allowed:  []certificationEventKind{eventAccepted, eventReplaced, eventPartialFill, eventFilled},
		Required: []certificationEventKind{eventReplaced},
		Terminal: []certificationEventKind{eventReplaced, eventFilled},
		Timeout:  defaultScenarioTimeout,
	}
}

func expectReplacedAndFilled() scenarioExpectation {
	return scenarioExpectation{
		Allowed:  []certificationEventKind{eventAccepted, eventReplaced, eventPartialFill, eventFilled},
		Required: []certificationEventKind{eventReplaced, eventFilled},
		Terminal: []certificationEventKind{eventFilled},
		Timeout:  defaultScenarioTimeout,
	}
}

// expectCancelRejected describes a request chain whose final expected outcome
// is a cancel or cancel/replace rejection. The original order may itself have
// been accepted, partially filled, or rejected before that response arrives.
func expectCancelRejected() scenarioExpectation {
	return scenarioExpectation{
		Allowed: []certificationEventKind{
			eventAccepted,
			eventPartialFill,
			eventFilled,
			eventRejected,
			eventCancelRejected,
		},
		Required: []certificationEventKind{eventCancelRejected},
		Terminal: []certificationEventKind{eventCancelRejected},
		Timeout:  defaultScenarioTimeout,
	}
}

// classifyExecutionReport converts FIX execution state into the vocabulary
// above. OrdStatus is used first for final state; ExecType=5 identifies a
// replace acknowledgement whose OrdStatus commonly remains New.
func classifyExecutionReport(report fix.ExecutionReport) certificationEventKind {
	// Raptor can return an ordinary rejected ExecutionReport when its downstream
	// order-routing connection is unavailable. That is an environment failure,
	// not a successful business rejection for scenarios that expect bad order
	// data to be rejected.
	rejectText := strings.ToLower(report.Text)
	if report.OrdStatus == "8" &&
		strings.Contains(rejectText, "auto reject") &&
		strings.Contains(rejectText, "connection to") &&
		strings.Contains(rejectText, " down") {
		return eventInfrastructureReject
	}

	if report.ExecType == "5" {
		return eventReplaced
	}

	switch report.OrdStatus {
	case "0":
		return eventAccepted
	case "1":
		return eventPartialFill
	case "2":
		return eventFilled
	case "4":
		return eventCanceled
	case "8":
		return eventRejected
	default:
		return eventUnknown
	}
}

func containsEventKind(kinds []certificationEventKind, wanted certificationEventKind) bool {
	for _, kind := range kinds {
		if kind == wanted {
			return true
		}
	}
	return false
}

func eventKindsString(kinds []certificationEventKind) string {
	parts := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		parts = append(parts, string(kind))
	}
	return strings.Join(parts, ", ")
}

func validateScenarioDefinition(scenario scenarioDefinition) error {
	if strings.TrimSpace(scenario.ID) == "" {
		return fmt.Errorf("scenario ID is required")
	}
	if strings.TrimSpace(scenario.Name) == "" {
		return fmt.Errorf("scenario %s name is required", scenario.ID)
	}
	if len(scenario.Expectation.Allowed) == 0 {
		return fmt.Errorf("scenario %s must allow at least one event", scenario.ID)
	}
	if len(scenario.Expectation.Terminal) == 0 {
		return fmt.Errorf("scenario %s must define a terminal event", scenario.ID)
	}
	if scenario.Expectation.Timeout <= 0 {
		return fmt.Errorf("scenario %s timeout must be positive", scenario.ID)
	}
	return nil
}
