package fix_test

import (
	"testing"

	"github.com/arass/fix-protocol-go-example/fix"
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

func TestPublicOrderTypesAreDirectlyUsable(t *testing.T) {
	params := fix.OrderParams{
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
