// These tests use the public client and a scripted TCP peer. All messages
// stay on loopback. Each test gets its own file store and session identity.
package fix_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/arass/go-fix-connector/fix"
	"github.com/quickfixgo/quickfix"
	"github.com/quickfixgo/quickfix/store/file"
)

type venue struct {
	t        *testing.T
	socket   *net.TCPListener
	id       quickfix.SessionID
	settings *quickfix.Settings
	client   *fix.Client
	deadline time.Time
	conn     net.Conn
	reader   *bufio.Reader
}

func startVenue(t *testing.T, interval string, options ...string) *venue {
	t.Helper()
	socket, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { socket.Close() })
	port := socket.Addr().(*net.TCPAddr).Port
	settings, err := quickfix.ParseSettings(strings.NewReader(fmt.Sprintf(`[DEFAULT]
HeartBtInt=30
ReconnectInterval=%s
FileStorePath=%s
[SESSION]
BeginString=FIX.4.4
SenderCompID=CERT%d
TargetCompID=RAPTOR
SocketConnectHost=127.0.0.1
SocketConnectPort=%d
`, interval, t.TempDir(), port, port)))
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range options {
		key, value, _ := strings.Cut(option, "=")
		settings.GlobalSettings().Set(key, value)
	}
	v := &venue{t: t, socket: socket, settings: settings, deadline: time.Now().Add(12 * time.Second)}
	for id := range settings.SessionSettings() {
		v.id = id
	}
	if err := socket.SetDeadline(v.deadline); err != nil {
		t.Fatal(err)
	}
	// Seed the same history a prior process would have left on disk.
	store := v.openStore()
	if err := store.SaveMessage(1, []byte("old replay record")); err != nil {
		t.Fatal(err)
	}
	if err := store.SetNextSenderMsgSeqNum(42); err != nil {
		t.Fatal(err)
	}
	if err := store.SetNextTargetMsgSeqNum(4176); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	v.client, err = fix.NewClient(settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.stop)
	if err := v.client.Start(); err != nil {
		t.Fatal(err)
	}
	return v
}

func (v *venue) openStore() quickfix.MessageStore {
	v.t.Helper()
	store, err := file.NewStoreFactory(v.settings).Create(v.id)
	if err != nil {
		v.t.Fatal(err)
	}
	return store
}

func (v *venue) stop() {
	if v.conn != nil {
		v.conn.Close()
	}
	v.client.Stop()
}

func (v *venue) accept(seq int, reset bool) {
	v.t.Helper()
	conn, err := v.socket.Accept()
	if err != nil {
		v.t.Fatal(err)
	}
	if v.conn != nil {
		v.conn.Close()
	}
	v.conn, v.reader = conn, bufio.NewReader(conn)
	if err := conn.SetDeadline(v.deadline); err != nil {
		v.t.Fatal(err)
	}
	m := v.read("A", seq)
	flag, _ := m.Body.GetBool(141)
	if flag != reset || m.Body.Has(141) != reset {
		v.t.Fatalf("expected reset=%t, got %s", reset, m)
	}
}

func (v *venue) read(kind string, seq int) *quickfix.Message {
	v.t.Helper()
	var buf bytes.Buffer
	for buf.Len() < 4096 {
		field, err := v.reader.ReadBytes(1)
		if err != nil {
			v.t.Fatal(err)
		}
		buf.Write(field)
		if bytes.HasPrefix(field, []byte("10=")) {
			break
		}
	}
	m := quickfix.NewMessage()
	if err := quickfix.ParseMessage(m, &buf); err != nil {
		v.t.Fatal(err)
	}
	n, _ := m.Header.GetInt(34)
	if n != seq || !m.IsMsgTypeOf(kind) {
		v.t.Fatalf("expected 35=%s 34=%d, got %s", kind, seq, m)
	}
	return m
}

func (v *venue) reply(kind string, seq int, fields ...map[quickfix.Tag]string) {
	v.t.Helper()
	m := quickfix.NewMessage()
	m.Header.SetString(8, v.id.BeginString)
	m.Header.SetString(35, kind)
	m.Header.SetInt(34, seq)
	m.Header.SetString(49, v.id.TargetCompID)
	m.Header.SetString(56, v.id.SenderCompID)
	m.Header.SetString(52, time.Now().UTC().Format("20060102-15:04:05.000000"))
	if kind == "A" {
		m.Body.SetInt(98, 0)
		m.Body.SetInt(108, 30)
	}
	for _, extra := range fields {
		for key, value := range extra {
			m.Body.SetString(key, value)
		}
	}
	if _, err := v.conn.Write(m.Bytes()); err != nil {
		v.t.Fatal(err)
	}
}

func (v *venue) ready() {
	v.t.Helper()
	ctx, cancel := context.WithDeadline(context.Background(), v.deadline)
	defer cancel()
	if err := v.client.WaitForLogon(ctx); err != nil {
		v.t.Fatal(err)
	}
}

// Read the files after shutdown, independently of the wrapper and engine.
func (v *venue) checkHistory(sender, target int, old bool) {
	v.t.Helper()
	v.stop()
	store := v.openStore()
	defer store.Close()
	records, err := store.GetMessages(1, 1)
	if err != nil || len(records) != 1 {
		v.t.Fatalf("history: %q, %v", records, err)
	}
	if old && string(records[0]) != "old replay record" || !old && !bytes.Contains(records[0], []byte("\x01141=Y\x01")) {
		v.t.Fatalf("unexpected history %q", records)
	}
	if store.NextSenderMsgSeqNum() != sender || store.NextTargetMsgSeqNum() != target {
		v.t.Fatalf("stored next counters %d/%d, want %d/%d", store.NextSenderMsgSeqNum(), store.NextTargetMsgSeqNum(), sender, target)
	}
}

func TestRaptorLowPairThenImplicitReset(t *testing.T) {
	t.Parallel()
	v := startVenue(t, "2")
	v.accept(42, false)
	start := time.Now()
	v.reply("A", 17)
	v.read("5", 43) // QuickFIX handles the first mismatch normally.
	v.accept(44, false)
	if time.Since(start) < 1900*time.Millisecond {
		t.Fatal("ordinary retry was shortened")
	}
	start = time.Now()
	v.reply("A", 20)
	v.read("5", 45)
	v.accept(1, true)
	if elapsed := time.Since(start); elapsed < 950*time.Millisecond || elapsed > 1900*time.Millisecond {
		t.Fatalf("expected a one-second reset retry, got %v", elapsed)
	}
	v.reply("A", 1) // Observed Raptor response, no 141 or 789.
	v.ready()
	v.reply("1", 2, map[quickfix.Tag]string{112: "after-reset"})
	heartbeat := v.read("0", 2)
	if ref, _ := heartbeat.Body.GetString(112); ref != "after-reset" {
		t.Fatal("missing TestReqID")
	}
	// Complete a peer-initiated Logout before Stop, so shutdown cannot
	// race the socket close and consume an extra outgoing sequence number.
	v.reply("5", 3)
	v.read("5", 3)
	v.checkHistory(4, 4, false)
}

func TestRaptorUnconfirmedReset(t *testing.T) {
	for _, name := range []string{"declined", "lost", "wrong next", "logout", "interrupted"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := startVenue(t, "150ms")
			v.accept(42, false)
			v.reply("A", 1)
			v.read("5", 43)
			v.accept(1, true)
			switch name {
			case "declined":
				v.reply("A", 1, map[quickfix.Tag]string{141: "N"})
			case "lost":
				v.conn.Close()
			case "wrong next":
				v.reply("A", 1, map[quickfix.Tag]string{789: "9"})
			case "logout":
				v.reply("5", 1, map[quickfix.Tag]string{58: "Invalid password"})
			case "interrupted":
				v.checkHistory(44, 4176, true)
				return
			}
			// More low replies cannot spend another reset until a success.
			v.accept(44, false)
			v.reply("A", 7)
			v.read("5", 45)
			v.accept(46, false)
			v.reply("A", 10)
			v.read("5", 47)
			v.accept(48, false)
			v.checkHistory(49, 4176, true)
		})
	}
}

func TestRaptorInterruptedPairAndRearm(t *testing.T) {
	t.Parallel()
	v := startVenue(t, "150ms")
	v.accept(42, false)
	v.reply("A", 17)
	v.read("5", 43)
	v.accept(44, false)
	v.reply("5", 1, map[quickfix.Tag]string{58: "Authentication failed"})
	v.accept(45, false)
	v.reply("A", 20)
	v.read("5", 46)
	v.accept(47, false)
	v.reply("A", 1, map[quickfix.Tag]string{141: "Y"})
	v.accept(1, true)
	v.reply("A", 1, map[quickfix.Tag]string{141: "N"})
	v.accept(48, false)
	v.reply("A", 4176)
	v.ready()
	v.conn.Close()
	v.accept(49, false)
	v.reply("A", 1)
	v.read("5", 50)
	v.accept(1, true)
	v.reply("A", 1, map[quickfix.Tag]string{789: "2"})
	v.ready()
	v.reply("5", 2)
	v.read("5", 2)
	v.checkHistory(3, 3, false)
}

func TestRaptorOrdinaryGapAndLiveReset(t *testing.T) {
	t.Parallel()
	v := startVenue(t, "150ms")
	v.accept(42, false)
	v.reply("A", 4178)
	resend := v.read("2", 43)
	if from, _ := resend.Body.GetInt(7); from != 4176 {
		t.Fatal("incorrect resend range")
	}
	v.reply("4", 4176, map[quickfix.Tag]string{123: "Y", 36: "4179"})
	v.reply("1", 4179, map[quickfix.Tag]string{112: "normal"})
	v.read("0", 44)
	v.reply("A", 1, map[quickfix.Tag]string{141: "Y"})
	v.read("5", 45)
	v.conn.Close()
	v.accept(46, false)
	v.checkHistory(47, 4180, true)
}

func TestRaptorTimeoutBreaksPairAndExplicitAckWorks(t *testing.T) {
	t.Parallel()
	v := startVenue(t, "150ms", "LogonTimeout=800ms", "ResetOnLogon=auto")
	v.accept(42, false)
	v.reply("A", 17)
	v.read("5", 43)
	v.accept(44, false)
	// Keep this socket open and silent until the initiator times out.
	v.accept(45, false)
	v.reply("A", 20)
	v.read("5", 46)
	v.accept(47, false)
	v.reply("A", 24)
	v.read("5", 48)
	v.accept(1, true)
	v.reply("A", 1, map[quickfix.Tag]string{141: "Y"})
	v.ready()
	v.reply("5", 2)
	v.read("5", 2)
	v.checkHistory(3, 3, false)
}
