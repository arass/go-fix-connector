package fix

import (
	"errors"
	"testing"

	internalfix "github.com/arass/fix-protocol-go-example/internal/fix"
)

func TestSendOrderBeforeLogonFails(t *testing.T) {
	client := &Client{
		application: internalfix.NewApplication(),
		started:     true,
	}

	ref, err := client.SendOrder(OrderParams{
		ClOrdID: "ORD-1",
		Account: "ACCOUNT-1",
		Symbol:  "AAPL",
		Side:    SideBuy,
		Qty:     "1",
		OrdType: OrdTypeMarket,
	})
	if !errors.Is(err, ErrNotLoggedOn) {
		t.Fatalf("SendOrder error = %v; want ErrNotLoggedOn", err)
	}
	if ref.ClOrdID != "" {
		t.Fatalf("SendOrder returned an ID before logon: %q", ref.ClOrdID)
	}
}
