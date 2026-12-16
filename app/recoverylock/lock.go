package recoverylock

import (
	"bytes"
	"context"
	"fmt"

	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"

	"cosmossdk.io/core/address"
	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/x/feegrant"

	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"

	"github.com/sedaprotocol/seda-chain/app/recoverylock/core"
	dataproxytypes "github.com/sedaprotocol/seda-chain/x/data-proxy/types"
	vestingtypes "github.com/sedaprotocol/seda-chain/x/vesting/types"
)

// ErrLocked covers rule violations, including Core contract messages that fail
// strict JSON validation. The lock returns ErrInvalidRequest for signer decoding
// errors at the top level or during dispatch, invalid MsgExec grantees, and nil
// or missing wrapped messages. For other nested signer decoding errors, ante
// still checks spends and leaves signer validation to the SDK.
var ErrLocked = errorsmod.Register("recoverylock", 1, "recovery lock")

// Lock bundles configuration, rules and the codecs it needs.
type Lock struct {
	Cfg   *core.Config
	Rules *core.Registry
	cdc   codec.Codec
	addr  address.Codec
	// wasm reads contract and code info for the contract exit rule.
	wasm             WasmReader
	coreRegistration func(context.Context) (string, error)
	// lastHeight returns the latest committed height (baseapp
	// LastBlockHeight). Used only in CheckTx when the context height is 0,
	// which happens right after a node restart.
	lastHeight func() int64
}

// New builds the SEDA recovery policy with the application codecs and keepers.
func New(cfg *core.Config, cdc codec.Codec, accAddr address.Codec, distr DistrReader, wasm WasmReader, lastHeight func() int64) *Lock {
	l := &Lock{Cfg: cfg, Rules: core.NewRegistry(), cdc: cdc, addr: accAddr, wasm: wasm, lastHeight: lastHeight}
	registerStandardRules(l, distr)
	return l
}

// AddrBytes decodes a bech32 account address with the chain's codec.
func (l *Lock) AddrBytes(s string) ([]byte, error) { return l.addr.StringToBytes(s) }

// active is the single entry check used by every component. In block
// execution it uses the block height and block time. In CheckTx the context
// carries the last committed height (0 right after a restart, then the
// committed height is used), so the next block is that height + 1; if the
// block time is unknown, expiry is ignored. Both only make the mempool
// stricter, never consensus.
func (l *Lock) active(ctx sdk.Context) bool {
	if l == nil || l.Cfg == nil {
		return false
	}
	if !ctx.IsCheckTx() {
		return l.Cfg.Active(ctx.BlockHeight(), ctx.BlockTime().Unix())
	}
	h := ctx.BlockHeight()
	if h == 0 && l.lastHeight != nil {
		h = l.lastHeight()
	}
	h++
	if ctx.BlockTime().IsZero() {
		return l.Cfg.HeightActive(h)
	}
	return l.Cfg.Active(h, ctx.BlockTime().Unix())
}

// checkMsg applies policy to a top-level message and its authz message tree.
func (l *Lock) checkMsg(ctx sdk.Context, msg sdk.Msg, nested bool) (bool, error) {
	remaining := codectypes.MaxUnpackAnySubCalls
	return l.checkMsgTree(ctx, msg, nested, codectypes.MaxUnpackAnyRecursionDepth, &remaining)
}

func (l *Lock) checkMsgTree(ctx sdk.Context, msg sdk.Msg, nested bool, depth int, remaining *int) (bool, error) {
	if depth == 0 || *remaining == 0 {
		return false, lockedf("authz messages exceed the SDK unpacking limits")
	}
	*remaining--
	if exec, ok := msg.(*authz.MsgExec); ok {
		grantee, err := l.AddrBytes(exec.Grantee)
		if err != nil {
			return false, errorsmod.Wrap(sdkerrors.ErrInvalidRequest, err.Error())
		}
		if l.Cfg.IsListed(grantee) {
			return true, lockedf("listed accounts require a top-level recovery message")
		}
		for _, packed := range exec.Msgs {
			if packed == nil {
				return false, sdkerrors.ErrInvalidRequest.Wrap("nil authz message")
			}
			inner, ok := packed.GetCachedValue().(sdk.Msg)
			if !ok {
				return false, sdkerrors.ErrInvalidRequest.Wrap("unpacked authz message is missing")
			}
			involved, err := l.checkMsgTree(ctx, inner, true, depth-1, remaining)
			if err != nil {
				return involved, err
			}
		}
		return false, nil
	}

	signers, _, err := l.cdc.GetMsgV1Signers(msg)
	if err != nil {
		if nested {
			// The SDK checks signer decoding before dispatching authz messages.
			return false, l.checkSpends(ctx, msg)
		}
		return false, errorsmod.Wrap(sdkerrors.ErrInvalidRequest, err.Error())
	}
	involved := false
	for _, signer := range signers {
		if !l.Cfg.IsListed(signer) {
			continue
		}
		involved = true
		if nested {
			return true, lockedf("listed accounts require a top-level recovery message")
		}
		if err := l.checkRule(ctx, msg, signer); err != nil {
			return true, err
		}
	}
	return involved, l.checkSpends(ctx, msg)
}

// checkRule applies the rule registered for the type of msg to the listed
// signer.
func (l *Lock) checkRule(ctx sdk.Context, msg sdk.Msg, signer []byte) error {
	if err := l.Rules.Check(l.Cfg, ctx, sdk.MsgTypeURL(msg), msg, signer); err != nil {
		return errorsmod.Wrap(ErrLocked, err.Error())
	}
	return nil
}

// checkDispatch refuses a message with a listed signer in internal dispatch.
// The messages wrapped in an authz MsgExec are checked when authz dispatches
// each of them through the same router.
func (l *Lock) checkDispatch(ctx sdk.Context, msg sdk.Msg) error {
	signers, _, err := l.cdc.GetMsgV1Signers(msg)
	if err != nil {
		return errorsmod.Wrap(sdkerrors.ErrInvalidRequest, err.Error())
	}
	for _, s := range signers {
		if l.Cfg.IsListed(s) {
			return lockedf("listed accounts require a top-level recovery message")
		}
	}
	return l.checkSpends(ctx, msg)
}

func lockedf(format string, a ...any) error {
	return errorsmod.Wrap(ErrLocked, fmt.Sprintf(format, a...))
}

// checkSpends rejects clawbacks of listed accounts, fee grants to listed
// accounts and data proxy messages naming listed proxy keys while the lock is
// active, even for unlisted senders. It also rejects Core actions that use
// another sender's listed executor key and Core executes that fail strict JSON
// validation.
func (l *Lock) checkSpends(ctx sdk.Context, msg sdk.Msg) error {
	switch m := msg.(type) {
	case *vestingtypes.MsgClawback:
		if account, err := l.AddrBytes(m.AccountAddress); err == nil && l.Cfg.IsListed(account) {
			return lockedf("listed vesting accounts cannot be clawed back")
		}
	case *feegrant.MsgGrantAllowance:
		if grantee, err := l.AddrBytes(m.Grantee); err == nil && l.Cfg.IsListed(grantee) {
			return lockedf("fee grants to listed accounts are not allowed")
		}
	case *dataproxytypes.MsgRegisterDataProxy:
		return l.checkProxyKey(m.PubKey)
	case *dataproxytypes.MsgEditDataProxy:
		return l.checkProxyKey(m.PubKey)
	case *dataproxytypes.MsgTransferAdmin:
		return l.checkProxyKey(m.PubKey)
	case *wasmtypes.MsgExecuteContract:
		owner, err := coreExecutorOwner(m.Msg)
		if err == nil && !l.Cfg.IsListed(owner) {
			return nil
		}
		if l.isCoreContract(ctx, m.Contract) {
			if err != nil {
				return err
			}
			sender, err := l.AddrBytes(m.Sender)
			if err != nil || !bytes.Equal(sender, owner) {
				return lockedf("listed executor keys require their own recovery transaction")
			}
		}
	}
	return nil
}

func (l *Lock) checkProxyKey(key string) error {
	if l.Cfg.IsListed(secp256k1Address(key)) {
		return lockedf("data proxy changes for listed keys are not allowed")
	}
	return nil
}
