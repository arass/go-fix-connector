# Go FIX API, Client, and Certification Tool

This project is a reusable Go API for applications that need to communicate
with a FIX server without building FIX messages or integrating directly with
`quickfixgo`. Applications work with ordinary Go request structures, methods,
and typed asynchronous events; the library handles the supported FIX 4.4
messages and session integration underneath.

The repository can be used in three ways:

1. **Go library**: Import the public `fix` package into another project to send
   supported orders, status requests, replacements, and cancels and to receive
   server events.
2. **FIX client**: Run the standard command to connect to a configured FIX
   session. It logs on passively and never sends a demonstration order.
3. **Certification tool**: Run `fixtest` to execute the included 50+
   counterparty certification scenarios.

The public API is intentionally small. Consumers import only `fix`; the FIX
engine callbacks, tag construction, and other implementation details remain
private under `internal/fix`.

## Features

* **Application-friendly API**: Use Go structs and methods instead of assembling
  FIX packets or working with numeric tags.
* **Typed server events**: Receive logon, logout, execution report, cancel
  reject, session reject, unhandled-message, and error events.
* **Real-time-safe correlation**: Every request has a caller-supplied `ClOrdID`;
  responses can be correlated even when they arrive out of order.
* **Supported order operations**: New single-leg and multileg orders, order
  status requests, cancel requests, and cancel/replace requests.
* **Order choices**: Market, Limit, Stop, Stop Limit, MOC, LOC, fractional,
  notional, extended-hours, and the other combinations exercised by the
  certification suite.
* **Advanced symbology**: Automatic suffix handling (for example, `BRK.B`
  becomes Tag 55 `BRK` and Tag 65 `B`).
* **Certification runner**: Automated and interactive execution of 50+ test
  cases.

## Project Structure

*   **`cmd/thisgofix/`**: Main application entry point.
*   **`cmd/fixtest/`**: Certification test runner entry point.
*   **`fix/`**: Small public API used by other Go projects and by both commands.
*   **`internal/fix/`**: Private quickfixgo callbacks and message-building details.
    *   `application.go`: Implements `quickfix.Application` and high-level order methods.
    *   `constants.go`: Centralized FIX tags, message types, and enum values.
    *   `utils.go`: Helper functions for human-readable console output and translations.
*   **`run-fix-cert.sh`**: Helper script to run the certification suite with arguments.
*   **`config.cfg`**: The FIX session configuration.
*   **`go.mod` / `go.sum`**: Dependency management.

## Add the API to a Go Project

```bash
go get github.com/arass/go-fix-connector
```

Application code should import:

```go
import "github.com/arass/go-fix-connector/fix"
```

Do not import `internal/fix`. It is deliberately private and may change without
being part of the supported API.

## Repository Prerequisites

You need **Go** installed on your computer.

1.  Open your terminal/command prompt.
2.  Type `go version` to check if it's installed.

### Download Dependencies

When working in this repository, download the dependencies with either option:

1.  Double-click `fix_dependencies.bat` (if on Windows).
2.  Or run `go mod tidy` in your terminal.

This downloads `quickfixgo` and the other dependencies recorded in `go.mod`.

## Configuration (`config.cfg`)

If you need to change the server details, edit `config.cfg`.

*   **SocketConnectHost**: The IP address of the server (e.g., `10.10.70.60`).
*   **SocketConnectPort**: The port number (e.g., `7605`).
*   **SenderCompID**: Your ID.
*   **TargetCompID**: The server's ID.

### Raptor sequence recovery

Copy `config.cfg.example` to `config.cfg` and fill in the session details.
Both commands and the Go client use the same Logon policy. Build with
`go build ./...`. Run `go run ./cmd/thisgofix -cfg config.cfg` for a passive
connection or `go run ./cmd/fixtest -cfg config.cfg` to submit certification
orders. The runner allows two minutes for initial recovery. Use
`-logon-wait 3m` for a longer window. Library callers choose their own
`WaitForLogon` deadline.

* `FileStorePath=store` now uses QuickFIX's file store for counters and
  replay messages. Earlier versions ignored this setting. Check for existing
  files for the session before upgrading. Without a path, the store is in
  memory. A library-supplied `WithMessageStoreFactory` takes precedence.
* `ResetOnLogon=auto` starts with the saved sequences. Ordinary retries use
  `ReconnectInterval` (60 seconds in the example). QuickFIX handles gaps,
  ResendRequest and SequenceReset (`35=4`). A fresh peer Logon at an unexpected
  sequence 1 or with `34=1,141=Y` triggers a single reset reconnect after one
  second. A normal Logon at the expected 1 needs no reset.
* Other low Logons must occur on two consecutive attempts. For example, with
  4176 expected, replies at 17 and 20 qualify if their SendingTimes increase.
  Only one reply counts per connection. A disconnect after a qualifying reply
  preserves it. A failed dial, timeout, Logout, authentication failure, invalid
  reply, change in expected sequence or restart breaks the pair.
* The reset Logon (`34=1,141=Y`) uses temporary memory. A fresh reply from
  the configured peer must have `34=1` and either `141=Y` or no tag 141.
  With 141 omitted, tag 789 must be absent or equal to 2. Explicit `141=N`
  declines the reset. Recovery rejects replay indicators and timestamps
  120 seconds or more from the local clock, or outside a stricter `MaxLatency`.
* Only after QuickFIX accepts the reset does the client replace previous replay
  history. Both directions continue at 2. Reconcile any missing executions
  separately. A failed attempt keeps the original history and resumes ordinary
  reconnects. Only a successful Logon or process restart rearms the attempt.
  If a disk error interrupts a confirmed reset, check the store before restarting.

Use `ResetOnLogon=N` to disable automatic recovery. `ResetOnLogon=Y` forces a
reset **before every attempt**, even if it fails. Leave `ResetOnLogout=N`
and `ResetOnDisconnect=N` at their defaults to preserve replay. Enabling
either disables the automatic default and conflicts with explicit `auto`.
The client declines unsolicited live reset Logons. Leave QuickFIX's separate
`ResetSeqTime` unset. Normal session schedule boundaries still apply.

The omitted-141 reply was observed in Raptor logs. The recovery exchange
has been tested with a simulated counterparty. Lee's next Raptor run should
confirm acceptance and traffic in both directions starting at 2.

## Use the API from Another Go Project

The following is a complete lifecycle example: load QuickFIX session settings,
create and start the client, wait for logon, send a request, consume typed
responses, and shut down cleanly.

Request structures pass directly to the private message builder, so the API
does not copy requests into duplicate internal objects.

```go
cfg, err := os.Open("config.cfg")
if err != nil {
	log.Fatal(err)
}
defer cfg.Close()

settings, err := quickfix.ParseSettings(cfg)
if err != nil {
	log.Fatal(err)
}

client, err := fix.NewClient(settings, fix.WithHandlers(fix.Handlers{
	OnExecutionReport: func(report fix.ExecutionReport) {
		// FIX responses can arrive out of order. Correlate them with ClOrdID,
		// OrigClOrdID, and OrderID rather than callback arrival order.
		log.Printf("order %s server ID %s status %s", report.ClOrdID, report.OrderID, report.OrdStatus)
	},
	OnError: func(err error) {
		log.Printf("malformed FIX event or handler error: %v", err)
	},
}))
if err != nil {
	log.Fatal(err)
}
if err := client.Start(); err != nil {
	log.Fatal(err)
}
defer client.Stop()

ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
defer cancel()
if err := client.WaitForLogon(ctx); err != nil {
	log.Fatal(err)
}

order, err := client.SendOrder(fix.OrderParams{
	ClOrdID: "YOUR-DURABLE-REQUEST-ID",
	Account: "CUSTOMER-ACCOUNT-123",
	Symbol:  "AAPL",
	Side:    fix.SideBuy,
	Qty:     "1",
	OrdType: fix.OrdTypeMarket,
	TIF:     fix.TimeInForceDay,
})
if err != nil {
	log.Fatal(err)
}
log.Printf("submitted order %s", order.ClOrdID)

// Follow-up calls identify their target explicitly. They never operate on a
// hidden "last order" or substitute a hardcoded symbol and side.
if _, err := client.SendCancelOrder(fix.CancelOrderParams{
	ClOrdID: "YOUR-CANCEL-REQUEST-ID",
	Order:   order,
}); err != nil {
	log.Fatal(err)
}
```

The caller owns every `ClOrdID` (FIX Tag 11). Production applications should
normally derive it from or store it with their durable order/request record.
The library requires the identifier but does not impose a company-specific
format or retain an order registry.

When shutting down, call `Stop` first and then drain final callbacks with a
deadline if the application must observe every queued event:

```go
client.Stop()

drainCtx, cancelDrain := context.WithTimeout(context.Background(), 5*time.Second)
defer cancelDrain()
if err := client.DrainEvents(drainCtx); err != nil {
	log.Printf("event drain incomplete: %v", err)
}
```

Imports for the example:

```go
import (
	"context"
	"log"
	"os"
	"time"

	"github.com/arass/go-fix-connector/fix"
	"github.com/quickfixgo/quickfix"
)
```

Logging on is passive: the library does not submit demonstration or test orders
automatically.

Event handlers run on one ordered dispatcher rather than quickfixgo's receive
callback. A slow handler therefore does not stop network message processing,
although handlers should still return promptly to prevent an event backlog.

The API returns after a request is handed to the FIX session; that does not mean
the server accepted the order. Treat the later execution report, cancel reject,
or session reject event as the server result. Responses may arrive out of
order, so correlate them by `ClOrdID`, `OrigClOrdID`, and `OrderID`, never by a
"last order" variable.

The API requires an account on order requests but deliberately leaves account
selection to the caller. This allows each production request to use a different
customer account. The library also leaves business-rule validation to the FIX
server so it can be used with counterparties whose rules differ.

## Run the Included Programs

### Certification Test Runner
To run the full suite of 50 scenarios:

```bash
# Automatic mode (1s delay between cases)
./run-fix-cert.sh

# Interactive mode (Waits for ENTER between every case)
./run-fix-cert.sh -interactive

```

### Main Application Runner
To run the standard application:

```bash
go run cmd/thisgofix/main.go
```

### Watching the Output

You should see output like this:

```
System: Starting FIX Client...
Session Created: FIX.4.4:MY_UAT->SERVER_UAT
Connection: Logged On to FIX.4.4:MY_UAT->SERVER_UAT
Action: Sending New Order Single (ID: ORD-167890000)...
...
--- [Execution Report] ---
Server Order ID: 12345
Event Type:      New (Accepted)
Current Status:  New
Filled Qty:      0
Remaining Qty:   100
...
```


### How to Stop the App

Press **Ctrl+C** in your terminal to stop the application gracefully.

### Certification Application
To run the certification application:

```bash
go run ./cmd/fixtest
```

## Certification Scenarios Covered

The `fixtest` runner executes scenarios categorized as follows:
1.  **SIDES**: Buy, Sell, Sell Short (with automatic Locate tags).
2.  **ORDER TYPES**: Market, Limit, Stop, Stop Limit, Market on Close, Limit on Close.
3.  **EXEC INST**: Not Held vs Held instructions.
4.  **TIF**: Day, GTC, IOC, FOK.
5.  **SETTLEMENT**: Regular through T+5, Cash, Next Day, Future.
6.  **FRACTIONAL**: Fractional quantity orders using the `FRAC` indicator.
7.  **NOTIONAL**: Dollar-based orders using Tag 152.
8.  **EXTENDED HOURS**: AM Only, PM Only, and All Sessions.
9.  **MISC**: Partial fills, cancels, price/qty modifications, and rejections.


### How to Stop the App

Press **Ctrl+C** in your terminal to stop the application gracefully.

## How to Run Tests

Run the unit and loopback tests without connecting to Raptor:

```bash
go test ./...
```


## Troubleshooting / Common Errors

### Error: `missing go.sum entry`
**Reason**: The library `quickfixgo` has not been downloaded to your computer yet.
**Fix**: Run `fix_dependencies.bat`.

### Error: `Connection refused`
**Reason**: The server might be down, or your firewall is blocking the connection.
**Fix**: Check if the Host and Port in `config.cfg` are correct.

### Error: `MsgSeqNum too low`
Compare the expected and received sequence numbers in the Logon logs.
Keep the replay files. If [automatic recovery](#raptor-sequence-recovery)
does not complete, coordinate the next sender and target numbers with the
counterparty before resetting either side.

### Tip: Understanding Order Status
**Always look at the ExecutionReport.**
Check `ExecType` (Tag 150), not just the message type, to know the true status of your orders.
*   `ExecType=0 (New)`: Order accepted.
*   `ExecType=8 (Rejected)`: Order failed.
*   `ExecType=F (Trade)`: Trade executed.

## Detailed Code Explanation

The `fix` package is the supported API boundary. The `internal/fix` package
contains private engine integration and message construction and should not be
imported by application code.
