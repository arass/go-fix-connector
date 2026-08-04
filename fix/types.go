package fix

import internalfix "github.com/arass/fix-protocol-go-example/internal/fix"

// These aliases make the existing request structures the public API types.
// Aliases intentionally avoid allocating or copying into duplicate internal
// DTOs when a request is handed to the message builder.
type OrderParams = internalfix.OrderParams
type OrderRef = internalfix.OrderRef
type OrderStatusRequestParams = internalfix.OrderStatusRequestParams
type ReplaceOrderParams = internalfix.ReplaceOrderParams
type CancelOrderParams = internalfix.CancelOrderParams
type MultilegOrderParams = internalfix.MultilegOrderParams
type MultilegLegParams = internalfix.MultilegLegParams
type Handlers = internalfix.Handlers
type ExecutionReport = internalfix.ExecutionReport
type OrderCancelReject = internalfix.OrderCancelReject
type SessionReject = internalfix.SessionReject
type SessionEvent = internalfix.SessionEvent
type UnhandledMessage = internalfix.UnhandledMessage

// Only values needed to construct the supported requests are re-exported.
// Raw FIX tags, message types, and engine implementation constants stay private.
const (
	SideBuy       = internalfix.SideBuy
	SideSell      = internalfix.SideSell
	SideSellShort = internalfix.SideSellShort

	OrdTypeMarket        = internalfix.OrdTypeMarket
	OrdTypeLimit         = internalfix.OrdTypeLimit
	OrdTypeStop          = internalfix.OrdTypeStop
	OrdTypeStopLimit     = internalfix.OrdTypeStopLimit
	OrdTypeMarketOnClose = internalfix.OrdTypeMarketOnClose
	OrdTypeLimitOnClose  = internalfix.OrdTypeLimitOnClose

	SecurityTypeOption   = internalfix.SecurityTypeOption
	SecurityTypeCommon   = internalfix.SecurityTypeCommon
	SecurityTypeMultileg = internalfix.SecurityTypeMultileg

	PutOrCallPut  = internalfix.PutOrCallPut
	PutOrCallCall = internalfix.PutOrCallCall

	OpenCloseOpen  = internalfix.OpenCloseOpen
	OpenCloseClose = internalfix.OpenCloseClose

	SettlmntTypRegular       = internalfix.SettlmntTypRegular
	SettlmntTypCash          = internalfix.SettlmntTypCash
	SettlmntTypNextDay       = internalfix.SettlmntTypNextDay
	SettlmntTypTplus2        = internalfix.SettlmntTypTplus2
	SettlmntTypTplus3        = internalfix.SettlmntTypTplus3
	SettlmntTypTplus4        = internalfix.SettlmntTypTplus4
	SettlmntTypFuture        = internalfix.SettlmntTypFuture
	SettlmntTypWhenIssued    = internalfix.SettlmntTypWhenIssued
	SettlmntTypSellersOption = internalfix.SettlmntTypSellersOption
	SettlmntTypTplus5        = internalfix.SettlmntTypTplus5

	ExecInstNotHeld = internalfix.ExecInstNotHeld
	ExecInstHeld    = internalfix.ExecInstHeld

	TimeInForceDay = internalfix.TimeInForceDay
	TimeInForceGTC = internalfix.TimeInForceGTC
	TimeInForceIOC = internalfix.TimeInForceIOC
	TimeInForceFOK = internalfix.TimeInForceFOK

	LegCFICodeCall   = internalfix.LegCFICodeCall
	LegCFICodePut    = internalfix.LegCFICodePut
	LegCFICodeEquity = internalfix.LegCFICodeEquity

	TradingSessionAM   = internalfix.TradingSessionAM
	TradingSessionPM   = internalfix.TradingSessionPM
	TradingSessionBoth = internalfix.TradingSessionBoth
)
