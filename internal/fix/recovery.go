// Logon recovery is scoped to one initiator. Only the FIX store survives a
// process restart. We never persist evidence or an outstanding reset request.
package fix

import (
	"bytes"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/quickfixgo/quickfix"
	"github.com/quickfixgo/tag"
)

type lowLogon struct {
	expected int
	sent     time.Time
}

type logonRecovery struct {
	auto       bool
	maxAge     time.Duration
	store      *recoveryStore
	stopClient func()

	// The initiator finishes one connection before starting the next.
	// Only one response can occupy each slot. A failed dial leaves it empty.
	previous, current              lowLogon
	awaiting, requested, attempted bool
	retry, nextReset               bool
	implicit                       bool
}

// outgoing runs before QuickFIX resets the store and assigns the final 34.
func (r *logonRecovery) outgoing(m *quickfix.Message, id quickfix.SessionID) {
	r.awaiting = true
	r.requested, _ = m.Body.GetBool(tag.ResetSeqNumFlag)
	if !r.nextReset {
		return
	}
	r.nextReset = false
	if r.previous.expected != r.store.NextTargetMsgSeqNum() {
		// For example, QuickFIX may have rolled into a new session window.
		r.attempted = false
		r.previous = lowLogon{}
		return
	}
	trial, err := quickfix.NewMemoryStoreFactory().Create(id)
	if err != nil {
		log.Printf("FIX reset skipped, could not stage Logon: %v", err)
		return
	}
	r.store.MessageStore = trial
	r.requested = true
	m.Body.SetBool(tag.ResetSeqNumFlag, true)
	// These optional fields were filled from the old counters before ToAdmin.
	if m.Body.Has(tag.NextExpectedMsgSeqNum) {
		m.Body.SetInt(tag.NextExpectedMsgSeqNum, 2)
	}
	if m.Header.Has(tag.LastMsgSeqNumProcessed) {
		m.Header.SetInt(tag.LastMsgSeqNumProcessed, 0)
	}
	log.Print("FIX requesting one provisional sequence reset (34=1, 141=Y)")
}

// FromAdmin runs before QuickFIX checks the peer, timestamp and sequence.
// A general rejection closes a bad handshake without consuming an incoming
// sequence number (quickfix.RejectLogon would advance the target counter).
func (r *logonRecovery) incoming(m *quickfix.Message, id quickfix.SessionID, now time.Time) quickfix.MessageRejectError {
	reject := func(reason string) quickfix.MessageRejectError {
		return quickfix.NewMessageRejectError(reason, 5, nil)
	}
	if !r.awaiting {
		return reject("unexpected live Logon")
	}
	r.awaiting = false
	hasFlag := m.Body.Has(tag.ResetSeqNumFlag)
	reset, err := m.Body.GetBool(tag.ResetSeqNumFlag)
	if hasFlag && err != nil {
		return err
	}
	seq, valid := positiveNumber(m.Header.FieldMap, tag.MsgSeqNum)
	if !valid || !validLogon(m) {
		return reject("invalid FIX Logon")
	}

	expected := r.store.NextTargetMsgSeqNum()
	if !r.requested && !reset && seq >= expected {
		// Normal establishment, including gaps. QuickFIX handles resend requests.
		return nil
	}
	stamp, stampErr := m.Header.GetTime(tag.SendingTime)
	if stampErr != nil || now.Sub(stamp).Abs() >= r.maxAge || !freshPeer(m, id) {
		return reject("invalid peer, timestamp or replayed Logon")
	}
	if r.requested {
		if seq != 1 || (hasFlag && !reset) {
			return reject("reset declined or wrong sequence")
		}
		// Raptor can acknowledge an automatic reset without echoing 141.
		// Forced lifecycle resets still require an explicit acknowledgement.
		if !hasFlag {
			if !r.auto {
				return reject("missing reset acknowledgement")
			}
			if m.Body.Has(tag.NextExpectedMsgSeqNum) {
				if next, ok := positiveNumber(m.Body.FieldMap, tag.NextExpectedMsgSeqNum); !ok || next != 2 {
					return reject("inconsistent reset acknowledgement (789)")
				}
			}
			r.implicit = true
		}
		return nil
	}

	if reset && seq != 1 {
		return reject("peer reset request must start at 1")
	}
	if r.auto && !r.attempted {
		previous := r.previous
		r.current = lowLogon{expected: expected, sent: stamp}
		r.retry = reset || seq == 1 || (previous.expected == expected && stamp.After(previous.sent))
		log.Printf("FIX Logon expected %d, received %d, reset on next connection=%t", expected, seq, r.retry)
	}
	if reset {
		// Letting this through would let QuickFIX erase history immediately.
		return reject("unsolicited reset requires a new connection")
	}
	// Leave ordinary low-sequence Logout handling to QuickFIX.
	return nil
}

// QuickFIX validates BodyLength and any configured data dictionary. With no
// dictionary it also needs these checks before a Logon can authorize a reset.
func validLogon(m *quickfix.Message) bool {
	method, _ := m.Body.GetString(tag.EncryptMethod)
	_, heartbeatOK := positiveNumber(m.Body.FieldMap, tag.HeartBtInt)
	if !m.IsMsgTypeOf("A") || method != "0" || !heartbeatOK {
		return false
	}
	if m.Body.Has(tag.SessionStatus) {
		status, _ := m.Body.GetString(tag.SessionStatus)
		switch status {
		case "0", "1", "2": // Active, password changed, or password due to expire.
		default:
			return false
		}
	}
	// The engine parser locates tag 10 but does not verify its value.
	wire := m.Bytes()
	if len(wire) < 7 {
		return false
	}
	var sum byte
	for _, b := range wire[:len(wire)-7] {
		sum += b
	}
	if string(wire[len(wire)-7:]) != fmt.Sprintf("10=%03d\x01", sum) {
		return false
	}
	// Without a dictionary, the parser silently keeps the last repeated tag.
	// BeginString is the only field without a leading delimiter.
	if bytes.Contains(wire, []byte("\x018=")) {
		return false
	}
	for _, field := range []string{"9", "35", "34", "49", "56", "50", "57", "142", "143", "52", "43", "97", "98", "108", "141", "789", "1409"} {
		if bytes.Count(wire, []byte("\x01"+field+"=")) > 1 {
			return false
		}
	}
	return true
}

func positiveNumber(fields quickfix.FieldMap, key quickfix.Tag) (int, bool) {
	raw, _ := fields.GetString(key)
	n, err := strconv.ParseUint(raw, 10, strconv.IntSize-1)
	return int(n), err == nil && n > 0
}

func freshPeer(m *quickfix.Message, id quickfix.SessionID) bool {
	// Inbound sender and target are the reverse of our configured session.
	for key, want := range map[quickfix.Tag]string{
		tag.BeginString: id.BeginString, tag.SenderCompID: id.TargetCompID, tag.TargetCompID: id.SenderCompID,
		tag.SenderSubID: id.TargetSubID, tag.TargetSubID: id.SenderSubID,
		tag.SenderLocationID: id.TargetLocationID, tag.TargetLocationID: id.SenderLocationID,
	} {
		if got, _ := m.Header.GetString(key); want != "" && got != want {
			return false
		}
	}
	for _, key := range []quickfix.Tag{tag.PossDupFlag, tag.PossResend} {
		if m.Header.Has(key) {
			if flag, err := m.Header.GetBool(key); err != nil || flag {
				return false
			}
		}
	}
	return !m.Header.Has(tag.OrigSendingTime)
}

func (r *logonRecovery) loggedOn() error {
	if r.auto && r.requested {
		if err := r.store.commit(); err != nil {
			return err
		}
		log.Printf("FIX automatic reset accepted, previous replay history replaced (141 omitted=%t)", r.implicit)
	}
	r.previous, r.current = lowLogon{}, lowLogon{}
	r.retry, r.nextReset, r.attempted = false, false, false
	r.awaiting, r.requested, r.implicit = false, false, false
	return nil
}

func (r *logonRecovery) disconnected() {
	if r.auto && r.requested {
		r.store.MessageStore = r.store.original
		log.Print("FIX reset unconfirmed, resuming ordinary reconnects with previous history")
	}
	r.awaiting, r.requested, r.implicit = false, false, false
}
