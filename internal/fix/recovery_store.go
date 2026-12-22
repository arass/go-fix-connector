// A provisional reset writes only to a temporary memory store. QuickFIX
// holds this wrapper for the session, so swapping its embedded store redirects
// every engine operation, including Reset, without copying the old history.
package fix

import (
	"errors"

	"github.com/quickfixgo/quickfix"
)

type recoveryStores struct {
	factory  quickfix.MessageStoreFactory
	recovery *logonRecovery
}

func (f *recoveryStores) Create(id quickfix.SessionID) (quickfix.MessageStore, error) {
	original, err := f.factory.Create(id)
	if err != nil {
		return nil, err
	}
	s := &recoveryStore{MessageStore: original, original: original}
	f.recovery.store = s
	return s, nil
}

type recoveryStore struct {
	quickfix.MessageStore
	original quickfix.MessageStore
}

// OnLogon is the first point where the engine has accepted the peer. The
// outgoing Logon has consumed sender 1. QuickFIX advances target 1 itself
// immediately after OnLogon, so doing it here would skip the first message.
func (s *recoveryStore) commit() error {
	if s.NextSenderMsgSeqNum() != 2 || s.NextTargetMsgSeqNum() != 1 {
		return errors.New("unexpected provisional FIX counters")
	}
	records, err := s.GetMessages(1, 1)
	if err != nil {
		return err
	}
	if err = s.original.Reset(); err != nil {
		return err
	}
	if len(records) == 0 {
		// PersistMessages=N advances the counter without saving message bytes.
		err = s.original.IncrNextSenderMsgSeqNum()
	} else {
		err = s.original.SaveMessageAndIncrNextSenderMsgSeqNum(1, records[0])
	}
	if err == nil {
		s.MessageStore = s.original
	}
	return err
}
