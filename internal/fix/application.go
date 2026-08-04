package fix

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quickfixgo/quickfix"
)

// -----------------------------------------------------------------------------
// APPLICATION LOGIC
// -----------------------------------------------------------------------------

// Application is our custom struct that implements the quickfix.Application interface.
// The FIX engine will call methods on this struct when events happen.
type Application struct {
	mu          sync.RWMutex
	sessionID   quickfix.SessionID // Stores the ID of the current connection.
	lastClOrdID string             // Stores the ID of the last order sent by the legacy follow-up methods.
	loggedOn    bool
	stateChange chan struct{}
}

// NewApplication creates a new instance of our FIX application logic.
func NewApplication() *Application {
	return &Application{
		stateChange: make(chan struct{}),
	}
}

// OnCreate is called when a FIX session is created (before connecting).
// We use this to save the SessionID for later use.
func (a *Application) OnCreate(sessionID quickfix.SessionID) {
	a.mu.Lock()
	a.sessionID = sessionID
	a.mu.Unlock()
	log.Printf("Setup: Session created for %s", sessionID)
}

// OnLogon is called when we successfully connect and authenticate with the server.
// This is where we start our business logic (sending orders).
func (a *Application) OnLogon(sessionID quickfix.SessionID) {
	log.Printf("Connection: Logged On to %s", sessionID)
	a.setConnectionState(sessionID, true)
}

// OnLogout is called when we disconnect from the server.
func (a *Application) OnLogout(sessionID quickfix.SessionID) {
	a.setConnectionState(sessionID, false)
	log.Printf("Connection: Logged Out from %s", sessionID)
}

// WaitForLogon blocks until the FIX engine reports a successful logon or the
// caller's context is canceled. It is used by the small public API package.
func (a *Application) WaitForLogon(ctx context.Context) error {
	for {
		a.mu.RLock()
		if a.loggedOn {
			a.mu.RUnlock()
			return nil
		}
		stateChange := a.stateChange
		a.mu.RUnlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stateChange:
		}
	}
}

// setConnectionState updates readiness and wakes every waiter. A fresh channel
// is installed for the next state transition before the old one is closed.
func (a *Application) setConnectionState(sessionID quickfix.SessionID, loggedOn bool) {
	a.mu.Lock()
	a.sessionID = sessionID
	a.loggedOn = loggedOn
	previous := a.stateChange
	a.stateChange = make(chan struct{})
	a.mu.Unlock()
	close(previous)
}

func (a *Application) currentSessionID() quickfix.SessionID {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.sessionID
}

func (a *Application) setLastClOrdID(clOrdID string) {
	a.mu.Lock()
	a.lastClOrdID = clOrdID
	a.mu.Unlock()
}

func (a *Application) getLastClOrdID() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.lastClOrdID
}

// ToAdmin is called before sending an administrative message (Logon, Heartbeat).
// You can use this to add Username/Password to the Logon message if needed.
func (a *Application) ToAdmin(msg *quickfix.Message, sessionID quickfix.SessionID) {
	msgType, err := msg.Header.GetString(TagMsgType)

	// If it's a Logon message (MsgType="A"), we log it.
	if err == nil && msgType == MsgTypeLogon {
		log.Printf("Admin: Sending Logon message...")
	}
}

// ToApp is called before sending an application message (like an Order).
// It's a last chance to modify the message or log it.
func (a *Application) ToApp(msg *quickfix.Message, sessionID quickfix.SessionID) error {
	log.Printf("Outbound: Sending Application Message: %s", msg.String())
	return nil
}

// FromAdmin is called when we receive an administrative message (Heartbeat, Logon confirmation).
func (a *Application) FromAdmin(msg *quickfix.Message, sessionID quickfix.SessionID) quickfix.MessageRejectError {
	// 1. Get the Message Type to decide how to handle it
	msgType, err := msg.Header.GetString(TagMsgType)
	if err != nil {
		return nil
	}

	// 2. Switch based on the message type
	switch msgType {
	case MsgTypeReject:
		// Tag 35 = 3: The server is rejecting a session-level message (like an unauthorized order)
		printReject(msg)
	case MsgTypeHeartBeat:
		// Tag 35 = 0: Heartbeat. We do nothing and don't log it to avoid clutter.
		return nil
	default:
		log.Printf("Admin: Received Admin Message: %s", msg.String())
	}
	return nil
}

// FromApp is called when we receive a business message (ExecutionReport, etc.).
// This is the core handler for incoming data.
func (a *Application) FromApp(msg *quickfix.Message, sessionID quickfix.SessionID) quickfix.MessageRejectError {
	// 1. Get the Message Type to decide how to handle it
	msgType, err := msg.Header.GetString(TagMsgType)
	if err != nil {
		log.Printf("Error: Could not read MsgType")
		return nil
	}

	// 2. Switch based on the message type
	switch msgType {
	case MsgTypeExecutionReport:
		// Tag 35 = 8: The server is updating us on an order
		printExecutionReport(msg)
	case MsgTypeOrderCancelReject:
		// Tag 35 = 9: The server rejected a cancel request
		printOrderCancelReject(msg)
	default:
		// Any other message we don't explicitly handle
		log.Printf("Info: Received generic message: %s", msg.String())
	}
	return nil
}

// OrderParams is a helper struct to avoid long parameter lists in SendOrder
type OrderParams struct {
	Symbol string

	// Options-Specific
	SecurityType       string // Tag 167
	MaturityMonthYear  string // Tag 200 (YYYYMM)
	MaturityDay        string // Tag 205 (DD)
	PutOrCall          string // Tag 201 (0=Put, 1=Call)
	StrikePrice        string // Tag 202
	ContractMultiplier string // Tag 231
	OpenClose          string // Tag 77

	Side         string
	Qty          string
	OrdType      string
	LimitPrice   string
	StopPrice    string
	TIF          string
	ExecInst     string
	SettlTyp     string
	IsFractional bool
	Notional     string
	TradingSes   string // Tag 336
}

// MultilegOrderParams describes one multi-leg order, such as a vertical spread
// or a stock-and-option combination. It keeps the same simple style as
// OrderParams, but it has a slice of legs because one FIX message carries
// several related instruments.
type MultilegOrderParams struct {
	Symbol       string // Top-level strategy symbol, usually the shared underlying symbol
	SecurityType string // Top-level security type; defaults to MLEG for multi-leg orders
	Side         string // Top-level net side: Buy for debit orders, Sell for credit orders
	Qty          string // Top-level strategy quantity, commonly "1" for one package
	OrdType      string // Market or Limit for the package
	Price        string // Signed net package price: positive debit, negative credit, or zero for even
	TIF          string // Time in force for the package
	TradingSes   string // RQD trading session tag, when needed
	Text         string // Human-readable label for logs and downstream OMS screens
	Legs         []MultilegLegParams
}

// MultilegLegParams describes one leg inside a multi-leg order. Option legs use
// SecurityType=OPT plus maturity/strike/CFI values. Equity legs use
// SecurityType=CS and only need symbol, side, quantity, and ratio.
type MultilegLegParams struct {
	LegRefID           string // Short label such as BTO-250C to help identify the leg
	Symbol             string // Leg symbol, usually the underlying symbol
	SecurityType       string // OPT for option legs, CS for common stock legs
	CFICode            string // OC for call, OP for put; blank for stock legs
	MaturityMonthYear  string // Option expiration month, YYYYMM
	MaturityDate       string // Option expiration date, YYYYMMDD
	StrikePrice        string // Option strike price
	ContractMultiplier string // Usually 100 for listed equity options
	RatioQty           string // Relative package ratio, such as 1 or 100
	Qty                string // Actual leg quantity, such as 1 contract or 100 shares
	Side               string // Buy or Sell for this leg
	PositionEffect     string // O for open, C for close
	Price              string // Optional individual leg price
}

// SendOrder constructs and sends a "New Order Single" message to the server.
func (a *Application) SendOrder(p OrderParams) string {
	// 1. Create a new empty message
	msg := quickfix.NewMessage()

	// 2. Set the Header fields (Required)
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeNewOrderSingle))

	// 3. Set the Body fields

	account := os.Getenv("ACCOUNT_NUMBER")
	if account == "" {
		account = "FIX-TEST-ACCOUNT-1"
	}
	msg.Body.SetField(TagAccount, quickfix.FIXString(account))

	// Most orders are marked as Agency (Tag 47=A).
	// RQD asked us to omit Tag 47 entirely for options orders, so we only set
	// it when this is not an options order.
	if p.SecurityType != SecurityTypeOption {
		msg.Body.SetField(TagRule80A, quickfix.FIXString(Rule80AAgency))
	}

	clOrdID := fmt.Sprintf("ORD-%d", time.Now().UnixNano())
	msg.Body.SetField(TagClOrdID, quickfix.FIXString(clOrdID))
	a.setLastClOrdID(clOrdID)

	// Symbology handling for suffixes, e.g. BRK.B
	symbol, symbolSfx, hasSfx := strings.Cut(p.Symbol, ".")

	msg.Body.SetField(TagSymbol, quickfix.FIXString(symbol))

	if hasSfx && symbolSfx != "" {
		msg.Body.SetField(TagSymbolSfx, quickfix.FIXString(symbolSfx))
	}

	// Options Specific Fields
	if p.SecurityType != "" {
		msg.Body.SetField(TagSecurityType, quickfix.FIXString(p.SecurityType))
		if p.MaturityMonthYear != "" {
			msg.Body.SetField(TagMaturityMonthYear, quickfix.FIXString(p.MaturityMonthYear))
		}
		if p.MaturityDay != "" {
			msg.Body.SetField(TagMaturityDay, quickfix.FIXString(p.MaturityDay))
		}
		if p.PutOrCall != "" {
			msg.Body.SetField(TagPutOrCall, quickfix.FIXString(p.PutOrCall))
		}
		if p.StrikePrice != "" {
			msg.Body.SetField(TagStrikePrice, quickfix.FIXString(p.StrikePrice))
		}
		if p.ContractMultiplier != "" {
			msg.Body.SetField(TagContractMultiplier, quickfix.FIXString(p.ContractMultiplier))
		}
		// OpenClose (Tag 77) - Defaults to OpenCloseOpen if not provided
		if p.OpenClose != "" {
			msg.Body.SetField(TagOpenClose, quickfix.FIXString(p.OpenClose))
		}

	} else {
		// This is an RQD specific thing. May need it removed for other counterparties.
		if p.TradingSes != "" {
			msg.Body.SetField(TagTradingSessionID, quickfix.FIXString(p.TradingSes))
		}
	}

	msg.Body.SetField(TagSide, quickfix.FIXString(p.Side))
	// Standardized format for TransactTime
	msg.Body.SetField(TagTransactTime, quickfix.FIXString(time.Now().Format("20060102-15:04:05.000")))

	// Handling Quantity vs Notional
	if p.Notional != "" {
		msg.Body.SetField(TagCashOrderQty, quickfix.FIXString(p.Notional))
	} else {
		msg.Body.SetField(TagOrderQty, quickfix.FIXString(p.Qty))
	}

	msg.Body.SetField(TagOrdType, quickfix.FIXString(p.OrdType))

	if p.LimitPrice != "" {
		msg.Body.SetField(TagPrice, quickfix.FIXString(p.LimitPrice))
	}

	if p.StopPrice != "" {
		msg.Body.SetField(TagStopPx, quickfix.FIXString(p.StopPrice))
	}

	if p.TIF != "" {
		msg.Body.SetField(TagTimeInForce, quickfix.FIXString(p.TIF))
	}

	if p.ExecInst != "" {
		msg.Body.SetField(TagExecInst, quickfix.FIXString(p.ExecInst))
	}

	if p.SettlTyp != "" {
		msg.Body.SetField(TagSettlmntTyp, quickfix.FIXString(p.SettlTyp))
	}

	if p.IsFractional {
		msg.Header.SetField(TagTargetSubID, quickfix.FIXString("FRAC"))
		// Raptor-specific fractional quantity tag
		msg.Header.SetField(TagTargetRaptorFractional, quickfix.FIXString(p.Qty))
		// Round the qty up for Tag 38 if fractional, as Tag 38 expects integer for standard FIX
		if qtyFloat, err := strconv.ParseFloat(p.Qty, 64); err == nil {
			roundedQty := math.Ceil(qtyFloat)
			msg.Body.SetField(TagOrderQty, quickfix.FIXString(fmt.Sprintf("%.0f", roundedQty)))
		}
	}

	// Special handling for Sell Short (Side=5)
	if p.Side == SideSellShort {
		msg.Body.SetField(TagLocateReqd, quickfix.FIXString("N"))
		msg.Body.SetField(TagLocateID, quickfix.FIXString("LOCATE-ID-123"))
	}

	// 4. Send the message to the session
	log.Printf("Action: Sending New Order Single (ID: %s, Symbol: %s, Side: %s, Type: %s)...", clOrdID, p.Symbol, p.Side, p.OrdType)
	err := quickfix.SendToTarget(msg, a.currentSessionID())
	if err != nil {
		log.Printf("Error: Failed to send order: %s", err)
	}
	return clOrdID
}

// SendMultilegOrder constructs and sends a FIX 4.4 NewOrderMultileg message.
// This is used for strategies where the OMS should treat multiple legs as one
// tied package, such as vertical spreads, covered calls, rolls, and married puts.
func (a *Application) SendMultilegOrder(p MultilegOrderParams) string {
	if len(p.Legs) == 0 {
		log.Printf("Action: No legs provided for multi-leg order.")
		return ""
	}

	// 1. Create a new empty message and mark it as NewOrderMultileg (35=AB).
	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeNewOrderMultileg))

	// 2. Add top-level fields that describe the whole package.
	account := os.Getenv("ACCOUNT_NUMBER")
	if account == "" {
		account = "FIX-TEST-ACCOUNT-1"
	}
	msg.Body.SetField(TagAccount, quickfix.FIXString(account))

	clOrdID := fmt.Sprintf("MLG-%d", time.Now().UnixNano())
	msg.Body.SetField(TagClOrdID, quickfix.FIXString(clOrdID))
	a.setLastClOrdID(clOrdID)

	msg.Body.SetField(TagSymbol, quickfix.FIXString(p.Symbol))
	if p.SecurityType != "" {
		msg.Body.SetField(TagSecurityType, quickfix.FIXString(p.SecurityType))
	} else {
		msg.Body.SetField(TagSecurityType, quickfix.FIXString(SecurityTypeMultileg))
	}
	msg.Body.SetField(TagSide, quickfix.FIXString(p.Side))
	msg.Body.SetField(TagTransactTime, quickfix.FIXString(time.Now().Format("20060102-15:04:05.000")))
	msg.Body.SetField(TagOrderQty, quickfix.FIXString(p.Qty))
	msg.Body.SetField(TagOrdType, quickfix.FIXString(p.OrdType))

	if p.Price != "" {
		msg.Body.SetField(TagPrice, quickfix.FIXString(p.Price))
	}
	if p.TIF != "" {
		msg.Body.SetField(TagTimeInForce, quickfix.FIXString(p.TIF))
	}
	// no 336 on any Options orders (for RQD)
	//if p.TradingSes != "" {
	//	msg.Body.SetField(TagTradingSessionID, quickfix.FIXString(p.TradingSes))
	//}
	if p.Text != "" {
		msg.Body.SetField(TagText, quickfix.FIXString(p.Text))
	}

	// 3. Add the NoLegs repeating group. The template controls the order that
	// quickfixgo writes fields inside each leg.
	legs := quickfix.NewRepeatingGroup(
		TagNoLegs,
		quickfix.GroupTemplate{
			quickfix.GroupElement(TagLegSymbol),
			quickfix.GroupElement(TagLegSecurityType),
			quickfix.GroupElement(TagLegCFICode),
			quickfix.GroupElement(TagLegMaturityMonthYear),
			quickfix.GroupElement(TagLegMaturityDate),
			quickfix.GroupElement(TagLegStrikePrice),
			quickfix.GroupElement(TagLegContractMultiplier),
			quickfix.GroupElement(TagLegRatioQty),
			quickfix.GroupElement(TagLegSide),
			quickfix.GroupElement(TagLegQty),
			quickfix.GroupElement(TagLegPositionEffect),
			quickfix.GroupElement(TagLegRefID),
			quickfix.GroupElement(TagLegPrice),
		},
	)

	for _, legParams := range p.Legs {
		leg := legs.Add()
		leg.SetField(TagLegSymbol, quickfix.FIXString(legParams.Symbol))
		leg.SetField(TagLegSecurityType, quickfix.FIXString(legParams.SecurityType))

		if legParams.CFICode != "" {
			leg.SetField(TagLegCFICode, quickfix.FIXString(legParams.CFICode))
		}
		if legParams.MaturityMonthYear != "" {
			leg.SetField(TagLegMaturityMonthYear, quickfix.FIXString(legParams.MaturityMonthYear))
		}
		if legParams.MaturityDate != "" {
			leg.SetField(TagLegMaturityDate, quickfix.FIXString(legParams.MaturityDate))
		}
		if legParams.StrikePrice != "" {
			leg.SetField(TagLegStrikePrice, quickfix.FIXString(legParams.StrikePrice))
		}
		if legParams.ContractMultiplier != "" {
			leg.SetField(TagLegContractMultiplier, quickfix.FIXString(legParams.ContractMultiplier))
		}
		if legParams.RatioQty != "" {
			leg.SetField(TagLegRatioQty, quickfix.FIXString(legParams.RatioQty))
		}
		if legParams.Side != "" {
			leg.SetField(TagLegSide, quickfix.FIXString(legParams.Side))
		}
		if legParams.Qty != "" {
			leg.SetField(TagLegQty, quickfix.FIXString(legParams.Qty))
		}
		if legParams.PositionEffect != "" {
			leg.SetField(TagLegPositionEffect, quickfix.FIXString(legParams.PositionEffect))
		}
		if legParams.LegRefID != "" {
			leg.SetField(TagLegRefID, quickfix.FIXString(legParams.LegRefID))
		}
		if legParams.Price != "" {
			leg.SetField(TagLegPrice, quickfix.FIXString(legParams.Price))
		}
	}
	msg.Body.SetGroup(legs)

	log.Printf("Action: Sending New Order Multileg (ID: %s, Symbol: %s, Legs: %d, Type: %s)...", clOrdID, p.Symbol, len(p.Legs), p.OrdType)
	err := quickfix.SendToTarget(msg, a.currentSessionID())
	if err != nil {
		log.Printf("Error: Failed to send multi-leg order: %s", err)
	}
	return clOrdID
}

// SendOrderStatusRequest constructs and sends an "Order Status Request" message.
func (a *Application) SendOrderStatusRequest() {
	lastClOrdID := a.getLastClOrdID()
	if lastClOrdID == "" {
		log.Printf("Action: No previous order to check status for.")
		return
	}

	// 1. Create a new empty message
	msg := quickfix.NewMessage()

	// 2. Set the Header fields
	//    MsgType 'H' tells the server this is an Order Status Request
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeOrderStatusRequest))

	// 3. Set the Body fields

	// ClOrdID: The ID of the order we want to check
	msg.Body.SetField(TagClOrdID, quickfix.FIXString(lastClOrdID))

	// Side: Must match the original order
	msg.Body.SetField(TagSide, quickfix.FIXString(SideBuy))

	// Symbol: Must match the original order
	msg.Body.SetField(TagSymbol, quickfix.FIXString("AAPL")) //todo fix hardcode

	// 4. Send the message
	log.Printf("Action: Sending Order Status Request (ID: %s)...", lastClOrdID)
	err := quickfix.SendToTarget(msg, a.currentSessionID())
	if err != nil {
		log.Printf("Error: Failed to send status request: %s", err)
	}
}

// SendReplaceOrder constructs and sends an "Order Cancel/Replace Request" message.
func (a *Application) SendReplaceOrder(qty string, ordType string, price string) {
	lastClOrdID := a.getLastClOrdID()
	if lastClOrdID == "" {
		log.Printf("Action: No previous order to replace.")
		return
	}

	// 1. Create a new empty message
	msg := quickfix.NewMessage()

	// 2. Set the Header fields
	//    MsgType 'G' tells the server this is an Order Cancel/Replace Request
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeOrderReplaceRequest))

	// 3. Set the Body fields

	// OrigClOrdID: The ID of the order we want to replace
	msg.Body.SetField(TagOrigClOrdID, quickfix.FIXString(lastClOrdID))

	// ClOrdID: A NEW unique ID for the replace request itself
	replaceClOrdID := fmt.Sprintf("REPL-%d", time.Now().UnixNano())
	msg.Body.SetField(TagClOrdID, quickfix.FIXString(replaceClOrdID))

	// Account: Same account
	account := os.Getenv("ACCOUNT_NUMBER")
	if account == "" {
		account = "FIX-TEST-ACCOUNT-1"
	}
	msg.Body.SetField(TagAccount, quickfix.FIXString(account))

	// All replaces marked as Agency (Tag 47=A)
	msg.Body.SetField(TagRule80A, quickfix.FIXString(Rule80AAgency))

	// Symbol: Must match the original order
	msg.Body.SetField(TagSymbol, quickfix.FIXString("AAPL")) //todo fix hardcode

	// Side: Must match the original order
	msg.Body.SetField(TagSide, quickfix.FIXString(SideBuy))

	// TransactTime: Current UTC timestamp
	msg.Body.SetField(TagTransactTime, quickfix.FIXString(time.Now().Format("20060102-15:04:05.000")))

	// MODIFICATIONS
	msg.Body.SetField(TagOrderQty, quickfix.FIXString(qty))
	msg.Body.SetField(TagOrdType, quickfix.FIXString(ordType))
	if ordType == OrdTypeLimit && price != "" {
		msg.Body.SetField(TagPrice, quickfix.FIXString(price))
	}

	// 4. Send the message
	log.Printf("Action: Sending Order Replace Request (Target ID: %s, New ID: %s)...", lastClOrdID, replaceClOrdID)

	// Crucial: Update our last ID to the new one
	a.setLastClOrdID(replaceClOrdID)

	err := quickfix.SendToTarget(msg, a.currentSessionID())
	if err != nil {
		log.Printf("Error: Failed to send replace request: %s", err)
	}
}

// SendCancelOrder constructs and sends an "Order Cancel Request" message.
func (a *Application) SendCancelOrder() {
	lastClOrdID := a.getLastClOrdID()
	if lastClOrdID == "" {
		log.Printf("Action: No previous order to cancel.")
		return
	}

	// 1. Create a new empty message
	msg := quickfix.NewMessage()

	// 2. Set the Header fields
	//    MsgType 'F' tells the server this is an Order Cancel Request
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeOrderCancelRequest))

	// 3. Set the Body fields

	// OrigClOrdID: The ID of the order we want to cancel
	msg.Body.SetField(TagOrigClOrdID, quickfix.FIXString(lastClOrdID))

	// ClOrdID: A NEW unique ID for the cancel request itself
	cancelClOrdID := fmt.Sprintf("CAN-%d", time.Now().UnixNano())
	msg.Body.SetField(TagClOrdID, quickfix.FIXString(cancelClOrdID))

	// Account: Same account
	account := os.Getenv("ACCOUNT_NUMBER")
	if account == "" {
		account = "FIX-TEST-ACCOUNT-1"
	}
	msg.Body.SetField(TagAccount, quickfix.FIXString(account))

	// Symbol: Must match the original order //todo fix hardcode
	msg.Body.SetField(TagSymbol, quickfix.FIXString("AAPL"))

	// Side: Must match the original order
	msg.Body.SetField(TagSide, quickfix.FIXString(SideBuy))

	// TransactTime: Current UTC timestamp
	msg.Body.SetField(TagTransactTime, quickfix.FIXString(time.Now().Format("20060102-15:04:05.000")))

	// 4. Send the message
	log.Printf("Action: Sending Order Cancel Request (Target ID: %s, Cancel ID: %s)...", lastClOrdID, cancelClOrdID)
	err := quickfix.SendToTarget(msg, a.currentSessionID())
	if err != nil {
		log.Printf("Error: Failed to send cancel request: %s", err)
	}
}
