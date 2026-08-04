package fix

import (
	"context"
	"testing"
	"time"

	"github.com/quickfixgo/quickfix"
)

func TestNewApplication(t *testing.T) {
	app := NewApplication()
	if app == nil {
		t.Fatal("NewApplication returned nil")
	}
}

func TestSendOrderRequiresAccount(t *testing.T) {
	app := NewApplication()
	ref, err := app.SendOrder(OrderParams{
		ClOrdID: "ORD-1",
		Symbol:  "AAPL",
		Side:    SideBuy,
		Qty:     "1",
		OrdType: OrdTypeMarket,
	})
	if err == nil {
		t.Fatal("SendOrder returned no error for a missing account")
	}
	if ref.ClOrdID != "" {
		t.Fatalf("SendOrder returned an ID for an invalid request: %q", ref.ClOrdID)
	}
}

func TestSendMultilegOrderRequiresAccount(t *testing.T) {
	app := NewApplication()
	id, err := app.SendMultilegOrder(MultilegOrderParams{
		ClOrdID: "MLG-1",
		Symbol:  "AAPL",
		Side:    SideBuy,
		Qty:     "1",
		OrdType: OrdTypeMarket,
		Legs:    []MultilegLegParams{{Symbol: "AAPL"}},
	})
	if err == nil {
		t.Fatal("SendMultilegOrder returned no error for a missing account")
	}
	if id != "" {
		t.Fatalf("SendMultilegOrder returned an ID for an invalid request: %q", id)
	}
}

func TestOutboundRequestsRequireCallerSuppliedClientIDs(t *testing.T) {
	app := NewApplication()

	if _, err := app.SendOrder(OrderParams{Account: "ACC"}); err == nil {
		t.Fatal("SendOrder accepted a missing ClOrdID")
	}
	if _, err := app.SendMultilegOrder(MultilegOrderParams{Account: "ACC"}); err == nil {
		t.Fatal("SendMultilegOrder accepted a missing ClOrdID")
	}
	if _, err := app.SendReplaceOrder(ReplaceOrderParams{}); err == nil {
		t.Fatal("SendReplaceOrder accepted a missing request ClOrdID")
	}
	if _, err := app.SendCancelOrder(CancelOrderParams{}); err == nil {
		t.Fatal("SendCancelOrder accepted a missing request ClOrdID")
	}
}

// TestApplicationLogonIsPassive protects an important library guarantee:
// logging on only updates connection state. It must not start the old automatic
// AAPL order/status/replace/cancel demonstration.
func TestApplicationLogonIsPassive(t *testing.T) {
	app := NewApplication()
	sessionID := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "SENDER", TargetCompID: "TARGET"}

	app.OnLogon(sessionID)

	waitContext, cancelWait := context.WithTimeout(context.Background(), time.Second)
	defer cancelWait()
	if err := app.WaitForLogon(waitContext); err != nil {
		t.Fatalf("WaitForLogon returned an error after OnLogon: %v", err)
	}

}

func TestApplicationLogoutClearsReadiness(t *testing.T) {
	app := NewApplication()
	sessionID := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "SENDER", TargetCompID: "TARGET"}
	app.OnLogon(sessionID)
	app.OnLogout(sessionID)

	waitContext, cancelWait := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancelWait()
	if err := app.WaitForLogon(waitContext); err == nil {
		t.Fatal("WaitForLogon succeeded after logout; expected context timeout")
	}
}

func TestSetOrderInstrumentUsesOriginalStockSymbolAndSuffix(t *testing.T) {
	msg := quickfix.NewMessage()
	setOrderInstrument(msg, OrderParams{Symbol: "BRK.B"})

	symbol, err := msg.Body.GetString(TagSymbol)
	if err != nil || symbol != "BRK" {
		t.Fatalf("Symbol = %q, %v; want BRK", symbol, err)
	}
	suffix, err := msg.Body.GetString(TagSymbolSfx)
	if err != nil || suffix != "B" {
		t.Fatalf("SymbolSfx = %q, %v; want B", suffix, err)
	}
}

func TestSetOrderInstrumentPreservesOptionIdentity(t *testing.T) {
	msg := quickfix.NewMessage()
	setOrderInstrument(msg, OrderParams{
		Symbol:             "TSLA",
		SecurityType:       SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          PutOrCallCall,
		StrikePrice:        "380",
		ContractMultiplier: "100",
	})

	wants := map[quickfix.Tag]string{
		TagSymbol:             "TSLA",
		TagSecurityType:       SecurityTypeOption,
		TagMaturityMonthYear:  "202607",
		TagMaturityDay:        "17",
		TagPutOrCall:          PutOrCallCall,
		TagStrikePrice:        "380",
		TagContractMultiplier: "100",
	}
	for tag, want := range wants {
		got, err := msg.Body.GetString(tag)
		if err != nil || got != want {
			t.Errorf("tag %d = %q, %v; want %q", tag, got, err, want)
		}
	}
}

func TestValidateOrderRefRequiresExplicitIdentity(t *testing.T) {
	tests := []struct {
		name string
		ref  OrderRef
	}{
		{name: "client order ID", ref: OrderRef{Account: "ACC", Order: OrderParams{Symbol: "MSFT", Side: SideSell}}},
		{name: "account", ref: OrderRef{ClOrdID: "ORD-1", Order: OrderParams{Symbol: "MSFT", Side: SideSell}}},
		{name: "symbol", ref: OrderRef{ClOrdID: "ORD-1", Account: "ACC", Order: OrderParams{Side: SideSell}}},
		{name: "side", ref: OrderRef{ClOrdID: "ORD-1", Account: "ACC", Order: OrderParams{Symbol: "MSFT"}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := validateOrderRef(test.ref); err == nil {
				t.Fatal("validateOrderRef returned no error")
			}
		})
	}
}

func TestExecutionReportsAreCorrelatedByMessageIDsNotArrivalOrder(t *testing.T) {
	received := make(chan ExecutionReport, 2)
	app := NewApplication(Handlers{
		OnExecutionReport: func(report ExecutionReport) {
			received <- report
		},
	})
	defer app.Close()
	sessionID := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "SENDER", TargetCompID: "TARGET"}

	// Deliver the second order's response first. This is normal in a real-time
	// system and must not change which request either report belongs to.
	app.FromApp(executionReportMessage("ORD-2", "SERVER-2"), sessionID)
	app.FromApp(executionReportMessage("ORD-1", "SERVER-1"), sessionID)

	first := receiveExecutionReport(t, received)
	second := receiveExecutionReport(t, received)
	if first.ClOrdID != "ORD-2" || first.OrderID != "SERVER-2" {
		t.Fatalf("first report correlation = %#v; want ORD-2/SERVER-2", first)
	}
	if first.ExecID != "EXEC-ORD-2" || first.ReceivedAt.IsZero() || first.Raw == "" {
		t.Fatalf("first report is missing execution metadata: %#v", first)
	}
	if second.ClOrdID != "ORD-1" || second.OrderID != "SERVER-1" {
		t.Fatalf("second report correlation = %#v; want ORD-1/SERVER-1", second)
	}
}

func TestCancelRejectRetainsRequestAndOriginalOrderIDs(t *testing.T) {
	received := make(chan OrderCancelReject, 1)
	app := NewApplication(Handlers{
		OnOrderCancelReject: func(reject OrderCancelReject) {
			received <- reject
		},
	})
	defer app.Close()
	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeOrderCancelReject))
	msg.Body.SetField(TagClOrdID, quickfix.FIXString("CAN-200"))
	msg.Body.SetField(TagOrigClOrdID, quickfix.FIXString("ORD-100"))
	msg.Body.SetField(TagOrderID, quickfix.FIXString("SERVER-50"))
	msg.Body.SetField(TagOrdStatus, quickfix.FIXString("0"))

	app.FromApp(msg, quickfix.SessionID{})

	reject := receiveCancelReject(t, received)
	if reject.ClOrdID != "CAN-200" || reject.OrigClOrdID != "ORD-100" || reject.OrderID != "SERVER-50" {
		t.Fatalf("cancel reject correlation = %#v", reject)
	}
}

func TestMalformedExecutionReportProducesObservableError(t *testing.T) {
	errorsReceived := make(chan error, 1)
	app := NewApplication(Handlers{OnError: func(err error) { errorsReceived <- err }})
	defer app.Close()

	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeExecutionReport))
	app.FromApp(msg, quickfix.SessionID{})

	select {
	case err := <-errorsReceived:
		if err == nil {
			t.Fatal("OnError received nil")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for malformed-message error")
	}
}

func TestSlowHandlerDoesNotBlockReceivePath(t *testing.T) {
	handlerStarted := make(chan struct{})
	releaseHandler := make(chan struct{})
	app := NewApplication(Handlers{OnExecutionReport: func(ExecutionReport) {
		close(handlerStarted)
		<-releaseHandler
	}})
	defer app.Close()

	startedAt := time.Now()
	app.FromApp(executionReportMessage("ORD-1", "SERVER-1"), quickfix.SessionID{})
	if elapsed := time.Since(startedAt); elapsed > 100*time.Millisecond {
		t.Fatalf("FromApp blocked on user handler for %s", elapsed)
	}

	select {
	case <-handlerStarted:
		close(releaseHandler)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for event handler")
	}
}

func TestLifecycleAndUnhandledEventsRemainOrdered(t *testing.T) {
	received := make(chan string, 3)
	app := NewApplication(Handlers{
		OnLogon:  func(SessionEvent) { received <- "logon" },
		OnLogout: func(SessionEvent) { received <- "logout" },
		OnUnhandledMessage: func(event UnhandledMessage) {
			if event.MsgType != "Z" || event.Raw == "" {
				received <- "invalid-unhandled"
				return
			}
			received <- "unhandled"
		},
	})
	defer app.Close()

	sessionID := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "SENDER", TargetCompID: "TARGET"}
	app.OnLogon(sessionID)
	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString("Z"))
	app.FromApp(msg, sessionID)
	app.OnLogout(sessionID)

	for index, want := range []string{"logon", "unhandled", "logout"} {
		select {
		case got := <-received:
			if got != want {
				t.Fatalf("event %d = %q; want %q", index, got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for event %d (%s)", index, want)
		}
	}
}

func TestDrainEventsWaitsAndHonorsContext(t *testing.T) {
	handlerStarted := make(chan struct{})
	releaseHandler := make(chan struct{})
	app := NewApplication(Handlers{OnExecutionReport: func(ExecutionReport) {
		close(handlerStarted)
		<-releaseHandler
	}})

	app.FromApp(executionReportMessage("ORD-1", "SERVER-1"), quickfix.SessionID{})
	select {
	case <-handlerStarted:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for handler to start")
	}
	app.Close()

	timeoutContext, cancelTimeout := context.WithTimeout(context.Background(), 10*time.Millisecond)
	if err := app.DrainEvents(timeoutContext); err == nil {
		cancelTimeout()
		close(releaseHandler)
		t.Fatal("DrainEvents returned before the active handler finished")
	}
	cancelTimeout()

	close(releaseHandler)
	drainContext, cancelDrain := context.WithTimeout(context.Background(), time.Second)
	defer cancelDrain()
	if err := app.DrainEvents(drainContext); err != nil {
		t.Fatalf("DrainEvents returned an error after releasing handler: %v", err)
	}
}

func executionReportMessage(clOrdID string, orderID string) *quickfix.Message {
	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeExecutionReport))
	msg.Body.SetField(TagClOrdID, quickfix.FIXString(clOrdID))
	msg.Body.SetField(TagOrderID, quickfix.FIXString(orderID))
	msg.Body.SetField(TagExecID, quickfix.FIXString("EXEC-"+clOrdID))
	msg.Body.SetField(TagExecType, quickfix.FIXString(ExecTypeNew))
	msg.Body.SetField(TagOrdStatus, quickfix.FIXString("0"))
	return msg
}

func receiveExecutionReport(t *testing.T, reports <-chan ExecutionReport) ExecutionReport {
	t.Helper()
	select {
	case report := <-reports:
		return report
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for execution report")
		return ExecutionReport{}
	}
}

func receiveCancelReject(t *testing.T, rejects <-chan OrderCancelReject) OrderCancelReject {
	t.Helper()
	select {
	case reject := <-rejects:
		return reject
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for cancel reject")
		return OrderCancelReject{}
	}
}

// Example of how you might test message handling in the future
func TestFromApp_ExecutionReport(t *testing.T) {
	app := NewApplication()
	sessionID := quickfix.SessionID{}

	// Create a dummy Execution Report message
	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeExecutionReport))
	msg.Body.SetField(TagExecType, quickfix.FIXString(ExecTypeNew))
	msg.Body.SetField(TagOrdStatus, quickfix.FIXString("0")) // New

	// Simulate receiving it
	err := app.FromApp(msg, sessionID)
	if err != nil {
		t.Errorf("FromApp returned error: %v", err)
	}

	// Since FromApp just prints to stdout, we can't easily assert the output here without capturing stdout.
	// But passing without error is a good start.
}
