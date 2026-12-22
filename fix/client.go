// Package fix provides the small, supported public API for this FIX client.
//
// The quickfixgo Application implementation and FIX message-building details
// remain in internal/fix. Applications importing this module work with Client
// and the request structures re-exported by this package instead of depending
// on engine callbacks, session state, or raw FIX tags.
package fix

import (
	"context"
	"errors"
	"fmt"
	"sync"

	internalfix "github.com/arass/go-fix-connector/internal/fix"
	"github.com/quickfixgo/quickfix"
	"github.com/quickfixgo/quickfix/config"
	"github.com/quickfixgo/quickfix/store/file"
)

// ErrAlreadyStarted is returned when Start is called more than once for the
// same Client. Create a new Client if a stopped FIX engine must be restarted.
var ErrAlreadyStarted = errors.New("FIX client has already been started")

// ErrNotLoggedOn means an application message was requested without a usable
// logged-on FIX session.
var ErrNotLoggedOn = errors.New("FIX client is not logged on")

// Option changes an advanced engine dependency while constructing a Client.
// Most callers need only NewClient(settings); the options mainly support CLI
// logging and specialized persistence.
type Option func(*clientOptions)

type clientOptions struct {
	storeFactory quickfix.MessageStoreFactory
	logFactory   quickfix.LogFactory
	handlers     Handlers
}

// WithHandlers registers structured callbacks for inbound FIX results. Reports
// may arrive concurrently and out of request order; use their FIX identifiers
// for correlation.
func WithHandlers(handlers Handlers) Option {
	return func(options *clientOptions) {
		options.handlers = handlers
	}
}

// WithMessageStoreFactory selects how quickfixgo persists sequence numbers and
// messages. This overrides FileStorePath. Without either, history is in memory.
func WithMessageStoreFactory(factory quickfix.MessageStoreFactory) Option {
	return func(options *clientOptions) {
		if factory != nil {
			options.storeFactory = factory
		}
	}
}

// WithLogFactory selects quickfixgo's protocol logger. The default discards
// engine logs so importing this package does not unexpectedly write FIX data.
func WithLogFactory(factory quickfix.LogFactory) Option {
	return func(options *clientOptions) {
		if factory != nil {
			options.logFactory = factory
		}
	}
}

// Client owns one quickfixgo initiator and exposes only the FIX calls supported
// by this project. Its fields are private so callers cannot alter engine state.
type Client struct {
	application *internalfix.Application
	initiator   *quickfix.Initiator

	mu      sync.Mutex
	started bool
	stopped bool
}

// NewClient constructs a FIX client from parsed quickfixgo session settings.
// Construction does not open a connection and never sends an order. Call Start
// and WaitForLogon before submitting requests.
func NewClient(settings *quickfix.Settings, options ...Option) (*Client, error) {
	if settings == nil {
		return nil, errors.New("FIX settings are required")
	}
	sessions := settings.SessionSettings()
	if sessionCount := len(sessions); sessionCount != 1 {
		return nil, fmt.Errorf("exactly one FIX session is supported; settings contain %d", sessionCount)
	}

	// SessionSettings returns a private copy with defaults applied.
	var session *quickfix.SessionSettings
	for _, effective := range sessions {
		session = effective
	}
	configuration := clientOptions{logFactory: quickfix.NewNullLogFactory()}
	for _, apply := range options {
		if apply != nil {
			apply(&configuration)
		}
	}

	if configuration.storeFactory == nil {
		configuration.storeFactory = quickfix.NewMemoryStoreFactory()
		if session.HasSetting(config.FileStorePath) {
			configuration.storeFactory = file.NewStoreFactory(settings)
		}
	}

	application := internalfix.NewApplication(configuration.handlers)
	client := &Client{application: application}
	initiator, err := application.NewInitiator(session, configuration.storeFactory, configuration.logFactory, client.Stop)
	if err != nil {
		application.Close()
		return nil, err
	}
	client.initiator = initiator
	return client, nil
}

// Start starts the network initiator. A successful start only begins connection
// attempts; use WaitForLogon to wait until the FIX session is ready.
func (c *Client) Start() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.started {
		return ErrAlreadyStarted
	}
	if c.stopped {
		return errors.New("a stopped FIX client cannot be restarted")
	}

	if err := c.initiator.Start(); err != nil {
		return err
	}
	c.started = true
	return nil
}

// WaitForLogon waits for a successful FIX logon. The context should normally
// include a timeout so startup cannot block forever when the server is offline.
func (c *Client) WaitForLogon(ctx context.Context) error {
	if ctx == nil {
		return errors.New("WaitForLogon requires a non-nil context")
	}

	c.mu.Lock()
	started := c.started
	stopped := c.stopped
	c.mu.Unlock()

	if !started {
		return errors.New("FIX client has not been started")
	}
	if stopped {
		return errors.New("FIX client has been stopped")
	}

	return c.application.WaitForLogon(ctx)
}

// Stop shuts down the FIX initiator. It is safe to call more than once.
func (c *Client) Stop() {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.stopped = true
	started := c.started
	c.mu.Unlock()

	if started {
		c.application.CancelReconnect()
		c.initiator.Stop()
	} else {
		// QuickFIX registers the session at construction, before Start.
		c.application.Unregister()
	}
	c.application.Close()
}

// DrainEvents waits for queued event handlers to finish. Call it after Stop
// when the application must observe final FIX callbacks before exiting. A
// context deadline prevents a stuck user handler from blocking forever.
func (c *Client) DrainEvents(ctx context.Context) error {
	return c.application.DrainEvents(ctx)
}

// SendOrder submits one supported single-leg order and returns the reference
// required by status, replace, and cancel requests.
func (c *Client) SendOrder(params OrderParams) (OrderRef, error) {
	if err := c.requireLoggedOn(); err != nil {
		return OrderRef{}, err
	}
	return c.application.SendOrder(params)
}

// SendMultilegOrder submits one supported multi-leg order.
func (c *Client) SendMultilegOrder(params MultilegOrderParams) (string, error) {
	if err := c.requireLoggedOn(); err != nil {
		return "", err
	}
	return c.application.SendMultilegOrder(params)
}

// SendOrderStatusRequest requests status for an explicitly identified order.
func (c *Client) SendOrderStatusRequest(params OrderStatusRequestParams) error {
	if err := c.requireLoggedOn(); err != nil {
		return err
	}
	return c.application.SendOrderStatusRequest(params)
}

// SendReplaceOrder sends a replacement request and returns its client order ID
// for correlation. It does not report the requested state as accepted; callers
// must wait for the server's FIX response.
func (c *Client) SendReplaceOrder(params ReplaceOrderParams) (string, error) {
	if err := c.requireLoggedOn(); err != nil {
		return "", err
	}
	return c.application.SendReplaceOrder(params)
}

// SendCancelOrder cancels an explicitly identified order.
func (c *Client) SendCancelOrder(params CancelOrderParams) (string, error) {
	if err := c.requireLoggedOn(); err != nil {
		return "", err
	}
	return c.application.SendCancelOrder(params)
}

func (c *Client) requireLoggedOn() error {
	c.mu.Lock()
	started := c.started
	stopped := c.stopped
	c.mu.Unlock()

	if !started || stopped || !c.application.IsLoggedOn() {
		return ErrNotLoggedOn
	}
	return nil
}
