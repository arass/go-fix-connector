// Exercise recovery decisions with a fixed clock so freshness boundaries,
// repeated replies and failed attempts are deterministic.
package fix

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/quickfixgo/quickfix"
)

var testPeer = quickfix.SessionID{BeginString: "FIX.4.4", SenderCompID: "CERT", TargetCompID: "RAPTOR"}
var testTime = time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)

func testRecovery(t *testing.T) *logonRecovery {
	t.Helper()
	r := &logonRecovery{auto: true, maxAge: 120 * time.Second}
	f := recoveryStores{quickfix.NewMemoryStoreFactory(), r}
	s, err := f.Create(testPeer)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetNextTargetMsgSeqNum(4176); err != nil {
		t.Fatal(err)
	}
	return r
}

func peerLogon(seq int, sent time.Time) *quickfix.Message {
	m := quickfix.NewMessage()
	m.Header.SetString(8, "FIX.4.4")
	m.Header.SetString(35, "A")
	m.Header.SetString(49, "RAPTOR")
	m.Header.SetString(56, "CERT")
	m.Header.SetInt(34, seq)
	m.Header.SetString(52, sent.Format("20060102-15:04:05.000"))
	m.Body.SetInt(98, 0)
	m.Body.SetInt(108, 30)
	return m
}

func TestLowLogonEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"increasing time", true}, {"decreasing sequence", true}, {"ordinary N", true},
		{"same time", false}, {"older time", false}, {"changed target", false},
		{"no reply", false}, {"failed dial", false}, {"same connection", false},
		{"success", false}, {"restart", false}, {"disabled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRecovery(t)
			r.auto = tc.name != "disabled"
			r.outgoing(quickfix.NewMessage(), testPeer)
			if err := r.incoming(peerLogon(17, testTime), testPeer, testTime); err != nil || r.retry {
				t.Fatalf("first low Logon: %v, retry=%t", err, r.retry)
			}
			if tc.name != "same connection" {
				r.disconnected()
				r.disconnected()
				if r.reconnectDelay(time.Minute) != time.Minute {
					t.Fatal("first attempt shortened ordinary delay")
				}
			}
			second := peerLogon(20, testTime.Add(time.Second))
			switch tc.name {
			case "decreasing sequence":
				second.Header.SetInt(34, 12)
			case "ordinary N":
				second.Body.SetBool(141, false)
			case "same time":
				second = peerLogon(20, testTime)
			case "older time":
				second = peerLogon(20, testTime.Add(-time.Second))
			case "changed target":
				if err := r.store.SetNextTargetMsgSeqNum(4177); err != nil {
					t.Fatal(err)
				}
			case "failed dial":
				r.reconnectDelay(time.Minute)
			case "no reply":
				r.outgoing(quickfix.NewMessage(), testPeer)
				r.disconnected()
				r.reconnectDelay(time.Minute)
			case "success":
				r.outgoing(quickfix.NewMessage(), testPeer)
				if err := r.incoming(peerLogon(4176, testTime), testPeer, testTime); err != nil {
					t.Fatal(err)
				}
				if err := r.loggedOn(); err != nil {
					t.Fatal(err)
				}
				r.disconnected()
				r.reconnectDelay(time.Minute)
			case "restart":
				r = testRecovery(t)
			}
			if tc.name != "same connection" {
				r.outgoing(quickfix.NewMessage(), testPeer)
			}
			err := r.incoming(second, testPeer, testTime)
			if (err != nil) != (tc.name == "same connection") || r.retry != tc.want {
				t.Fatalf("second low Logon: %v, retry=%t, want %t", err, r.retry, tc.want)
			}
		})
	}
}

func TestInvalidLogonCannotTriggerOrConfirmReset(t *testing.T) {
	for name, change := range map[string]func(*quickfix.Message){
		"wrong sender":              func(m *quickfix.Message) { m.Header.SetString(49, "OTHER") },
		"wrong target":              func(m *quickfix.Message) { m.Header.SetString(56, "OTHER") },
		"wrong version":             func(m *quickfix.Message) { m.Header.SetString(8, "FIX.4.2") },
		"stale":                     func(m *quickfix.Message) { m.Header.SetString(52, "20261222-15:58:00") },
		"future":                    func(m *quickfix.Message) { m.Header.SetString(52, "20261222-16:02:00") },
		"duplicate":                 func(m *quickfix.Message) { m.Header.SetBool(43, true) },
		"resend":                    func(m *quickfix.Message) { m.Header.SetBool(97, true) },
		"invalid duplicate flag":    func(m *quickfix.Message) { m.Header.SetString(43, "?") },
		"original time":             func(m *quickfix.Message) { m.Header.SetString(122, "20261222-15:59:59") },
		"missing heartbeat":         func(m *quickfix.Message) { m.Body.Remove(108) },
		"missing encryption method": func(m *quickfix.Message) { m.Body.Remove(98) },
		"bad flag":                  func(m *quickfix.Message) { m.Body.SetString(141, "?") },
		"invalid credentials":       func(m *quickfix.Message) { m.Body.SetInt(1409, 5) },
		"zero":                      func(m *quickfix.Message) { m.Header.SetInt(34, 0) },
		"negative":                  func(m *quickfix.Message) { m.Header.SetInt(34, -1) },
		"overflow":                  func(m *quickfix.Message) { m.Header.SetString(34, "18446744073709551617") },
		"empty sequence":            func(m *quickfix.Message) { m.Header.SetString(34, "") },
		"logout":                    func(m *quickfix.Message) { m.Header.SetString(35, "5") },
	} {
		t.Run(name, func(t *testing.T) {
			for _, request := range []bool{false, true} {
				r := testRecovery(t)
				r.awaiting, r.requested = true, request
				m := peerLogon(1, testTime)
				change(m)
				if r.incoming(m, testPeer, testTime) == nil || r.retry || r.current.expected != 0 {
					t.Fatalf("invalid reply accepted or counted, reset in progress=%t", request)
				}
			}
		})
	}
}

func TestResetAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name, flag, next string
		seq              int
		accept           bool
	}{
		{"explicit", "Y", "", 1, true}, {"implicit", "", "", 1, true}, {"matching next", "", "2", 1, true},
		{"declined", "N", "2", 1, false}, {"wrong next", "", "3", 1, false}, {"invalid next", "", "?", 1, false},
		{"wrong sequence", "Y", "", 2, false}, {"forced", "", "", 1, false}, {"bad checksum", "", "", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRecovery(t)
			r.auto = tc.name != "forced"
			r.awaiting, r.requested = true, true
			m := peerLogon(tc.seq, testTime)
			if tc.flag != "" {
				m.Body.SetString(141, tc.flag)
			}
			if tc.next != "" {
				m.Body.SetString(789, tc.next)
			}
			if tc.name == "bad checksum" {
				wire := m.Bytes()
				wire[len(wire)-2] = 'X'
				m = quickfix.NewMessage()
				if err := quickfix.ParseMessage(m, bytes.NewBuffer(wire)); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.incoming(m, testPeer, testTime); (err == nil) != tc.accept {
				t.Fatalf("unexpected decision: %v", err)
			}
			if r.store.original.NextTargetMsgSeqNum() != 4176 {
				t.Fatal("reset committed before OnLogon")
			}
		})
	}
}

type failingResetStore struct{ quickfix.MessageStore }

func (failingResetStore) Reset() error { return errors.New("disk failure") }

func TestResetCommitFailureKeepsClientUnavailable(t *testing.T) {
	app := NewApplication()
	r := testRecovery(t)
	app.recovery = r
	stopped := make(chan struct{})
	r.stopClient = func() { close(stopped) }
	r.store.original = failingResetStore{r.store.original}
	r.previous.expected, r.nextReset, r.attempted = 4176, true, true
	r.outgoing(quickfix.NewMessage(), testPeer)
	if err := r.store.IncrNextSenderMsgSeqNum(); err != nil {
		t.Fatal(err)
	}
	if err := r.incoming(peerLogon(1, testTime), testPeer, testTime); err != nil {
		t.Fatal(err)
	}
	app.OnLogon(testPeer)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("engine not stopped")
	}
	if app.IsLoggedOn() || app.WaitForLogon(t.Context()) == nil {
		t.Fatal("client ready after failed commit")
	}
}

func TestAutomaticMode(t *testing.T) {
	for _, tc := range []struct {
		logon, logout, disconnect string
		auto, invalid             bool
	}{
		{"", "", "", true, false}, {"auto", "N", "N", true, false}, {"N", "", "", false, false},
		{"Y", "", "", false, false}, {"", "Y", "", false, false}, {"", "", "Y", false, false},
		{"auto", "Y", "", false, true}, {"auto", "", "Y", false, true}, {"unknown", "", "", false, true},
	} {
		s := quickfix.NewSessionSettings()
		for key, value := range map[string]string{"ResetOnLogon": tc.logon, "ResetOnLogout": tc.logout, "ResetOnDisconnect": tc.disconnect} {
			if value != "" {
				s.Set(key, value)
			}
		}
		if auto, err := automaticMode(s); auto != tc.auto || (err != nil) != tc.invalid {
			t.Fatalf("%+v: auto=%t, err=%v", tc, auto, err)
		}
	}
}
