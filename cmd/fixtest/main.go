package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arass/go-fix-connector/fix"

	"github.com/quickfixgo/quickfix"
)

// testDelay is the duration to pause between sending test orders in automatic mode.
const testDelay = 2 * time.Second

// defaultCertificationAccount preserves the certification tool's historical
// convenience behavior. The reusable library itself has no default account.
const defaultCertificationAccount = "FIX-TEST-ACCOUNT-1"

// runNonOptionsScenarios controls the stock, settlement, fractional, notional,
// extended-hours, and misc scenarios.
//
// Set this to false when you only want to run the options scenarios below.
const runNonOptionsScenarios = true

// Global variable for interactive mode, set via flag.
var interactiveMode bool

func main() {
	// 1. Define command line flags
	cfgFileName := flag.String("cfg", "config.cfg", "Path to config file")
	logonWait := flag.Duration("logon-wait", 2*time.Minute, "Total wait for initial FIX Logon, including reconnects")
	flag.BoolVar(&interactiveMode, "interactive", false, "Wait for ENTER between each test case")
	flag.Parse()
	if *logonWait <= 0 {
		log.Fatal("-logon-wait must be positive")
	}

	// 2. Open the configuration file
	cfg, err := os.Open(*cfgFileName)
	if err != nil {
		log.Fatalf("Critical Error: Could not open config file '%s': %s", *cfgFileName, err)
	}
	defer func() {
		if closeErr := cfg.Close(); closeErr != nil {
			log.Printf("Warning: Failed to close config file: %s", closeErr)
		}
	}()

	appSettings, err := quickfix.ParseSettings(cfg)
	if err != nil {
		log.Fatalf("Critical Error: Config file format is invalid: %s", err)
	}

	// 3. Create the public FIX client. Logging on is now always passive; no
	// special test-mode flag is needed to suppress stray demonstration orders.
	logFactory := &ConsoleLogFactory{}
	collector := newCertificationCollector()
	client, err := fix.NewClient(
		appSettings,
		fix.WithLogFactory(logFactory),
		fix.WithHandlers(newCertificationHandlers(collector)),
	)
	if err != nil {
		log.Fatalf("Critical Error: Could not create FIX client: %s", err)
	}

	if err := client.Start(); err != nil {
		log.Fatalf("Critical Error: Failed to start application: %s", err)
	}
	defer client.Stop()

	account := os.Getenv("ACCOUNT_NUMBER")
	if account == "" {
		account = defaultCertificationAccount
		log.Printf("TestRunner: ACCOUNT_NUMBER is not set; using certification account %q", account)
	}
	app := &certificationClient{
		Client:    client,
		account:   account,
		idPrefix:  fmt.Sprintf("%d", time.Now().UTC().UnixNano()),
		collector: collector,
	}

	// 4. Allow time for an ordinary retry (60s in the example) and a
	// provisional reset. LogonTimeout applies to each individual connection.
	log.Println("TestRunner: Waiting for FIX Logon...")
	logonContext, cancelLogonWait := context.WithTimeout(context.Background(), *logonWait)
	defer cancelLogonWait()
	if err := client.WaitForLogon(logonContext); err != nil {
		client.Stop()
		log.Fatalf("TestRunner: Failed waiting for logon: %s", err)
	}
	log.Println("TestRunner: Logged on. Starting scenarios...")

	// 5. Execute Scenarios (Categorized)
	reader := bufio.NewReader(os.Stdin)

	if runNonOptionsScenarios {
		testSides(app, reader)
		testOrderTypes(app, reader)
		testExecInst(app, reader)
		testSymbology(app, reader)
		testTIF(app, reader)
		testSettlement(app, reader)
		testFractional(app, reader)
		testNotional(app, reader)
		testExtendedHours(app, reader)
		testMisc(app, reader)
	}
	testOptions(app, reader) // New options test group
	testOptionsRQD(app, reader)
	testOptionsComplexRQD(app, reader)

	// 6. Keep running for a few seconds to see final responses
	log.Println("TestRunner: All scenarios sent. Waiting for responses...")
	time.Sleep(10 * time.Second)

	log.Println("TestRunner: Stopping FIX Client...")
	client.Stop()

	// Stop prevents new events from entering the dispatcher. Drain then waits
	// for every already-queued certification handler before evaluating the run,
	// so a final response cannot be mistaken for a timeout merely because its
	// asynchronous handler had not executed yet.
	drainContext, cancelDrain := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDrain()
	if err := client.DrainEvents(drainContext); err != nil {
		log.Printf("TestRunner: FIX event drain did not complete: %s", err)
	}
	collector.logSummary(time.Now().UTC())
}

// waitNext handles the pause between cases, supporting both automatic delay and interactive mode.
func waitNext(reader *bufio.Reader, scenarioName string) {
	if interactiveMode {
		log.Println(scenarioName)
		fmt.Printf("[INTERACTIVE] Press ENTER to run next step...")
		_, _ = reader.ReadString('\n')
	} else {
		time.Sleep(testDelay)
		log.Println(scenarioName)
	}
}

// certificationClient applies the certification account to each scenario while
// leaving account selection explicit in the reusable API. Production callers
// set OrderParams.Account independently for every order.
type certificationClient struct {
	*fix.Client
	account   string
	idPrefix  string
	idCounter atomic.Uint64
	collector *certificationCollector

	// scenarioMu protects the send-side scenario context. It is never used to
	// correlate responses; inbound correlation uses the IDs registered below.
	scenarioMu      sync.RWMutex
	currentScenario *scenarioDefinition
}

// beginScenario places the editable expectation immediately beside the test
// request while preserving the existing interactive/automatic pacing.
func (c *certificationClient) beginScenario(reader *bufio.Reader, scenario scenarioDefinition) {
	waitNext(reader, fmt.Sprintf("Scenario %s: %s", scenario.ID, scenario.Name))
	c.scenarioMu.Lock()
	c.currentScenario = &scenario
	c.scenarioMu.Unlock()
}

func (c *certificationClient) registerCurrentScenario(clientOrderID string) error {
	c.scenarioMu.RLock()
	scenario := c.currentScenario
	c.scenarioMu.RUnlock()
	if scenario == nil {
		return fmt.Errorf("certification expectation is missing for request %s", clientOrderID)
	}
	return c.collector.registerRequest(*scenario, clientOrderID, time.Now().UTC())
}

func (c *certificationClient) SendOrder(params fix.OrderParams) (fix.OrderRef, error) {
	if params.ClOrdID == "" {
		params.ClOrdID = c.nextClientOrderID("ORD")
	}
	if err := c.registerCurrentScenario(params.ClOrdID); err != nil {
		return fix.OrderRef{}, err
	}
	params.Account = c.account
	return c.Client.SendOrder(params)
}

func (c *certificationClient) SendMultilegOrder(params fix.MultilegOrderParams) (string, error) {
	if params.ClOrdID == "" {
		params.ClOrdID = c.nextClientOrderID("MLG")
	}
	if err := c.registerCurrentScenario(params.ClOrdID); err != nil {
		return "", err
	}
	params.Account = c.account
	return c.Client.SendMultilegOrder(params)
}

func (c *certificationClient) SendCancelOrder(params fix.CancelOrderParams) (string, error) {
	if params.ClOrdID == "" {
		params.ClOrdID = c.nextClientOrderID("CAN")
	}
	if err := c.registerCurrentScenario(params.ClOrdID); err != nil {
		return "", err
	}
	return c.Client.SendCancelOrder(params)
}

func (c *certificationClient) SendReplaceOrder(params fix.ReplaceOrderParams) (string, error) {
	if params.ClOrdID == "" {
		params.ClOrdID = c.nextClientOrderID("REPL")
	}
	if err := c.registerCurrentScenario(params.ClOrdID); err != nil {
		return "", err
	}
	return c.Client.SendReplaceOrder(params)
}

func (c *certificationClient) nextClientOrderID(kind string) string {
	sequence := c.idCounter.Add(1)
	return fmt.Sprintf("%s-%s-%d", kind, c.idPrefix, sequence)
}

// sendOrder sends an order whose reference is needed by a later certification
// step. A failure is reported without terminating the real-time FIX process.
func sendOrder(client *certificationClient, params fix.OrderParams) fix.OrderRef {
	order, err := client.SendOrder(params)
	if err != nil {
		log.Printf("TestRunner: Prerequisite order failed; dependent step will be skipped: %s", err)
		return fix.OrderRef{}
	}
	return order
}

// sendCancel sends a dependent cancel when its prerequisite order succeeded.
// Missing references are expected after a failed new-order send and are skipped
// rather than treated as a reason to stop the process.
func sendCancel(client *certificationClient, order fix.OrderRef) {
	if order.ClOrdID == "" {
		log.Printf("TestRunner: Skipping cancel because the prerequisite order was not sent")
		return
	}
	if _, err := client.SendCancelOrder(fix.CancelOrderParams{Order: order}); err != nil {
		log.Printf("TestRunner: Cancel request failed; continuing: %s", err)
	}
}

// sendReplace sends a dependent replacement without terminating the runner if
// either the prerequisite order or replacement fails.
func sendReplace(client *certificationClient, params fix.ReplaceOrderParams) {
	if params.Order.ClOrdID == "" {
		log.Printf("TestRunner: Skipping replace because the prerequisite order was not sent")
		return
	}
	_, err := client.SendReplaceOrder(params)
	if err != nil {
		log.Printf("TestRunner: Replace request failed; continuing: %s", err)
	}
}

func testSides(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: SIDES ---")
	app.beginScenario(r, scenarioDefinition{ID: "1", Name: "Buy AAPL MKT", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay})

	app.beginScenario(r, scenarioDefinition{ID: "2", Name: "Sell AAPL 300 GTC", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideSell, Qty: "1", OrdType: fix.OrdTypeLimit, LimitPrice: "300", TIF: fix.TimeInForceGTC})

	app.beginScenario(r, scenarioDefinition{ID: "3", Name: "Sell Short QQQ 650", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "QQQ", Side: fix.SideSellShort, Qty: "1", OrdType: fix.OrdTypeLimit, LimitPrice: "650", TIF: fix.TimeInForceDay})
}

func testOrderTypes(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: ORDER TYPE ---")
	app.beginScenario(r, scenarioDefinition{ID: "4", Name: "MKT - Buy 1 AAPL", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay})

	app.beginScenario(r, scenarioDefinition{ID: "5", Name: "Stop - Buy 1 BRK.B @ 500", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "BRK.B", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeStop, StopPrice: "500", TIF: fix.TimeInForceDay})

	app.beginScenario(r, scenarioDefinition{ID: "6", Name: "Stop Limit - Buy 1 BABA @ 150 STP 150 LMT", Expectation: expectAccepted()})
	app.SendOrder(fix.OrderParams{Symbol: "BABA", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeStopLimit, StopPrice: "150", LimitPrice: "150", TIF: fix.TimeInForceDay})

	app.beginScenario(r, scenarioDefinition{ID: "7", Name: "Market on close", Expectation: expectAccepted()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarketOnClose, TIF: fix.TimeInForceDay})

	app.beginScenario(r, scenarioDefinition{ID: "8", Name: "Limit on close", Expectation: expectAccepted()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeLimitOnClose, LimitPrice: "150", TIF: fix.TimeInForceDay})
}

func testExecInst(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: EXEC INST ---")
	app.beginScenario(r, scenarioDefinition{ID: "10", Name: "Not Held - Buy 100 BKNG MKT", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "BKNG", Side: fix.SideBuy, Qty: "100", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, ExecInst: fix.ExecInstNotHeld})

	app.beginScenario(r, scenarioDefinition{ID: "11", Name: "Held - Buy 1 AAPL MKT", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, ExecInst: fix.ExecInstHeld})
}

func testSymbology(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: SYMBOLOGY ---")
	app.beginScenario(r, scenarioDefinition{ID: "12", Name: "Symbol Suffix - Buy 1 BRK.B @ 500 STP", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "BRK.B", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeStop, StopPrice: "500", TIF: fix.TimeInForceDay})
}

func testTIF(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: TIF ---")
	app.beginScenario(r, scenarioDefinition{ID: "13", Name: "TIF Day - Buy 1 AAPL MKT", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay})

	app.beginScenario(r, scenarioDefinition{ID: "14", Name: "TIF GTC - Sell 1 AAPL 300 GTC", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideSell, Qty: "1", OrdType: fix.OrdTypeLimit, LimitPrice: "300", TIF: fix.TimeInForceGTC})

	app.beginScenario(r, scenarioDefinition{ID: "15", Name: "TIF IOC - Buy 1 AAPL MKT IOC", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceIOC})

	app.beginScenario(r, scenarioDefinition{ID: "16", Name: "TIF FOK - Buy 1 AAPL MKT FOK", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceFOK})
}

func testSettlement(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: SETTLEMENT ---")
	app.beginScenario(r, scenarioDefinition{ID: "17", Name: "Regular", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, SettlTyp: fix.SettlmntTypRegular})

	app.beginScenario(r, scenarioDefinition{ID: "18", Name: "Cash", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, SettlTyp: fix.SettlmntTypCash})

	app.beginScenario(r, scenarioDefinition{ID: "19", Name: "Next Day", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, SettlTyp: fix.SettlmntTypNextDay})

	app.beginScenario(r, scenarioDefinition{ID: "20", Name: "T+2", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, SettlTyp: fix.SettlmntTypTplus2})

	app.beginScenario(r, scenarioDefinition{ID: "21", Name: "T+3", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, SettlTyp: fix.SettlmntTypTplus3})

	app.beginScenario(r, scenarioDefinition{ID: "22", Name: "T+4", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, SettlTyp: fix.SettlmntTypTplus4})

	app.beginScenario(r, scenarioDefinition{ID: "23", Name: "Future", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, SettlTyp: fix.SettlmntTypFuture})

	app.beginScenario(r, scenarioDefinition{ID: "24", Name: "When Issued", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, SettlTyp: fix.SettlmntTypWhenIssued})

	app.beginScenario(r, scenarioDefinition{ID: "25", Name: "Sellers Option", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, SettlTyp: fix.SettlmntTypSellersOption})

	app.beginScenario(r, scenarioDefinition{ID: "26", Name: "T+5", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket, TIF: fix.TimeInForceDay, SettlTyp: fix.SettlmntTypTplus5})
}

func testFractional(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: FRACTIONAL ---")
	app.beginScenario(r, scenarioDefinition{ID: "38", Name: "Fractional MKT Buy .25 AMZN", Expectation: expectPartialFill()})
	app.SendOrder(fix.OrderParams{Symbol: "AMZN", Side: fix.SideBuy, Qty: ".25", OrdType: fix.OrdTypeMarket, IsFractional: true})

	app.beginScenario(r, scenarioDefinition{ID: "39", Name: "Fractional LMT Buy .99 TSLA @ 400", Expectation: expectPartialFill()})
	app.SendOrder(fix.OrderParams{Symbol: "TSLA", Side: fix.SideBuy, Qty: ".99", OrdType: fix.OrdTypeLimit, LimitPrice: "400", IsFractional: true})

	app.beginScenario(r, scenarioDefinition{ID: "40", Name: "Fractional GTC Buy .50 TSLA @ 401 LMT GTC", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "TSLA", Side: fix.SideBuy, Qty: ".50", OrdType: fix.OrdTypeLimit, LimitPrice: "401", TIF: fix.TimeInForceGTC, IsFractional: true})

	app.beginScenario(r, scenarioDefinition{ID: "41", Name: "Cancel Fractional Order", Expectation: expectCancelRejected()})
	order := sendOrder(app, fix.OrderParams{Symbol: "TSLA", Side: fix.SideBuy, Qty: ".50", OrdType: fix.OrdTypeLimit, LimitPrice: "401", TIF: fix.TimeInForceGTC, IsFractional: true})
	waitNext(r, "Confirm Cancel Fractional")
	sendCancel(app, order)

	app.beginScenario(r, scenarioDefinition{ID: "42", Name: "Replace Fractional Order", Expectation: expectCancelRejected()})
	order = sendOrder(app, fix.OrderParams{Symbol: "TSLA", Side: fix.SideBuy, Qty: ".10", OrdType: fix.OrdTypeLimit, LimitPrice: "402", IsFractional: true})
	waitNext(r, "Confirm Replace Fractional")
	sendReplace(app, fix.ReplaceOrderParams{Order: order, Qty: ".10", OrdType: fix.OrdTypeLimit, LimitPrice: "403"})
}

func testNotional(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: NOTIONAL ---")
	app.beginScenario(r, scenarioDefinition{ID: "43", Name: "Notional MKT Buy $100 TSLA", Expectation: expectAccepted()})
	app.SendOrder(fix.OrderParams{Symbol: "TSLA", Side: fix.SideBuy, Notional: "100", OrdType: fix.OrdTypeMarket})

	app.beginScenario(r, scenarioDefinition{ID: "44", Name: "Notional LMT Buy $135 TSLA @ 500", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "TSLA", Side: fix.SideBuy, Notional: "135", OrdType: fix.OrdTypeLimit, LimitPrice: "500"})

	app.beginScenario(r, scenarioDefinition{ID: "45", Name: "Notional GTC Buy $150 TSLA @ 450 LMT", Expectation: expectCanceled(false)})
	app.SendOrder(fix.OrderParams{Symbol: "TSLA", Side: fix.SideBuy, Notional: "150", OrdType: fix.OrdTypeLimit, LimitPrice: "450", TIF: fix.TimeInForceGTC})

	app.beginScenario(r, scenarioDefinition{ID: "46", Name: "Cancel Notional Order", Expectation: expectAccepted()})
	order := sendOrder(app, fix.OrderParams{Symbol: "TSLA", Side: fix.SideBuy, Notional: "175", OrdType: fix.OrdTypeMarket})
	waitNext(r, "Confirm Cancel Notional")
	sendCancel(app, order)

	app.beginScenario(r, scenarioDefinition{ID: "47", Name: "Replace Notional Order", Expectation: expectCancelRejected()})
	order = sendOrder(app, fix.OrderParams{Symbol: "TSLA", Side: fix.SideBuy, Notional: "180", OrdType: fix.OrdTypeMarket})
	waitNext(r, "Confirm Replace Notional")
	sendReplace(app, fix.ReplaceOrderParams{Order: order, Notional: "180", OrdType: fix.OrdTypeMarket})
}

func testExtendedHours(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: EXTENDED HOURS ---")
	app.beginScenario(r, scenarioDefinition{ID: "48", Name: "AM Only DIA", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "DIA", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeLimit, LimitPrice: "450", TradingSes: fix.TradingSessionAM})

	app.beginScenario(r, scenarioDefinition{ID: "49", Name: "PM Only DIA", Expectation: expectAccepted()})
	app.SendOrder(fix.OrderParams{Symbol: "DIA", Side: fix.SideBuy, Qty: "2", OrdType: fix.OrdTypeLimit, LimitPrice: "451", TradingSes: fix.TradingSessionPM})

	app.beginScenario(r, scenarioDefinition{ID: "50", Name: "All Sessions DIA", Expectation: expectAccepted()})
	app.SendOrder(fix.OrderParams{Symbol: "DIA", Side: fix.SideBuy, Qty: "3", OrdType: fix.OrdTypeLimit, LimitPrice: "452", TradingSes: fix.TradingSessionBoth})
}

func testOptions(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: OPTIONS ---")
	app.beginScenario(r, scenarioDefinition{ID: "51", Name: "Buy META Call Option (20260522, Strike 595)", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "META",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202605",
		MaturityDay:        "22",
		PutOrCall:          fix.PutOrCallCall,
		StrikePrice:        "595",
		ContractMultiplier: "100",
		Side:               fix.SideBuy,
		Qty:                "1",
		OrdType:            fix.OrdTypeMarket,
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})
	app.beginScenario(r, scenarioDefinition{ID: "52", Name: "Sell META Put Option (20260522, Strike 595)", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "META",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202605",
		MaturityDay:        "22",
		PutOrCall:          fix.PutOrCallPut,
		StrikePrice:        "595",
		ContractMultiplier: "100",
		Side:               fix.SideSell,
		Qty:                "1",
		OrdType:            fix.OrdTypeLimit,
		LimitPrice:         "1.50",
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseClose,
	})
}

func testOptionsRQD(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: OPTIONS RQD ---")

	app.beginScenario(r, scenarioDefinition{ID: "53 / S-001", Name: "BTO AAPL 20260717 270 Call MKT DAY", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "AAPL",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallCall,
		StrikePrice:        "270",
		ContractMultiplier: "100",
		Side:               fix.SideBuy,
		Qty:                "1",
		OrdType:            fix.OrdTypeMarket,
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "54 / S-002", Name: "BTO AAPL 20260717 275 Call LMT 4.20 DAY", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "AAPL",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallCall,
		StrikePrice:        "275",
		ContractMultiplier: "100",
		Side:               fix.SideBuy,
		Qty:                "1",
		OrdType:            fix.OrdTypeLimit,
		LimitPrice:         "4.20",
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "55 / S-003", Name: "BTO NVDA 20260717 215 Call LMT 8.50 GTC", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "NVDA",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallCall,
		StrikePrice:        "215",
		ContractMultiplier: "100",
		Side:               fix.SideBuy,
		Qty:                "5",
		OrdType:            fix.OrdTypeLimit,
		LimitPrice:         "8.50",
		TIF:                fix.TimeInForceGTC,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "56 / S-004", Name: "BTO NVDA 20260717 215 Call STP 19 DAY", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "NVDA",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallCall,
		StrikePrice:        "215",
		ContractMultiplier: "100",
		Side:               fix.SideBuy,
		Qty:                "1",
		OrdType:            fix.OrdTypeStop,
		StopPrice:          "19",
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "57 / S-005", Name: "BTO TSLA 20260717 380 Call STPLMT 6.50/6.75 DAY", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "TSLA",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallCall,
		StrikePrice:        "380",
		ContractMultiplier: "100",
		Side:               fix.SideBuy,
		Qty:                "1",
		OrdType:            fix.OrdTypeStopLimit,
		StopPrice:          "6.50",
		LimitPrice:         "6.75",
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "58 / S-006", Name: "BTO AAPL 20260717 270 Call MKT DAY Qty 2", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "AAPL",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallCall,
		StrikePrice:        "270",
		ContractMultiplier: "100",
		Side:               fix.SideBuy,
		Qty:                "2",
		OrdType:            fix.OrdTypeMarket,
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "59 / S-007", Name: "BTO NVDA 20260717 220 Call LMT 5 GTC Qty 10", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "NVDA",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallCall,
		StrikePrice:        "220",
		ContractMultiplier: "100",
		Side:               fix.SideBuy,
		Qty:                "10",
		OrdType:            fix.OrdTypeLimit,
		LimitPrice:         "5",
		TIF:                fix.TimeInForceGTC,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "60 / S-008", Name: "BTO TSLA 20260717 380 Call LMT 0.25 DAY then cancel", Expectation: expectCancelRejected()})
	optionOrder := sendOrder(app, fix.OrderParams{
		Symbol:             "TSLA",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallCall,
		StrikePrice:        "380",
		ContractMultiplier: "100",
		Side:               fix.SideBuy,
		Qty:                "1",
		OrdType:            fix.OrdTypeLimit,
		LimitPrice:         "0.25",
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})
	waitNext(r, "Scenario 60 / S-008: Cancel TSLA option order")
	sendCancel(app, optionOrder)

	app.beginScenario(r, scenarioDefinition{ID: "61 / S-009", Name: "STO NVDA 20260717 215 Put MKT DAY", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "NVDA",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallPut,
		StrikePrice:        "215",
		ContractMultiplier: "100",
		Side:               fix.SideSell,
		Qty:                "1",
		OrdType:            fix.OrdTypeMarket,
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "62 / S-010", Name: "STO NVDA 20260717 215 Put LMT 4 DAY", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "NVDA",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallPut,
		StrikePrice:        "215",
		ContractMultiplier: "100",
		Side:               fix.SideSell,
		Qty:                "1",
		OrdType:            fix.OrdTypeLimit,
		LimitPrice:         "4",
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "63 / S-011", Name: "STO TSLA 20260717 370 Put LMT 35 GTC", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "TSLA",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallPut,
		StrikePrice:        "370",
		ContractMultiplier: "100",
		Side:               fix.SideSell,
		Qty:                "2",
		OrdType:            fix.OrdTypeLimit,
		LimitPrice:         "35",
		TIF:                fix.TimeInForceGTC,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "64 / S-012", Name: "STO SPY 20260717 705 Put MKT DAY Qty 5", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "SPY",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallPut,
		StrikePrice:        "705",
		ContractMultiplier: "100",
		Side:               fix.SideSell,
		Qty:                "5",
		OrdType:            fix.OrdTypeMarket,
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseOpen,
	})

	app.beginScenario(r, scenarioDefinition{ID: "65 / S-013", Name: "BTC NVDA 20260717 215 Put MKT DAY", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "NVDA",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallPut,
		StrikePrice:        "215",
		ContractMultiplier: "100",
		Side:               fix.SideBuy,
		Qty:                "1",
		OrdType:            fix.OrdTypeMarket,
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseClose,
	})

	app.beginScenario(r, scenarioDefinition{ID: "66 / S-014", Name: "STC AAPL 20260717 270 Call MKT DAY", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{
		Symbol:             "AAPL",
		SecurityType:       fix.SecurityTypeOption,
		MaturityMonthYear:  "202607",
		MaturityDay:        "17",
		PutOrCall:          fix.PutOrCallCall,
		StrikePrice:        "270",
		ContractMultiplier: "100",
		Side:               fix.SideSell,
		Qty:                "1",
		OrdType:            fix.OrdTypeMarket,
		TIF:                fix.TimeInForceDay,
		TradingSes:         fix.TradingSessionBoth,
		OpenClose:          fix.OpenCloseClose,
	})
}

func testOptionsComplexRQD(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: OPTIONS COMPLEX RQD ---")

	app.beginScenario(r, scenarioDefinition{ID: "67", Name: "NVDA Debit Call Spread - Buy 250 Call / Sell 275 Call for 3.00 debit", Expectation: expectRejected()})
	app.SendMultilegOrder(fix.MultilegOrderParams{
		Symbol:     "NVDA",
		Side:       fix.SideBuy,
		Qty:        "1",
		OrdType:    fix.OrdTypeLimit,
		Price:      "3.00",
		TIF:        fix.TimeInForceDay,
		TradingSes: fix.TradingSessionBoth,
		Text:       "RQD Debit Spread: BTO 1 NVDA 20260717 250C, STO 1 NVDA 20260717 275C, net debit 3.00",
		Legs: []fix.MultilegLegParams{
			{
				LegRefID:           "BTO-250C",
				Symbol:             "NVDA",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodeCall,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "250",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "1",
				Side:               fix.SideBuy,
				PositionEffect:     fix.OpenCloseOpen,
			},
			{
				LegRefID:           "STO-275C",
				Symbol:             "NVDA",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodeCall,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "275",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "1",
				Side:               fix.SideSell,
				PositionEffect:     fix.OpenCloseOpen,
			},
		},
	})

	app.beginScenario(r, scenarioDefinition{ID: "68", Name: "AMZN Credit Put Spread - Sell 250 Put / Buy 240 Put for 4.00 credit", Expectation: expectRejected()})
	app.SendMultilegOrder(fix.MultilegOrderParams{
		Symbol:  "AMZN",
		Side:    fix.SideSell,
		Qty:     "1",
		OrdType: fix.OrdTypeLimit,
		// TRAFiX requires a negative Tag 44 for a net-credit spread.
		// A positive Tag 44 represents a debit, while zero represents an even order.
		Price:      "-4.00",
		TIF:        fix.TimeInForceDay,
		TradingSes: fix.TradingSessionBoth,
		Text:       "RQD Credit Spread: STO 1 AMZN 20260717 250P, BTO 1 AMZN 20260717 240P, net credit 4.00",
		Legs: []fix.MultilegLegParams{
			{
				LegRefID:           "STO-250P",
				Symbol:             "AMZN",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodePut,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "250",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "1",
				Side:               fix.SideSell,
				PositionEffect:     fix.OpenCloseOpen,
			},
			{
				LegRefID:           "BTO-240P",
				Symbol:             "AMZN",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodePut,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "240",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "1",
				Side:               fix.SideBuy,
				PositionEffect:     fix.OpenCloseOpen,
			},
		},
	})

	// This case mirrors the requested OCC symbols exactly:
	// META 260717C00670000 is the July 17, 2026 $670 call, and
	// META 260717C00690000 is the July 17, 2026 $690 call. Selling the lower
	// strike and buying the higher strike creates a call credit spread.
	app.beginScenario(r, scenarioDefinition{ID: "69", Name: "META Credit Call Spread - Sell 10 670 Calls / Buy 10 690 Calls for 7.50 credit", Expectation: expectRejected()})
	app.SendMultilegOrder(fix.MultilegOrderParams{
		Symbol:  "META",
		Side:    fix.SideSell,
		Qty:     "10",
		OrdType: fix.OrdTypeLimit,
		// Keep the credit sign in Tag 44 even though the package side is Sell.
		// This lets TRAFiX verify that mixed debit/credit prices are not inverted.
		Price:      "-7.50",
		TIF:        fix.TimeInForceDay,
		TradingSes: fix.TradingSessionBoth,
		Text:       "RQD Credit Spread: STO 10 META 20260717 670C, BTO 10 META 20260717 690C, net credit 7.50",
		Legs: []fix.MultilegLegParams{
			{
				LegRefID:           "STO-670C",
				Symbol:             "META",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodeCall,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "670",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "10",
				Side:               fix.SideSell,
				PositionEffect:     fix.OpenCloseOpen,
			},
			{
				LegRefID:           "BTO-690C",
				Symbol:             "META",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodeCall,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "690",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "10",
				Side:               fix.SideBuy,
				PositionEffect:     fix.OpenCloseOpen,
			},
		},
	})

	app.beginScenario(r, scenarioDefinition{ID: "70", Name: "XLY Covered Call - Buy 100 XLY / Sell 1 117 Call MKT", Expectation: expectRejected()})
	app.SendMultilegOrder(fix.MultilegOrderParams{
		Symbol:     "XLY",
		Side:       fix.SideBuy,
		Qty:        "1",
		OrdType:    fix.OrdTypeMarket,
		TIF:        fix.TimeInForceDay,
		TradingSes: fix.TradingSessionBoth,
		Text:       "RQD Covered Call: Buy 100 XLY, STO 1 XLY 20260717 117C at market",
		Legs: []fix.MultilegLegParams{
			{
				LegRefID:       "BUY-100-SH",
				Symbol:         "XLY",
				SecurityType:   fix.SecurityTypeCommon,
				RatioQty:       "100",
				Qty:            "100",
				Side:           fix.SideBuy,
				PositionEffect: fix.OpenCloseOpen,
			},
			{
				LegRefID:           "STO-117C",
				Symbol:             "XLY",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodeCall,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "117",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "1",
				Side:               fix.SideSell,
				PositionEffect:     fix.OpenCloseOpen,
			},
		},
	})

	app.beginScenario(r, scenarioDefinition{ID: "71", Name: "XLY Covered Call Roll - Buy close Jul 117 Call / Sell open Sep 117 Call for 4.50 debit", Expectation: expectRejected()})
	app.SendMultilegOrder(fix.MultilegOrderParams{
		Symbol:     "XLY",
		Side:       fix.SideBuy,
		Qty:        "1",
		OrdType:    fix.OrdTypeLimit,
		Price:      "4.50",
		TIF:        fix.TimeInForceDay,
		TradingSes: fix.TradingSessionBoth,
		Text:       "RQD Roll: BTC 1 XLY 20260717 117C, STO 1 XLY 20260918 117C, net debit 4.50",
		Legs: []fix.MultilegLegParams{
			{
				LegRefID:           "BTC-JUL-117C",
				Symbol:             "XLY",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodeCall,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "117",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "1",
				Side:               fix.SideBuy,
				PositionEffect:     fix.OpenCloseClose,
			},
			{
				LegRefID:           "STO-SEP-117C",
				Symbol:             "XLY",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodeCall,
				MaturityMonthYear:  "202609",
				MaturityDate:       "20260918",
				StrikePrice:        "117",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "1",
				Side:               fix.SideSell,
				PositionEffect:     fix.OpenCloseOpen,
			},
		},
	})

	app.beginScenario(r, scenarioDefinition{ID: "72", Name: "EWJ Married Put - Buy 100 EWJ / Buy 1 92 Put for 94.50 debit", Expectation: expectRejected()})
	app.SendMultilegOrder(fix.MultilegOrderParams{
		Symbol:     "EWJ",
		Side:       fix.SideBuy,
		Qty:        "1",
		OrdType:    fix.OrdTypeLimit,
		Price:      "94.50",
		TIF:        fix.TimeInForceDay,
		TradingSes: fix.TradingSessionBoth,
		Text:       "RQD Married Put: Buy 100 EWJ, BTO 1 EWJ 20260717 92P, net debit 94.50",
		Legs: []fix.MultilegLegParams{
			{
				LegRefID:       "BUY-100-SH",
				Symbol:         "EWJ",
				SecurityType:   fix.SecurityTypeCommon,
				CFICode:        fix.LegCFICodeEquity,
				RatioQty:       "100",
				Qty:            "100",
				Side:           fix.SideBuy,
				PositionEffect: fix.OpenCloseOpen,
			},
			{
				LegRefID:           "BTO-92P",
				Symbol:             "EWJ",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodePut,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "92",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "1",
				Side:               fix.SideBuy,
				PositionEffect:     fix.OpenCloseOpen,
			},
		},
	})

	app.beginScenario(r, scenarioDefinition{ID: "73", Name: "MSFT Debit Call Spread - Buy 425 Call / Sell 430 Call for 1.00 debit", Expectation: expectRejected()})
	app.SendMultilegOrder(fix.MultilegOrderParams{
		Symbol:     "MSFT",
		Side:       fix.SideBuy,
		Qty:        "1",
		OrdType:    fix.OrdTypeLimit,
		Price:      "1.00",
		TIF:        fix.TimeInForceDay,
		TradingSes: fix.TradingSessionBoth,
		Text:       "RQD Debit Spread: BTO 1 MSFT 20260717 425C, STO 1 MSFT 20260717 430C, net debit 1.00",
		Legs: []fix.MultilegLegParams{
			{
				LegRefID:           "BTO-425C",
				Symbol:             "MSFT",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodeCall,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "425",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "1",
				Side:               fix.SideBuy,
				PositionEffect:     fix.OpenCloseOpen,
			},
			{
				LegRefID:           "STO-430C",
				Symbol:             "MSFT",
				SecurityType:       fix.SecurityTypeOption,
				CFICode:            fix.LegCFICodeCall,
				MaturityMonthYear:  "202607",
				MaturityDate:       "20260717",
				StrikePrice:        "430",
				ContractMultiplier: "100",
				RatioQty:           "1",
				Qty:                "1",
				Side:               fix.SideSell,
				PositionEffect:     fix.OpenCloseOpen,
			},
		},
	})
}

func testMisc(app *certificationClient, r *bufio.Reader) {
	waitNext(r, "--- Group: MISC SCENARIOS ---")
	app.beginScenario(r, scenarioDefinition{ID: "27", Name: "Partial Fill & Cancel - Buy 1600 LCID MKT", Expectation: expectCanceled(true)})
	order := sendOrder(app, fix.OrderParams{Symbol: "LCID", Side: fix.SideBuy, Qty: "1600", OrdType: fix.OrdTypeMarket})
	waitNext(r, "Confirm Cancel Partial")
	sendCancel(app, order)

	app.beginScenario(r, scenarioDefinition{ID: "28", Name: "Full Fill", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket})

	app.beginScenario(r, scenarioDefinition{ID: "29", Name: "Cancel an Acknowledged Order", Expectation: expectCancelRejected()})
	order = sendOrder(app, fix.OrderParams{Symbol: "BRK.B", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeStop, StopPrice: "500"})
	waitNext(r, "Confirm Cancel Ack'd")
	sendCancel(app, order)

	app.beginScenario(r, scenarioDefinition{ID: "30", Name: "Increase Quantity and Price", Expectation: expectCancelRejected()})
	order = sendOrder(app, fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "2", OrdType: fix.OrdTypeLimit, LimitPrice: "450"})
	waitNext(r, "Confirm Replace (Increase)")
	sendReplace(app, fix.ReplaceOrderParams{Order: order, Qty: "3", OrdType: fix.OrdTypeLimit, LimitPrice: "450"})

	app.beginScenario(r, scenarioDefinition{ID: "31", Name: "Reject an order", Expectation: expectRejected()})
	app.SendOrder(fix.OrderParams{Symbol: "LCID", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeLimit, LimitPrice: "2500"})

	app.beginScenario(r, scenarioDefinition{ID: "32", Name: "Reject Cxl/Replace Request", Expectation: expectReplaced()})
	order = sendOrder(app, fix.OrderParams{Symbol: "LCID", Side: fix.SideBuy, Qty: "3", OrdType: fix.OrdTypeLimit, LimitPrice: "5"})
	waitNext(r, "Confirm Replace (Expect Reject)")
	sendReplace(app, fix.ReplaceOrderParams{Order: order, Qty: "3", OrdType: fix.OrdTypeLimit, LimitPrice: "5"})

	app.beginScenario(r, scenarioDefinition{ID: "33", Name: "Market to Limit", Expectation: expectReplaced()})
	order = sendOrder(app, fix.OrderParams{Symbol: "LCID", Side: fix.SideBuy, Qty: "2600", OrdType: fix.OrdTypeMarket})
	waitNext(r, "Confirm Replace (Mkt to Lmt)")
	sendReplace(app, fix.ReplaceOrderParams{Order: order, Qty: "2600", OrdType: fix.OrdTypeLimit, LimitPrice: "3.00"})

	app.beginScenario(r, scenarioDefinition{ID: "34", Name: "Limit to Market", Expectation: expectReplacedAndFilled()})
	order = sendOrder(app, fix.OrderParams{Symbol: "LCID", Side: fix.SideBuy, Qty: "5", OrdType: fix.OrdTypeLimit, LimitPrice: "5.02"})
	waitNext(r, "Confirm Replace (Lmt to Mkt)")
	sendReplace(app, fix.ReplaceOrderParams{Order: order, Qty: "5", OrdType: fix.OrdTypeMarket})

	app.beginScenario(r, scenarioDefinition{ID: "35", Name: "Done For Day", Expectation: expectAccepted()})
	app.SendOrder(fix.OrderParams{Symbol: "GRO", Side: fix.SideBuy, Qty: "2600", OrdType: fix.OrdTypeLimit, LimitPrice: "3.00"})

	app.beginScenario(r, scenarioDefinition{ID: "36", Name: "Unsolicited Cancel", Expectation: expectAccepted()})
	app.SendOrder(fix.OrderParams{Symbol: "GRO", Side: fix.SideBuy, Qty: "2700", OrdType: fix.OrdTypeLimit, LimitPrice: "2.99"})

	app.beginScenario(r, scenarioDefinition{ID: "37", Name: "ExecTransType New (Tag 20=0)", Expectation: expectFilled()})
	app.SendOrder(fix.OrderParams{Symbol: "AAPL", Side: fix.SideBuy, Qty: "1", OrdType: fix.OrdTypeMarket})
}

// -----------------------------------------------------------------------------
// REUSE LOG FACTORY FROM MAIN
// -----------------------------------------------------------------------------

type ConsoleLogFactory struct{}

func (f ConsoleLogFactory) Create() (quickfix.Log, error) {
	return &ConsoleLog{prefix: "GLOBAL"}, nil
}

func (f ConsoleLogFactory) CreateSessionLog(sessionID quickfix.SessionID) (quickfix.Log, error) {
	return &ConsoleLog{prefix: sessionID.String()}, nil
}

type ConsoleLog struct {
	prefix string
}

func (l *ConsoleLog) OnIncoming(msg []byte) {
	log.Printf("[%s] < %s", l.prefix, string(msg))
}

func (l *ConsoleLog) OnOutgoing(msg []byte) {
	log.Printf("[%s] > %s", l.prefix, string(msg))
}

func (l *ConsoleLog) OnEvent(msg string) {
	log.Printf("[%s] EVENT: %s", l.prefix, msg)
}

func (l *ConsoleLog) OnEventf(format string, a ...interface{}) {
	log.Printf("[%s] EVENT: %s", l.prefix, fmt.Sprintf(format, a...))
}
