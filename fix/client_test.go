package fix_test

import (
	"strings"
	"testing"

	"github.com/arass/fix-protocol-go-example/fix"
	"github.com/quickfixgo/quickfix"
)

// This external-package test verifies that consumers can import the deliberately
// small public package without reaching into internal/fix.
func TestNewClientRequiresSettings(t *testing.T) {
	client, err := fix.NewClient(nil)
	if err == nil {
		t.Fatal("NewClient(nil) returned no error")
	}
	if client != nil {
		t.Fatal("NewClient(nil) returned a client")
	}
}

func TestNewClientRejectsMultipleSessions(t *testing.T) {
	settings, err := quickfix.ParseSettings(strings.NewReader(`[DEFAULT]
ConnectionType=initiator
ReconnectInterval=60
HeartBtInt=30
StartTime=00:00:00
EndTime=00:00:00

[SESSION]
BeginString=FIX.4.4
SenderCompID=SENDER-1
TargetCompID=TARGET
SocketConnectHost=127.0.0.1
SocketConnectPort=5001

[SESSION]
BeginString=FIX.4.4
SenderCompID=SENDER-2
TargetCompID=TARGET
SocketConnectHost=127.0.0.1
SocketConnectPort=5002
`))
	if err != nil {
		t.Fatalf("ParseSettings returned an error: %v", err)
	}

	client, err := fix.NewClient(settings)
	if err == nil {
		t.Fatal("NewClient returned no error for multiple sessions")
	}
	if client != nil {
		t.Fatal("NewClient returned a client for multiple sessions")
	}
}

func TestPublicOrderTypesAreDirectlyUsable(t *testing.T) {
	params := fix.OrderParams{
		ClOrdID: "ORD-1",
		Account: "ACCOUNT-1",
		Symbol:  "AAPL",
		Side:    fix.SideBuy,
		Qty:     "1",
		OrdType: fix.OrdTypeMarket,
		TIF:     fix.TimeInForceDay,
	}

	if params.Symbol != "AAPL" {
		t.Fatalf("unexpected symbol: %q", params.Symbol)
	}
}
