package main

import (
	"testing"

	"github.com/arass/fix-protocol-go-example/fix"
)

func TestClassifyExecutionReport(t *testing.T) {
	tests := []struct {
		name   string
		report fix.ExecutionReport
		want   certificationEventKind
	}{
		{name: "accepted", report: fix.ExecutionReport{ExecType: "0", OrdStatus: "0"}, want: eventAccepted},
		{name: "partial fill", report: fix.ExecutionReport{ExecType: "F", OrdStatus: "1"}, want: eventPartialFill},
		{name: "filled", report: fix.ExecutionReport{ExecType: "F", OrdStatus: "2"}, want: eventFilled},
		{name: "canceled", report: fix.ExecutionReport{ExecType: "4", OrdStatus: "4"}, want: eventCanceled},
		{name: "replaced", report: fix.ExecutionReport{ExecType: "5", OrdStatus: "0"}, want: eventReplaced},
		{name: "rejected", report: fix.ExecutionReport{ExecType: "8", OrdStatus: "8"}, want: eventRejected},
		{
			name: "downstream connection failure is not a valid business rejection",
			report: fix.ExecutionReport{
				ExecType:  "8",
				OrdStatus: "8",
				Text:      "Auto reject - connection to Rqd_Trafix_Outbound_Orders_UAT (TargetCompID = RQD_UAT) down",
			},
			want: eventInfrastructureReject,
		},
		{name: "unknown", report: fix.ExecutionReport{ExecType: "I", OrdStatus: "A"}, want: eventUnknown},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := classifyExecutionReport(test.report); got != test.want {
				t.Fatalf("classifyExecutionReport() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestFilledExpectationAllowsDirectAndPartialFills(t *testing.T) {
	expectation := expectFilled()
	for _, kind := range []certificationEventKind{eventAccepted, eventPartialFill, eventFilled} {
		if !containsEventKind(expectation.Allowed, kind) {
			t.Fatalf("filled expectation does not allow %q", kind)
		}
	}
	if !containsEventKind(expectation.Required, eventFilled) {
		t.Fatal("filled expectation does not require a final fill")
	}
}

func TestRejectedExpectationDoesNotRequireExactReason(t *testing.T) {
	expectation := expectRejected()
	if !containsEventKind(expectation.Terminal, eventRejected) {
		t.Fatal("rejected expectation does not terminate on rejection")
	}
	if len(expectation.Required) != 1 || expectation.Required[0] != eventRejected {
		t.Fatalf("rejected expectation required events = %v", expectation.Required)
	}
}
