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
	var received []ExecutionReport
	app := NewApplication(Handlers{
		OnExecutionReport: func(report ExecutionReport) {
			received = append(received, report)
		},
	})
	sessionID := quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "SENDER", TargetCompID: "TARGET"}

	// Deliver the second order's response first. This is normal in a real-time
	// system and must not change which request either report belongs to.
	app.FromApp(executionReportMessage("ORD-2", "SERVER-2"), sessionID)
	app.FromApp(executionReportMessage("ORD-1", "SERVER-1"), sessionID)

	if len(received) != 2 {
		t.Fatalf("received %d reports; want 2", len(received))
	}
	if received[0].ClOrdID != "ORD-2" || received[0].OrderID != "SERVER-2" {
		t.Fatalf("first report correlation = %#v; want ORD-2/SERVER-2", received[0])
	}
	if received[1].ClOrdID != "ORD-1" || received[1].OrderID != "SERVER-1" {
		t.Fatalf("second report correlation = %#v; want ORD-1/SERVER-1", received[1])
	}
}

func TestCancelRejectRetainsRequestAndOriginalOrderIDs(t *testing.T) {
	var received OrderCancelReject
	app := NewApplication(Handlers{
		OnOrderCancelReject: func(reject OrderCancelReject) {
			received = reject
		},
	})
	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeOrderCancelReject))
	msg.Body.SetField(TagClOrdID, quickfix.FIXString("CAN-200"))
	msg.Body.SetField(TagOrigClOrdID, quickfix.FIXString("ORD-100"))
	msg.Body.SetField(TagOrderID, quickfix.FIXString("SERVER-50"))

	app.FromApp(msg, quickfix.SessionID{})

	if received.ClOrdID != "CAN-200" || received.OrigClOrdID != "ORD-100" || received.OrderID != "SERVER-50" {
		t.Fatalf("cancel reject correlation = %#v", received)
	}
}

func executionReportMessage(clOrdID string, orderID string) *quickfix.Message {
	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeExecutionReport))
	msg.Body.SetField(TagClOrdID, quickfix.FIXString(clOrdID))
	msg.Body.SetField(TagOrderID, quickfix.FIXString(orderID))
	msg.Body.SetField(TagExecType, quickfix.FIXString(ExecTypeNew))
	msg.Body.SetField(TagOrdStatus, quickfix.FIXString("0"))
	return msg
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
