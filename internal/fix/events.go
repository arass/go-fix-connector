package fix

import "github.com/quickfixgo/quickfix"

// Handlers receives inbound FIX results. Callbacks can arrive concurrently and
// in a different order than requests were sent. Consumers must correlate each
// event by its FIX identifiers rather than by callback arrival order.
type Handlers struct {
	OnExecutionReport   func(ExecutionReport)
	OnOrderCancelReject func(OrderCancelReject)
	OnSessionReject     func(SessionReject)
}

// ExecutionReport is the supported, structured view of FIX MsgType=8. The
// three identifiers are all retained because counterparties may use different
// ones at different stages of an order and replacement chain.
type ExecutionReport struct {
	SessionID   quickfix.SessionID
	ClOrdID     string
	OrigClOrdID string
	OrderID     string
	ExecType    string
	OrdStatus   string
	CumQty      string
	LeavesQty   string
	AvgPx       string
	Text        string
}

// OrderCancelReject is the supported, structured view of FIX MsgType=9.
type OrderCancelReject struct {
	SessionID   quickfix.SessionID
	ClOrdID     string
	OrigClOrdID string
	OrderID     string
	OrdStatus   string
	Text        string
}

// SessionReject is the supported, structured view of FIX MsgType=3.
type SessionReject struct {
	SessionID  quickfix.SessionID
	RefSeqNum  string
	RefMsgType string
	Text       string
}

func parseExecutionReport(msg *quickfix.Message, sessionID quickfix.SessionID) ExecutionReport {
	return ExecutionReport{
		SessionID:   sessionID,
		ClOrdID:     bodyString(msg, TagClOrdID),
		OrigClOrdID: bodyString(msg, TagOrigClOrdID),
		OrderID:     bodyString(msg, TagOrderID),
		ExecType:    bodyString(msg, TagExecType),
		OrdStatus:   bodyString(msg, TagOrdStatus),
		CumQty:      bodyString(msg, TagCumQty),
		LeavesQty:   bodyString(msg, TagLeavesQty),
		AvgPx:       bodyString(msg, TagAvgPx),
		Text:        bodyString(msg, TagText),
	}
}

func parseOrderCancelReject(msg *quickfix.Message, sessionID quickfix.SessionID) OrderCancelReject {
	return OrderCancelReject{
		SessionID:   sessionID,
		ClOrdID:     bodyString(msg, TagClOrdID),
		OrigClOrdID: bodyString(msg, TagOrigClOrdID),
		OrderID:     bodyString(msg, TagOrderID),
		OrdStatus:   bodyString(msg, TagOrdStatus),
		Text:        bodyString(msg, TagText),
	}
}

func parseSessionReject(msg *quickfix.Message, sessionID quickfix.SessionID) SessionReject {
	return SessionReject{
		SessionID:  sessionID,
		RefSeqNum:  bodyString(msg, TagRefSeqNum),
		RefMsgType: bodyString(msg, TagRefMsgType),
		Text:       bodyString(msg, TagText),
	}
}

func bodyString(msg *quickfix.Message, tag quickfix.Tag) string {
	value, _ := msg.Body.GetString(tag)
	return value
}
