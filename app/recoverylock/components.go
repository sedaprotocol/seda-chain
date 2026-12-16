package recoverylock

import (
	"context"

	"google.golang.org/grpc"

	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"

	gogogrpc "github.com/cosmos/gogoproto/grpc"

	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// SendRestriction permits bank debits from listed accounts only when the
// destination is the recovery address.
func (l *Lock) SendRestriction() banktypes.SendRestrictionFn {
	return func(ctx context.Context, from, to sdk.AccAddress, _ sdk.Coins) (sdk.AccAddress, error) {
		sctx := sdk.UnwrapSDKContext(ctx)
		if !l.active(sctx) || !l.Cfg.IsListed(from) || l.Cfg.IsRecovery(to) {
			return to, nil
		}
		return nil, lockedf("coins of %s may only go to the recovery address", from)
	}
}

// StakingBank guards liquid coins entering bonded or unbonding pools through
// the staking debit API.
type StakingBank struct {
	stakingtypes.BankKeeper
	L *Lock
}

// DelegateCoinsFromAccountToModule rejects listed delegators while active.
func (b StakingBank) DelegateCoinsFromAccountToModule(ctx context.Context, sender sdk.AccAddress, module string, amt sdk.Coins) error {
	if l := b.L; l.active(sdk.UnwrapSDKContext(ctx)) && l.Cfg.IsListed(sender) {
		return lockedf("%s may not delegate", sender)
	}
	return b.BankKeeper.DelegateCoinsFromAccountToModule(ctx, sender, module, amt)
}

// Router rejects listed signers in internal SDK messages, including nested
// authz messages. Top-level transaction messages use the BaseApp router and
// pass through Decorator, which validates the fee payer, and top-level
// contract executes are checked again by WasmMsgServer.
type Router struct {
	Inner baseapp.MessageRouter
	L     *Lock
}

// Handler returns the inner handler wrapped with the lock check.
func (r Router) Handler(msg sdk.Msg) baseapp.MsgServiceHandler { return r.wrap(r.Inner.Handler(msg)) }

// HandlerByTypeURL returns the inner handler wrapped with the lock check.
func (r Router) HandlerByTypeURL(typeURL string) baseapp.MsgServiceHandler {
	return r.wrap(r.Inner.HandlerByTypeURL(typeURL))
}

func (r Router) wrap(h baseapp.MsgServiceHandler) baseapp.MsgServiceHandler {
	if h == nil {
		return nil
	}
	return func(ctx sdk.Context, msg sdk.Msg) (*sdk.Result, error) {
		if r.L.active(ctx) {
			if err := r.L.checkDispatch(ctx, msg); err != nil {
				return nil, err
			}
			ctx = ctx.WithValue(dispatchCheckedKey{}, msg)
		}
		return h(ctx, msg)
	}
}

// dispatchCheckedKey marks, in the context Router passes to the handler, the
// message that checkDispatch has just checked.
type dispatchCheckedKey struct{}

// wasmMsgService is the name of the wasm Msg service that MsgServices wraps.
const wasmMsgService = "cosmwasm.wasm.v1.Msg"

// MsgServices registers the Msg services of the modules on Inner, the
// BaseApp router, and wraps the wasm Msg service with WasmMsgServer.
type MsgServices struct {
	Inner gogogrpc.Server
	L     *Lock
}

// RegisterService registers ss on Inner, wrapped if it is the wasm Msg
// service.
func (r MsgServices) RegisterService(sd *grpc.ServiceDesc, ss any) {
	if s, ok := ss.(wasmtypes.MsgServer); ok && sd.ServiceName == wasmMsgService {
		ss = WasmMsgServer{MsgServer: s, L: r.L}
	}
	r.Inner.RegisterService(sd, ss)
}

// WasmMsgServer rechecks the Core registration, checksum and executor
// immediately before execution. An earlier message can migrate the contract
// after ante validation. Router checks internal messages at dispatch.
type WasmMsgServer struct {
	wasmtypes.MsgServer
	L *Lock
}

// ExecuteContract checks msg and runs it.
func (s WasmMsgServer) ExecuteContract(goCtx context.Context, msg *wasmtypes.MsgExecuteContract) (*wasmtypes.MsgExecuteContractResponse, error) {
	ctx := sdk.UnwrapSDKContext(goCtx)
	if s.L.active(ctx) {
		if checked, _ := ctx.Value(dispatchCheckedKey{}).(*wasmtypes.MsgExecuteContract); checked != msg {
			if sender, err := s.L.AddrBytes(msg.Sender); err == nil && s.L.Cfg.IsListed(sender) {
				if err := s.L.checkRule(ctx, msg, sender); err != nil {
					return nil, err
				}
			}
			if err := s.L.checkSpends(ctx, msg); err != nil {
				return nil, err
			}
		}
	}
	return s.MsgServer.ExecuteContract(goCtx, msg)
}

// Decorator checks the recovery policy before fee deduction, sponsorship,
// bypass checks and payout. BaseApp discards the ante cache on error.
type Decorator struct{ L *Lock }

// AnteHandle rejects a transaction that involves a listed address (as signer
// of a message at any depth or as fee payer) unless every message with a
// listed signer is allowed and the fee is paid by the configured fee payer
// set, without a fee granter, and is not zero. A listed fee granter of an
// otherwise unlisted transaction is refused by FeeGrants when the fee
// handler uses the allowance.
func (d Decorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	l := d.L
	if !l.active(ctx) {
		return next(ctx, tx, simulate)
	}
	msgs := tx.GetMsgs()
	if len(msgs) == 0 {
		// Nothing to check, and FeePayer() would panic on an empty signer
		// list. baseapp refuses transactions without messages before the
		// ante handler runs.
		return next(ctx, tx, simulate)
	}
	involved := false
	for _, m := range msgs {
		sub, err := l.checkMsg(ctx, m, false)
		if _, ok := m.(*distrtypes.MsgSetWithdrawAddress); ok && sub && len(msgs) != 1 {
			return ctx, lockedf("set withdraw address requires a separate transaction")
		}
		if err != nil {
			return ctx, err
		}
		involved = involved || sub
	}
	feeTx, ok := tx.(sdk.FeeTx)
	if !ok {
		if involved {
			return ctx, lockedf("transaction without fee information")
		}
		return next(ctx, tx, simulate)
	}
	var explicitPayer, granter string
	if protoTx, ok := tx.(interface{ GetProtoTx() *txtypes.Tx }); ok {
		fee := protoTx.GetProtoTx().GetAuthInfo().GetFee()
		explicitPayer = fee.GetPayer()
		granter = fee.GetGranter()
	}
	var payer []byte
	if explicitPayer != "" {
		var err error
		payer, err = l.AddrBytes(explicitPayer)
		if err != nil {
			return ctx, err
		}
	}
	if grantAddr, err := l.AddrBytes(granter); err == nil && l.Cfg.IsListed(grantAddr) {
		return ctx, lockedf("listed accounts cannot grant fees")
	}
	if l.Cfg.IsListed(payer) {
		involved = true
	}
	if involved {
		if explicitPayer == "" || !l.Cfg.IsFeePayer(payer) {
			return ctx, lockedf("fee must be paid by one of the configured fee payers")
		}
		if granter != "" {
			return ctx, lockedf("fee grants are not allowed")
		}
		fee := feeTx.GetFee()
		if len(fee) != 1 || fee[0].Denom != "aseda" || !fee[0].IsPositive() {
			return ctx, lockedf("fee must be positive in aseda")
		}
	}
	return next(ctx, tx, simulate)
}

// FeeGrants refuses fee allowances granted by listed accounts while the lock
// is active. The fee handlers call UseGrantedFees only on the routes that
// spend an allowance, so a granter field that a route leaves unused does not
// change the transaction.
type FeeGrants struct {
	ante.FeegrantKeeper
	L *Lock
}

// UseGrantedFees rejects a listed granter while active.
func (g FeeGrants) UseGrantedFees(ctx context.Context, granter, grantee sdk.AccAddress, fee sdk.Coins, msgs []sdk.Msg) error {
	if l := g.L; l.active(sdk.UnwrapSDKContext(ctx)) && l.Cfg.IsListed(granter) {
		return lockedf("fee grants of listed accounts are not allowed")
	}
	return g.FeegrantKeeper.UseGrantedFees(ctx, granter, grantee, fee, msgs)
}

// WrapAnte checks the recovery policy before the application ante handler.
func (l *Lock) WrapAnte(upstream sdk.AnteHandler) sdk.AnteHandler {
	d := Decorator{L: l}
	return func(ctx sdk.Context, tx sdk.Tx, simulate bool) (sdk.Context, error) {
		return d.AnteHandle(ctx, tx, simulate, upstream)
	}
}
