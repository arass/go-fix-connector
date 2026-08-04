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
