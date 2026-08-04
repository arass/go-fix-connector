package main

// This file owns the certification command's inbound FIX event handling.
//
// The reusable fix package converts incoming FIX messages into typed events.
// The certification command registers these handlers so console output is a
// responsibility of the executable, not hidden behavior inside the library.
// Handlers currently log events only. They are also the intended integration
// point for the future certification result collector.

import (
	"log"

	"github.com/arass/fix-protocol-go-example/fix"
)

// newCertificationHandlers returns every inbound handler needed by the
// certification runner. The fix client invokes them on its ordered event
// dispatcher, which keeps terminal logging away from QuickFIX's receive path.
func newCertificationHandlers(collector *certificationCollector) fix.Handlers {
	return fix.Handlers{
		OnExecutionReport: func(report fix.ExecutionReport) {
			logCertificationExecutionReport(report)
			collector.record(certificationEvent{
				ReceivedAt:  report.ReceivedAt,
				Kind:        classifyExecutionReport(report),
				ClOrdID:     report.ClOrdID,
				OrigClOrdID: report.OrigClOrdID,
				OrderID:     report.OrderID,
				ExecID:      report.ExecID,
				Text:        report.Text,
			})
		},
		OnOrderCancelReject: func(reject fix.OrderCancelReject) {
			logCertificationCancelReject(reject)
			collector.record(certificationEvent{
				ReceivedAt:  reject.ReceivedAt,
				Kind:        eventCancelRejected,
				ClOrdID:     reject.ClOrdID,
				OrigClOrdID: reject.OrigClOrdID,
				OrderID:     reject.OrderID,
				Text:        reject.Text,
			})
		},
		OnSessionReject:    logCertificationSessionReject,
		OnUnhandledMessage: logCertificationUnhandledMessage,
		OnError:            logCertificationEventError,
	}
}

// logCertificationExecutionReport records both the correlation identifiers and
// the changing execution state. A scenario may receive several of these events
// as an order moves from New through partial fills to Filled.
func logCertificationExecutionReport(report fix.ExecutionReport) {
	log.Printf(
		"ExecutionReport: ClOrdID=%q OrigClOrdID=%q OrderID=%q ExecID=%q ExecType=%q OrdStatus=%q CumQty=%q LeavesQty=%q LastQty=%q AvgPx=%q Text=%q",
		report.ClOrdID,
		report.OrigClOrdID,
		report.OrderID,
		report.ExecID,
		report.ExecType,
		report.OrdStatus,
		report.CumQty,
		report.LeavesQty,
		report.LastQty,
		report.AvgPx,
		report.Text,
	)
}

// logCertificationCancelReject retains both the cancel request ID and the
// original order ID. They are required to attach an out-of-order reject to the
// correct certification scenario later.
func logCertificationCancelReject(reject fix.OrderCancelReject) {
	log.Printf(
		"OrderCancelReject: ClOrdID=%q OrigClOrdID=%q OrderID=%q OrdStatus=%q Text=%q",
		reject.ClOrdID,
		reject.OrigClOrdID,
		reject.OrderID,
		reject.OrdStatus,
		reject.Text,
	)
}

// logCertificationSessionReject records the rejected message type and sequence
// number supplied by the counterparty. Session rejects do not always carry an
// order ID, so these reference fields are important diagnostic information.
func logCertificationSessionReject(reject fix.SessionReject) {
	log.Printf(
		"SessionReject: RefSeqNum=%q RefMsgType=%q Text=%q",
		reject.RefSeqNum,
		reject.RefMsgType,
		reject.Text,
	)
}

// logCertificationUnhandledMessage keeps unexpected message types visible.
// The raw snapshot is useful during certification because a new counterparty
// response may not have a typed public event yet.
func logCertificationUnhandledMessage(event fix.UnhandledMessage) {
	log.Printf("Unhandled FIX message: MsgType=%q Raw=%q", event.MsgType, event.Raw)
}

// logCertificationEventError makes malformed messages and recovered handler
// failures observable without terminating unrelated certification scenarios.
func logCertificationEventError(err error) {
	log.Printf("FIX event error: %v", err)
}
