package fix

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/quickfixgo/quickfix"
)

// Handlers receives inbound FIX events. The application places callbacks on an
// ordered dispatcher, so slow consumer code does not block quickfixgo's receive
// path. Events for this single-session client are delivered in enqueue order.
type Handlers struct {
	OnLogon             func(SessionEvent)
	OnLogout            func(SessionEvent)
	OnExecutionReport   func(ExecutionReport)
	OnOrderCancelReject func(OrderCancelReject)
	OnSessionReject     func(SessionReject)
	OnUnhandledMessage  func(UnhandledMessage)
	OnError             func(error)
}

// SessionEvent describes a logon or logout state transition.
type SessionEvent struct {
	ReceivedAt time.Time
	SessionID  quickfix.SessionID
}

// ExecutionReport is the supported, structured view of FIX MsgType=8.
type ExecutionReport struct {
	ReceivedAt  time.Time
	SessionID   quickfix.SessionID
	MsgType     string
	ClOrdID     string
	OrigClOrdID string
	OrderID     string
	ExecID      string
	ExecType    string
	OrdStatus   string
	CumQty      string
	LeavesQty   string
	LastQty     string
	AvgPx       string
	Text        string
	Raw         string
}

// OrderCancelReject is the supported, structured view of FIX MsgType=9.
type OrderCancelReject struct {
	ReceivedAt  time.Time
	SessionID   quickfix.SessionID
	MsgType     string
	ClOrdID     string
	OrigClOrdID string
	OrderID     string
	OrdStatus   string
	Text        string
	Raw         string
}

// SessionReject is the supported, structured view of FIX MsgType=3.
type SessionReject struct {
	ReceivedAt time.Time
	SessionID  quickfix.SessionID
	MsgType    string
	RefSeqNum  string
	RefMsgType string
	Text       string
	Raw        string
}

// UnhandledMessage preserves a safe string snapshot of a message for which the
// library has no typed event.
type UnhandledMessage struct {
	ReceivedAt time.Time
	SessionID  quickfix.SessionID
	MsgType    string
	Raw        string
}

func parseExecutionReport(msg *quickfix.Message, sessionID quickfix.SessionID, receivedAt time.Time) (ExecutionReport, error) {
	event := ExecutionReport{
		ReceivedAt:  receivedAt,
		SessionID:   sessionID,
		MsgType:     MsgTypeExecutionReport,
		ClOrdID:     bodyString(msg, TagClOrdID),
		OrigClOrdID: bodyString(msg, TagOrigClOrdID),
		OrderID:     bodyString(msg, TagOrderID),
		ExecID:      bodyString(msg, TagExecID),
		ExecType:    bodyString(msg, TagExecType),
		OrdStatus:   bodyString(msg, TagOrdStatus),
		CumQty:      bodyString(msg, TagCumQty),
		LeavesQty:   bodyString(msg, TagLeavesQty),
		LastQty:     bodyString(msg, TagLastQty),
		AvgPx:       bodyString(msg, TagAvgPx),
		Text:        bodyString(msg, TagText),
		Raw:         msg.String(),
	}
	return event, requiredFieldsError("execution report", map[string]string{
		"ClOrdID(11)":   event.ClOrdID,
		"OrderID(37)":   event.OrderID,
		"ExecID(17)":    event.ExecID,
		"ExecType(150)": event.ExecType,
		"OrdStatus(39)": event.OrdStatus,
	})
}

func parseOrderCancelReject(msg *quickfix.Message, sessionID quickfix.SessionID, receivedAt time.Time) (OrderCancelReject, error) {
	event := OrderCancelReject{
		ReceivedAt:  receivedAt,
		SessionID:   sessionID,
		MsgType:     MsgTypeOrderCancelReject,
		ClOrdID:     bodyString(msg, TagClOrdID),
		OrigClOrdID: bodyString(msg, TagOrigClOrdID),
		OrderID:     bodyString(msg, TagOrderID),
		OrdStatus:   bodyString(msg, TagOrdStatus),
		Text:        bodyString(msg, TagText),
		Raw:         msg.String(),
	}
	return event, requiredFieldsError("order cancel reject", map[string]string{
		"ClOrdID(11)":     event.ClOrdID,
		"OrigClOrdID(41)": event.OrigClOrdID,
		"OrderID(37)":     event.OrderID,
		"OrdStatus(39)":   event.OrdStatus,
	})
}

func parseSessionReject(msg *quickfix.Message, sessionID quickfix.SessionID, receivedAt time.Time) (SessionReject, error) {
	event := SessionReject{
		ReceivedAt: receivedAt,
		SessionID:  sessionID,
		MsgType:    MsgTypeReject,
		RefSeqNum:  bodyString(msg, TagRefSeqNum),
		RefMsgType: bodyString(msg, TagRefMsgType),
		Text:       bodyString(msg, TagText),
		Raw:        msg.String(),
	}
	return event, requiredFieldsError("session reject", map[string]string{
		"RefSeqNum(45)": event.RefSeqNum,
	})
}

func bodyString(msg *quickfix.Message, tag quickfix.Tag) string {
	value, _ := msg.Body.GetString(tag)
	return value
}

func requiredFieldsError(eventName string, fields map[string]string) error {
	missing := make([]string, 0)
	for name, value := range fields {
		if value == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("malformed %s: missing required %s", eventName, strings.Join(missing, ", "))
}

// eventDispatcher is an unbounded, ordered callback queue. Enqueue holds a
// mutex only long enough to append; user code runs on the dispatch goroutine.
type eventDispatcher struct {
	handlers Handlers
	mu       sync.Mutex
	ready    *sync.Cond
	queue    []func()
	closed   bool
	idle     bool
	idleChan chan struct{}
}

func newEventDispatcher(handlers Handlers) *eventDispatcher {
	idleChan := make(chan struct{})
	close(idleChan)
	d := &eventDispatcher{handlers: handlers, idle: true, idleChan: idleChan}
	d.ready = sync.NewCond(&d.mu)
	go d.run()
	return d
}

func (d *eventDispatcher) enqueue(callback func()) {
	if d == nil || callback == nil {
		return
	}
	d.mu.Lock()
	if !d.closed {
		if d.idle {
			d.idle = false
			d.idleChan = make(chan struct{})
		}
		d.queue = append(d.queue, callback)
		d.ready.Signal()
	}
	d.mu.Unlock()
}

func (d *eventDispatcher) drain(ctx context.Context) error {
	if d == nil {
		return nil
	}
	if ctx == nil {
		return fmt.Errorf("event drain requires a non-nil context")
	}

	d.mu.Lock()
	if d.idle {
		d.mu.Unlock()
		return nil
	}
	idleChan := d.idleChan
	d.mu.Unlock()

	select {
	case <-idleChan:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *eventDispatcher) reportError(err error) {
	if err == nil || d == nil || d.handlers.OnError == nil {
		return
	}
	d.enqueue(func() { d.handlers.OnError(err) })
}

func (d *eventDispatcher) close() {
	if d == nil {
		return
	}
	d.mu.Lock()
	if !d.closed {
		d.closed = true
		d.ready.Broadcast()
	}
	d.mu.Unlock()
}

func (d *eventDispatcher) run() {
	for {
		d.mu.Lock()
		for len(d.queue) == 0 && !d.closed {
			d.ready.Wait()
		}
		if len(d.queue) == 0 && d.closed {
			d.mu.Unlock()
			return
		}
		callback := d.queue[0]
		d.queue[0] = nil
		d.queue = d.queue[1:]
		d.mu.Unlock()
		d.call(callback)

		d.mu.Lock()
		if len(d.queue) == 0 && !d.idle {
			d.idle = true
			close(d.idleChan)
		}
		d.mu.Unlock()
	}
}

func (d *eventDispatcher) call(callback func()) {
	defer func() {
		if recovered := recover(); recovered != nil && d.handlers.OnError != nil {
			// OnError runs here rather than being re-enqueued behind later events.
			func() {
				defer func() { _ = recover() }()
				d.handlers.OnError(fmt.Errorf("FIX event handler panic: %v", recovered))
			}()
		}
	}()
	callback()
}
