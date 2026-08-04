package main

import (
	"testing"
	"time"
)

func TestCollectorCorrelatesOutOfOrderScenariosByClientOrderID(t *testing.T) {
	collector := newCertificationCollector()
	now := time.Now().UTC()
	first := scenarioDefinition{ID: "S-001", Name: "first", Expectation: expectFilled()}
	second := scenarioDefinition{ID: "S-002", Name: "second", Expectation: expectRejected()}

	if err := collector.registerRequest(first, "ORD-1", now); err != nil {
		t.Fatal(err)
	}
	if err := collector.registerRequest(second, "ORD-2", now); err != nil {
		t.Fatal(err)
	}

	// The second scenario responds first. Correlation must not depend on send or
	// arrival order.
	collector.record(certificationEvent{Kind: eventRejected, ClOrdID: "ORD-2", OrderID: "SERVER-2"})
	collector.record(certificationEvent{Kind: eventAccepted, ClOrdID: "ORD-1", OrderID: "SERVER-1"})
	collector.record(certificationEvent{Kind: eventFilled, ClOrdID: "ORD-1", OrderID: "SERVER-1"})

	if got := collector.byScenarioID["S-001"].Status; got != scenarioPassed {
		t.Fatalf("first scenario status = %s, want %s", got, scenarioPassed)
	}
	if got := collector.byScenarioID["S-002"].Status; got != scenarioPassed {
		t.Fatalf("second scenario status = %s, want %s", got, scenarioPassed)
	}
}

func TestCollectorKeepsPartialFillsAndAcceptsFinalFill(t *testing.T) {
	collector := newCertificationCollector()
	now := time.Now().UTC()
	scenario := scenarioDefinition{ID: "S-010", Name: "partial fills", Expectation: expectFilled()}
	if err := collector.registerRequest(scenario, "ORD-10", now); err != nil {
		t.Fatal(err)
	}

	collector.record(certificationEvent{Kind: eventAccepted, ClOrdID: "ORD-10"})
	collector.record(certificationEvent{Kind: eventPartialFill, ClOrdID: "ORD-10", ExecID: "EXEC-1"})
	collector.record(certificationEvent{Kind: eventPartialFill, ClOrdID: "ORD-10", ExecID: "EXEC-2"})
	collector.record(certificationEvent{Kind: eventFilled, ClOrdID: "ORD-10", ExecID: "EXEC-3"})

	result := collector.byScenarioID[scenario.ID]
	if result.Status != scenarioPassed {
		t.Fatalf("status = %s, want %s; problems: %v", result.Status, scenarioPassed, result.Problems)
	}
	if len(result.Events) != 4 {
		t.Fatalf("retained event count = %d, want 4", len(result.Events))
	}
}

func TestCollectorLogsFailureWithoutBlockingOtherScenarios(t *testing.T) {
	collector := newCertificationCollector()
	now := time.Now().UTC()
	rejectExpected := scenarioDefinition{ID: "S-020", Name: "expected reject", Expectation: expectRejected()}
	fillExpected := scenarioDefinition{ID: "S-021", Name: "expected fill", Expectation: expectFilled()}
	if err := collector.registerRequest(rejectExpected, "ORD-20", now); err != nil {
		t.Fatal(err)
	}
	if err := collector.registerRequest(fillExpected, "ORD-21", now); err != nil {
		t.Fatal(err)
	}

	collector.record(certificationEvent{Kind: eventFilled, ClOrdID: "ORD-20"})
	collector.record(certificationEvent{Kind: eventFilled, ClOrdID: "ORD-21"})

	if got := collector.byScenarioID["S-020"].Status; got != scenarioFailed {
		t.Fatalf("incorrect response status = %s, want %s", got, scenarioFailed)
	}
	if got := collector.byScenarioID["S-021"].Status; got != scenarioPassed {
		t.Fatalf("independent scenario status = %s, want %s", got, scenarioPassed)
	}
}

func TestCollectorTimesOutWhenNoResponseArrives(t *testing.T) {
	collector := newCertificationCollector()
	started := time.Now().UTC()
	scenario := scenarioDefinition{ID: "S-030", Name: "silent server", Expectation: expectFilled()}
	if err := collector.registerRequest(scenario, "ORD-30", started); err != nil {
		t.Fatal(err)
	}

	collector.finalize(started.Add(defaultScenarioTimeout + time.Second))

	result := collector.byScenarioID[scenario.ID]
	if result.Status != scenarioTimedOut {
		t.Fatalf("status = %s, want %s", result.Status, scenarioTimedOut)
	}
	if len(result.Problems) == 0 {
		t.Fatal("timeout did not retain an explanation")
	}
}

func TestCollectorCorrelatesCancelRejectThroughOriginalID(t *testing.T) {
	collector := newCertificationCollector()
	now := time.Now().UTC()
	scenario := scenarioDefinition{ID: "S-040", Name: "cancel reject", Expectation: expectCancelRejected()}
	if err := collector.registerRequest(scenario, "ORD-40", now); err != nil {
		t.Fatal(err)
	}
	if err := collector.registerRequest(scenario, "CAN-40", now); err != nil {
		t.Fatal(err)
	}

	collector.record(certificationEvent{
		Kind:        eventCancelRejected,
		ClOrdID:     "CAN-40",
		OrigClOrdID: "ORD-40",
	})

	if got := collector.byScenarioID[scenario.ID].Status; got != scenarioPassed {
		t.Fatalf("status = %s, want %s", got, scenarioPassed)
	}
}
