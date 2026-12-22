// This file adapts the single-session QuickFIX initiator to the recovery
// policy. The engine still owns TCP, TLS, Logon, replay and normal sequencing.
package fix

import (
	"errors"
	"strings"
	"time"

	"github.com/quickfixgo/quickfix"
	"github.com/quickfixgo/quickfix/config"
)

// NewInitiator receives a copy of the effective settings for one session.
// Changes to QuickFIX's timer and reset flag stay private to this client.
func (a *Application) NewInitiator(session *quickfix.SessionSettings, stores quickfix.MessageStoreFactory, logs quickfix.LogFactory, stop func()) (*quickfix.Initiator, error) {
	auto, err := automaticMode(session)
	if err != nil {
		return nil, err
	}
	r := &logonRecovery{auto: auto, stopClient: stop, maxAge: 120 * time.Second}
	if seconds, err := session.IntSetting(config.MaxLatency); err == nil && seconds > 0 && seconds < 120 {
		r.maxAge = time.Duration(seconds) * time.Second
	}
	a.recovery = r
	if auto {
		interval, err := reconnectInterval(session)
		if err != nil {
			return nil, err
		}
		// Use the shorter delay as the engine's fixed timer. The connection
		// loop waits the remaining time before starting that timer.
		session.Set(config.ReconnectInterval, min(interval, time.Second).String())
		session.Set(config.ResetOnLogon, "N")
		a.stopRetry = make(chan struct{})
		logs = &reconnectLogs{LogFactory: logs, recovery: r, ordinary: interval, stop: a.stopRetry}
	}
	settings := quickfix.NewSettings()
	if _, err := settings.AddSession(session); err != nil {
		return nil, err
	}
	return quickfix.NewInitiator(a, &recoveryStores{stores, r}, settings, logs)
}

// An explicit QuickFIX lifecycle reset remains an opt-in, unconditional
// operation. Mixing it with provisional recovery would defeat rollback.
func automaticMode(s *quickfix.SessionSettings) (bool, error) {
	logout, _ := s.BoolSetting(config.ResetOnLogout)
	disconnect, _ := s.BoolSetting(config.ResetOnDisconnect)
	value, _ := s.Setting(config.ResetOnLogon)
	if !s.HasSetting(config.ResetOnLogon) {
		return !logout && !disconnect, nil
	}
	switch strings.ToLower(value) {
	case "auto":
		if logout || disconnect {
			return false, errors.New("ResetOnLogon=auto conflicts with ResetOnLogout=Y or ResetOnDisconnect=Y")
		}
		return true, nil
	case "n", "y":
		return false, nil
	default:
		return false, errors.New("ResetOnLogon must be auto, Y or N")
	}
}

// Match QuickFIX's 30-second default and support both seconds and Go durations.
func reconnectInterval(s *quickfix.SessionSettings) (time.Duration, error) {
	if !s.HasSetting(config.ReconnectInterval) {
		return 30 * time.Second, nil
	}
	d, err := s.DurationSetting(config.ReconnectInterval)
	if err != nil {
		seconds, err := s.IntSetting(config.ReconnectInterval)
		if err != nil {
			return 0, err
		}
		d = time.Duration(seconds) * time.Second
	}
	if d <= 0 {
		return 0, errors.New("ReconnectInterval must be positive")
	}
	return d, nil
}

// QuickFIX/Go v0.9.10 has no per-attempt timer or dial callback. Its initiator
// synchronously emits this event once after *every* attempt, including a failed
// TCP/TLS dial with no ToAdmin or OnLogout. Only this exact engine format is
// observed. Peer text and disconnect diagnostics never authorize a reset.
// The loopback tests exercise this dependency when upgrading QuickFIX.
type reconnectLogs struct {
	quickfix.LogFactory
	recovery *logonRecovery
	ordinary time.Duration
	stop     <-chan struct{}
}

func (f *reconnectLogs) CreateSessionLog(id quickfix.SessionID) (quickfix.Log, error) {
	l, err := f.LogFactory.CreateSessionLog(id)
	if err != nil {
		return nil, err
	}
	return &reconnectLog{l, f}, nil
}

type reconnectLog struct {
	quickfix.Log
	settings *reconnectLogs
}

func (l *reconnectLog) OnEventf(format string, args ...interface{}) {
	if format != "Reconnecting in %v" {
		l.Log.OnEventf(format, args...)
		return
	}
	f := l.settings
	delay := f.recovery.reconnectDelay(f.ordinary)
	l.Log.OnEventf(format, delay)
	extra := delay - min(f.ordinary, time.Second)
	if extra > 0 {
		timer := time.NewTimer(extra)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-f.stop:
		}
	}
}

// Rotate evidence between attempts, including those that never sent a Logon.
// The session goroutine has closed its writer before this event. The next
// connection cannot start until this method returns.
func (r *logonRecovery) reconnectDelay(ordinary time.Duration) time.Duration {
	r.previous, r.current = r.current, lowLogon{}
	r.nextReset, r.retry = r.retry, false
	if r.nextReset {
		r.attempted = true
		return time.Second
	}
	return ordinary
}

// CancelReconnect lets Stop interrupt the extra delay before joining the
// engine goroutines. The public client serializes Stop calls.
func (a *Application) CancelReconnect() {
	if a.stopRetry != nil {
		close(a.stopRetry)
	}
}
