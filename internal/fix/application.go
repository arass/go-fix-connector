// This file connects QuickFIX callbacks to client readiness, inbound events
// and the order builders used by both commands.
package fix

import (
	"context"
	"fmt"
	"log"
	"math"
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
	loggedOn    bool
	stateChange chan struct{}
	handlers    Handlers
	dispatcher  *eventDispatcher
	recovery    *logonRecovery
	startupErr  error
	stopRetry   chan struct{}
}

// NewApplication creates a new instance of our FIX application logic.
func NewApplication(handlers ...Handlers) *Application {
	app := &Application{
		stateChange: make(chan struct{}),
	}
	if len(handlers) > 0 {
		app.handlers = handlers[0]
		app.dispatcher = newEventDispatcher(handlers[0])
	}
	return app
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
func (a *Application) OnLogon(sessionID quickfix.SessionID) {
	// QuickFIX has accepted the reply. Finish any provisional reset before
	// waking a caller that might immediately submit its first order.
	if a.recovery != nil {
		if err := a.recovery.loggedOn(); err != nil {
			err = fmt.Errorf("confirmed FIX reset could not be saved, check the store before restarting: %w", err)
			a.mu.Lock()
			a.startupErr = err
			a.mu.Unlock()
			a.setConnectionState(sessionID, false)
			log.Print(err)
			a.dispatcher.reportError(err)
			// Stop waits for this engine callback to return.
			go a.recovery.stopClient()
			return
		}
	}
	log.Printf("Connection: Logged On to %s", sessionID)
	a.setConnectionState(sessionID, true)
	if a.handlers.OnLogon != nil {
		event := SessionEvent{ReceivedAt: time.Now().UTC(), SessionID: sessionID}
		a.dispatcher.enqueue(func() { a.handlers.OnLogon(event) })
	}
}

// OnLogout is called when we disconnect from the server.
func (a *Application) OnLogout(sessionID quickfix.SessionID) {
	if a.recovery != nil {
		a.recovery.disconnected()
	}
	a.setConnectionState(sessionID, false)
	log.Printf("Connection: Logged Out from %s", sessionID)
	if a.handlers.OnLogout != nil {
		event := SessionEvent{ReceivedAt: time.Now().UTC(), SessionID: sessionID}
		a.dispatcher.enqueue(func() { a.handlers.OnLogout(event) })
	}
}

// Unregister releases a constructed session if the initiator never ran.
func (a *Application) Unregister() {
	_ = quickfix.UnregisterSession(a.sessionID)
}

// Close releases the store and stops the event dispatcher. The public Client calls this
// during shutdown after quickfixgo has stopped producing callbacks.
func (a *Application) Close() {
	if a.recovery != nil && a.recovery.store != nil {
		if err := a.recovery.store.original.Close(); err != nil {
			log.Printf("FIX store close failed: %v", err)
		}
	}
	a.dispatcher.close()
}

// DrainEvents waits until every event already accepted by the dispatcher has
// finished running, or until the caller cancels the context.
func (a *Application) DrainEvents(ctx context.Context) error {
	return a.dispatcher.drain(ctx)
}

// WaitForLogon blocks until the FIX engine reports a successful logon or the
// caller's context is canceled. It is used by the small public API package.
func (a *Application) WaitForLogon(ctx context.Context) error {
	for {
		a.mu.RLock()
		if a.startupErr != nil {
			err := a.startupErr
			a.mu.RUnlock()
			return err
		}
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

// A caller can finish building an order just as the session disconnects.
// Keep the readiness check and enqueue together so a late order cannot
// be persisted into the temporary store on the next connection.
func (a *Application) send(msg *quickfix.Message) error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if !a.loggedOn {
		return fmt.Errorf("FIX session disconnected before send")
	}
	return quickfix.SendToTarget(msg, a.sessionID)
}

// IsLoggedOn reports whether the configured FIX session is currently ready for
// application messages.
func (a *Application) IsLoggedOn() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.loggedOn
}

// ToAdmin is called before sending an administrative message (Logon, Heartbeat).
// You can use this to add Username/Password to the Logon message if needed.
func (a *Application) ToAdmin(msg *quickfix.Message, sessionID quickfix.SessionID) {
	msgType, err := msg.Header.GetString(TagMsgType)

	// If it's a Logon message (MsgType="A"), we log it.
	if err == nil && msgType == MsgTypeLogon {
		if a.recovery != nil && !a.IsLoggedOn() {
			a.recovery.outgoing(msg, sessionID)
		}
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
		a.dispatcher.reportError(fmt.Errorf("admin message is missing MsgType(35): %w", err))
		return nil
	}

	// 2. Switch based on the message type
	switch msgType {
	case MsgTypeLogon:
		if a.recovery != nil {
			return a.recovery.incoming(msg, sessionID, time.Now())
		}
	case MsgTypeReject:
		// Tag 35 = 3: The server is rejecting a session-level message (like an unauthorized order)
		reject, parseErr := parseSessionReject(msg, sessionID, time.Now().UTC())
		a.dispatcher.reportError(parseErr)
		if a.handlers.OnSessionReject != nil {
			a.dispatcher.enqueue(func() { a.handlers.OnSessionReject(reject) })
		} else {
			printReject(msg)
		}
	case MsgTypeHeartBeat:
		// Tag 35 = 0: Heartbeat. We do nothing and don't log it to avoid clutter.
		return nil
	default:
		if msgType != MsgTypeLogon && a.handlers.OnUnhandledMessage != nil {
			event := UnhandledMessage{ReceivedAt: time.Now().UTC(), SessionID: sessionID, MsgType: msgType, Raw: msg.String()}
			a.dispatcher.enqueue(func() { a.handlers.OnUnhandledMessage(event) })
		} else {
			log.Printf("Admin: Received Admin Message: %s", msg.String())
		}
	}
	return nil
}

// FromApp is called when we receive a business message (ExecutionReport, etc.).
// This is the core handler for incoming data.
func (a *Application) FromApp(msg *quickfix.Message, sessionID quickfix.SessionID) quickfix.MessageRejectError {
	// 1. Get the Message Type to decide how to handle it
	msgType, err := msg.Header.GetString(TagMsgType)
	if err != nil {
		a.dispatcher.reportError(fmt.Errorf("application message is missing MsgType(35): %w", err))
		return nil
	}

	// 2. Switch based on the message type
	switch msgType {
	case MsgTypeExecutionReport:
		// Tag 35 = 8: The server is updating us on an order
		report, parseErr := parseExecutionReport(msg, sessionID, time.Now().UTC())
		a.dispatcher.reportError(parseErr)
		if a.handlers.OnExecutionReport != nil {
			a.dispatcher.enqueue(func() { a.handlers.OnExecutionReport(report) })
		} else {
			printExecutionReport(msg)
		}
	case MsgTypeOrderCancelReject:
		// Tag 35 = 9: The server rejected a cancel request
		reject, parseErr := parseOrderCancelReject(msg, sessionID, time.Now().UTC())
		a.dispatcher.reportError(parseErr)
		if a.handlers.OnOrderCancelReject != nil {
			a.dispatcher.enqueue(func() { a.handlers.OnOrderCancelReject(reject) })
		} else {
			printOrderCancelReject(msg)
		}
	default:
		if a.handlers.OnUnhandledMessage != nil {
			event := UnhandledMessage{ReceivedAt: time.Now().UTC(), SessionID: sessionID, MsgType: msgType, Raw: msg.String()}
			a.dispatcher.enqueue(func() { a.handlers.OnUnhandledMessage(event) })
		} else {
			log.Printf("Info: Received generic message: %s", msg.String())
		}
	}
	return nil
}

// OrderParams is a helper struct to avoid long parameter lists in SendOrder
type OrderParams struct {
	// ClOrdID is FIX Tag 11 and must be supplied by the caller. Production
	// applications can tie it directly to their durable order/request record.
	ClOrdID string
	// Account is FIX Tag 1. It is required on every request because production
	// callers may route different orders through different accounts.
	Account string
	Symbol  string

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

// OrderRef contains the identity required by FIX follow-up messages. Callers
// receive it after a successful new-order send and pass it explicitly when
// requesting status, replacement, or cancellation. This avoids hidden
// "last-order" state and preserves the original instrument and side.
type OrderRef struct {
	ClOrdID string
	Account string
	Order   OrderParams
}

// OrderStatusRequestParams describes the existing supported status request.
type OrderStatusRequestParams struct {
	Order OrderRef
}

// ReplaceOrderParams describes a cancel/replace request. Qty is used for
// share/contract and fractional orders; Notional is used for dollar orders.
type ReplaceOrderParams struct {
	ClOrdID    string // New Tag 11 for this replacement request
	Order      OrderRef
	Qty        string
	Notional   string
	OrdType    string
	LimitPrice string
	StopPrice  string
}

// CancelOrderParams describes a cancellation of one explicitly identified
// order.
type CancelOrderParams struct {
	ClOrdID string // New Tag 11 for this cancellation request
	Order   OrderRef
}

// MultilegOrderParams describes one multi-leg order, such as a vertical spread
// or a stock-and-option combination. It keeps the same simple style as
// OrderParams, but it has a slice of legs because one FIX message carries
// several related instruments.
type MultilegOrderParams struct {
	ClOrdID      string // FIX Tag 11; supplied by the caller
	Account      string // FIX Tag 1; required for every multi-leg request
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
func (a *Application) SendOrder(p OrderParams) (OrderRef, error) {
	if p.ClOrdID == "" {
		return OrderRef{}, fmt.Errorf("order client ID is required")
	}
	if p.Account == "" {
		return OrderRef{}, fmt.Errorf("order account is required")
	}

	// 1. Create a new empty message
	msg := quickfix.NewMessage()

	// 2. Set the Header fields (Required)
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeNewOrderSingle))

	// 3. Set the Body fields

	msg.Body.SetField(TagAccount, quickfix.FIXString(p.Account))

	// Most orders are marked as Agency (Tag 47=A).
	// RQD asked us to omit Tag 47 entirely for options orders, so we only set
	// it when this is not an options order.
	if p.SecurityType != SecurityTypeOption {
		msg.Body.SetField(TagRule80A, quickfix.FIXString(Rule80AAgency))
	}

	msg.Body.SetField(TagClOrdID, quickfix.FIXString(p.ClOrdID))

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
	msg.Body.SetField(TagTransactTime, quickfix.FIXString(fixTimestamp(time.Now())))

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
		if err := setFractionalQuantity(msg, p.Qty); err != nil {
			return OrderRef{}, err
		}
	}

	// Special handling for Sell Short (Side=5)
	if p.Side == SideSellShort {
		msg.Body.SetField(TagLocateReqd, quickfix.FIXString("N"))
		msg.Body.SetField(TagLocateID, quickfix.FIXString("LOCATE-ID-123"))
	}

	// 4. Send the message to the session
	log.Printf("Action: Sending New Order Single (ID: %s, Symbol: %s, Side: %s, Type: %s)...", p.ClOrdID, p.Symbol, p.Side, p.OrdType)
	err := a.send(msg)
	if err != nil {
		log.Printf("Error: Failed to send order: %s", err)
		return OrderRef{}, err
	}
	return OrderRef{ClOrdID: p.ClOrdID, Account: p.Account, Order: p}, nil
}

// SendMultilegOrder constructs and sends a FIX 4.4 NewOrderMultileg message.
// This is used for strategies where the OMS should treat multiple legs as one
// tied package, such as vertical spreads, covered calls, rolls, and married puts.
func (a *Application) SendMultilegOrder(p MultilegOrderParams) (string, error) {
	if p.ClOrdID == "" {
		return "", fmt.Errorf("multi-leg order client ID is required")
	}
	if p.Account == "" {
		return "", fmt.Errorf("multi-leg order account is required")
	}
	if len(p.Legs) == 0 {
		log.Printf("Action: No legs provided for multi-leg order.")
		return "", fmt.Errorf("multi-leg order requires at least one leg")
	}

	// 1. Create a new empty message and mark it as NewOrderMultileg (35=AB).
	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeNewOrderMultileg))

	// 2. Add top-level fields that describe the whole package.
	msg.Body.SetField(TagAccount, quickfix.FIXString(p.Account))

	msg.Body.SetField(TagClOrdID, quickfix.FIXString(p.ClOrdID))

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

	log.Printf("Action: Sending New Order Multileg (ID: %s, Symbol: %s, Legs: %d, Type: %s)...", p.ClOrdID, p.Symbol, len(p.Legs), p.OrdType)
	err := a.send(msg)
	if err != nil {
		log.Printf("Error: Failed to send multi-leg order: %s", err)
		return "", err
	}
	return p.ClOrdID, nil
}

// SendOrderStatusRequest constructs and sends an Order Status Request for the
// explicit order supplied by the caller.
func (a *Application) SendOrderStatusRequest(p OrderStatusRequestParams) error {
	if err := validateOrderRef(p.Order); err != nil {
		return err
	}

	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeOrderStatusRequest))
	msg.Body.SetField(TagClOrdID, quickfix.FIXString(p.Order.ClOrdID))
	msg.Body.SetField(TagAccount, quickfix.FIXString(p.Order.Account))
	setOrderInstrument(msg, p.Order.Order)
	msg.Body.SetField(TagSide, quickfix.FIXString(p.Order.Order.Side))

	log.Printf("Action: Sending Order Status Request (ID: %s)...", p.Order.ClOrdID)
	if err := a.send(msg); err != nil {
		return fmt.Errorf("send order status request: %w", err)
	}
	return nil
}

// SendReplaceOrder constructs and sends an Order Cancel/Replace Request for an
// explicitly identified order. It returns only the outbound replacement
// request's ClOrdID for response correlation. The requested changes must not be
// treated as accepted order state until the FIX server confirms them.
func (a *Application) SendReplaceOrder(p ReplaceOrderParams) (string, error) {
	if p.ClOrdID == "" {
		return "", fmt.Errorf("replace request client ID is required")
	}
	if err := validateOrderRef(p.Order); err != nil {
		return "", err
	}
	if p.OrdType == "" {
		return "", fmt.Errorf("replace order type is required")
	}
	if p.Qty == "" && p.Notional == "" {
		return "", fmt.Errorf("replace quantity or notional is required")
	}
	if p.Qty != "" && p.Notional != "" {
		return "", fmt.Errorf("replace quantity and notional cannot both be set")
	}

	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeOrderReplaceRequest))
	msg.Body.SetField(TagOrigClOrdID, quickfix.FIXString(p.Order.ClOrdID))
	msg.Body.SetField(TagClOrdID, quickfix.FIXString(p.ClOrdID))
	msg.Body.SetField(TagAccount, quickfix.FIXString(p.Order.Account))
	if p.Order.Order.SecurityType != SecurityTypeOption {
		msg.Body.SetField(TagRule80A, quickfix.FIXString(Rule80AAgency))
	}
	setOrderInstrument(msg, p.Order.Order)
	msg.Body.SetField(TagSide, quickfix.FIXString(p.Order.Order.Side))
	msg.Body.SetField(TagTransactTime, quickfix.FIXString(fixTimestamp(time.Now())))
	msg.Body.SetField(TagOrdType, quickfix.FIXString(p.OrdType))

	if p.Notional != "" {
		msg.Body.SetField(TagCashOrderQty, quickfix.FIXString(p.Notional))
	} else {
		msg.Body.SetField(TagOrderQty, quickfix.FIXString(p.Qty))
	}
	if p.LimitPrice != "" {
		msg.Body.SetField(TagPrice, quickfix.FIXString(p.LimitPrice))
	}
	if p.StopPrice != "" {
		msg.Body.SetField(TagStopPx, quickfix.FIXString(p.StopPrice))
	}
	if p.Order.Order.TIF != "" {
		msg.Body.SetField(TagTimeInForce, quickfix.FIXString(p.Order.Order.TIF))
	}
	if p.Order.Order.OpenClose != "" {
		msg.Body.SetField(TagOpenClose, quickfix.FIXString(p.Order.Order.OpenClose))
	}
	if p.Order.Order.ExecInst != "" {
		msg.Body.SetField(TagExecInst, quickfix.FIXString(p.Order.Order.ExecInst))
	}
	if p.Order.Order.SettlTyp != "" {
		msg.Body.SetField(TagSettlmntTyp, quickfix.FIXString(p.Order.Order.SettlTyp))
	}
	if p.Order.Order.SecurityType == "" && p.Order.Order.TradingSes != "" {
		msg.Body.SetField(TagTradingSessionID, quickfix.FIXString(p.Order.Order.TradingSes))
	}
	if p.Order.Order.Side == SideSellShort {
		msg.Body.SetField(TagLocateReqd, quickfix.FIXString("N"))
		msg.Body.SetField(TagLocateID, quickfix.FIXString("LOCATE-ID-123"))
	}
	if p.Order.Order.IsFractional {
		if err := setFractionalQuantity(msg, p.Qty); err != nil {
			return "", err
		}
	}

	log.Printf("Action: Sending Order Replace Request (Target ID: %s, New ID: %s)...", p.Order.ClOrdID, p.ClOrdID)
	if err := a.send(msg); err != nil {
		return "", fmt.Errorf("send replace order: %w", err)
	}
	return p.ClOrdID, nil
}

// SendCancelOrder constructs and sends an Order Cancel Request for the explicit
// order supplied by the caller.
func (a *Application) SendCancelOrder(p CancelOrderParams) (string, error) {
	if p.ClOrdID == "" {
		return "", fmt.Errorf("cancel request client ID is required")
	}
	if err := validateOrderRef(p.Order); err != nil {
		return "", err
	}

	msg := quickfix.NewMessage()
	msg.Header.SetField(TagMsgType, quickfix.FIXString(MsgTypeOrderCancelRequest))
	msg.Body.SetField(TagOrigClOrdID, quickfix.FIXString(p.Order.ClOrdID))
	msg.Body.SetField(TagClOrdID, quickfix.FIXString(p.ClOrdID))
	msg.Body.SetField(TagAccount, quickfix.FIXString(p.Order.Account))
	setOrderInstrument(msg, p.Order.Order)
	msg.Body.SetField(TagSide, quickfix.FIXString(p.Order.Order.Side))
	msg.Body.SetField(TagTransactTime, quickfix.FIXString(fixTimestamp(time.Now())))

	log.Printf("Action: Sending Order Cancel Request (Target ID: %s, Cancel ID: %s)...", p.Order.ClOrdID, p.ClOrdID)
	if err := a.send(msg); err != nil {
		return "", fmt.Errorf("send cancel order: %w", err)
	}
	return p.ClOrdID, nil
}

func validateOrderRef(ref OrderRef) error {
	if ref.ClOrdID == "" {
		return fmt.Errorf("order client ID is required")
	}
	if ref.Account == "" {
		return fmt.Errorf("order account is required")
	}
	if ref.Order.Symbol == "" {
		return fmt.Errorf("order symbol is required")
	}
	if ref.Order.Side == "" {
		return fmt.Errorf("order side is required")
	}
	return nil
}

// setOrderInstrument writes the original instrument identity needed by follow-up
// messages. Option fields are retained instead of reducing every order to a
// stock symbol.
func setOrderInstrument(msg *quickfix.Message, order OrderParams) {
	symbol, symbolSfx, hasSfx := strings.Cut(order.Symbol, ".")
	msg.Body.SetField(TagSymbol, quickfix.FIXString(symbol))
	if hasSfx && symbolSfx != "" {
		msg.Body.SetField(TagSymbolSfx, quickfix.FIXString(symbolSfx))
	}
	if order.SecurityType != "" {
		msg.Body.SetField(TagSecurityType, quickfix.FIXString(order.SecurityType))
	}
	if order.MaturityMonthYear != "" {
		msg.Body.SetField(TagMaturityMonthYear, quickfix.FIXString(order.MaturityMonthYear))
	}
	if order.MaturityDay != "" {
		msg.Body.SetField(TagMaturityDay, quickfix.FIXString(order.MaturityDay))
	}
	if order.PutOrCall != "" {
		msg.Body.SetField(TagPutOrCall, quickfix.FIXString(order.PutOrCall))
	}
	if order.StrikePrice != "" {
		msg.Body.SetField(TagStrikePrice, quickfix.FIXString(order.StrikePrice))
	}
	if order.ContractMultiplier != "" {
		msg.Body.SetField(TagContractMultiplier, quickfix.FIXString(order.ContractMultiplier))
	}
}

func setFractionalQuantity(msg *quickfix.Message, qty string) error {
	qtyFloat, err := strconv.ParseFloat(qty, 64)
	if err != nil {
		return fmt.Errorf("invalid fractional quantity %q: %w", qty, err)
	}
	msg.Header.SetField(TagTargetSubID, quickfix.FIXString("FRAC"))
	msg.Header.SetField(TagTargetRaptorFractional, quickfix.FIXString(qty))
	msg.Body.SetField(TagOrderQty, quickfix.FIXString(fmt.Sprintf("%.0f", math.Ceil(qtyFloat))))
	return nil
}

func fixTimestamp(value time.Time) string {
	return value.UTC().Format("20060102-15:04:05.000")
}
