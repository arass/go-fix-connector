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

	if got := app.getLastClOrdID(); got != "" {
		t.Fatalf("OnLogon unexpectedly created an order ID %q", got)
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
