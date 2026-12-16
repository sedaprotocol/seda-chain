package recoverylock

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	wasmkeeper "github.com/CosmWasm/wasmd/x/wasm/keeper"
	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"
	wasmvmtypes "github.com/CosmWasm/wasmvm/v2/types"

	storetypes "cosmossdk.io/store/types"

	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/codec"
	authcodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectestutil "github.com/cosmos/cosmos-sdk/codec/testutil"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/sedaprotocol/seda-chain/app/recoverylock/core"
	dataproxytypes "github.com/sedaprotocol/seda-chain/x/data-proxy/types"
	vestingtypes "github.com/sedaprotocol/seda-chain/x/vesting/types"
)

type componentFixture struct {
	lock                    *Lock
	ctx                     sdk.Context
	listed, recovery, other sdk.AccAddress
	payer, second           string
}

func componentSetup(t *testing.T) componentFixture {
	t.Helper()
	address := func(b byte) sdk.AccAddress { return bytes.Repeat([]byte{b}, core.AddrLen) }
	f := componentFixture{listed: address(1), recovery: address(2), other: address(3)}
	cfg, err := core.NewConfig([][]byte{f.listed}, f.recovery, [][]byte{address(4), address(5)}, 10, 100)
	require.NoError(t, err)
	reg := codectestutil.CodecOptions{AccAddressPrefix: AccountPrefix, ValAddressPrefix: "sedavaloper"}.NewInterfaceRegistry()
	wasmtypes.RegisterInterfaces(reg)
	dataproxytypes.RegisterInterfaces(reg)
	vestingtypes.RegisterInterfaces(reg)
	banktypes.RegisterInterfaces(reg)
	distrtypes.RegisterInterfaces(reg)
	stakingtypes.RegisterInterfaces(reg)
	authz.RegisterInterfaces(reg)
	f.lock = New(cfg, codec.NewProtoCodec(reg), authcodec.NewBech32Codec(AccountPrefix), withdrawDestination{f.listed}, nil, nil)
	f.ctx = sdk.Context{}.WithContext(context.Background()).WithBlockHeight(10).WithBlockTime(time.Unix(99, 0))
	f.payer = f.encode(t, address(4))
	f.second = f.encode(t, address(5))
	return f
}

func (f componentFixture) encode(t *testing.T, a sdk.AccAddress) string {
	t.Helper()
	s, err := f.lock.addr.BytesToString(a)
	require.NoError(t, err)
	return s
}

type componentTx struct {
	sdk.FeeTx
	msgs []sdk.Msg
	fee  txtypes.Fee
}

func (tx componentTx) GetMsgs() []sdk.Msg { return tx.msgs }
func (tx componentTx) GetFee() sdk.Coins  { return tx.fee.Amount }
func (tx componentTx) GetProtoTx() *txtypes.Tx {
	return &txtypes.Tx{AuthInfo: &txtypes.AuthInfo{Fee: &tx.fee}}
}

func sponsored(msg sdk.Msg, payer string) componentTx {
	return componentTx{msgs: []sdk.Msg{msg}, fee: txtypes.Fee{Payer: payer, Amount: sdk.NewCoins(sdk.NewInt64Coin("aseda", 1))}}
}

func checkAnte(t *testing.T, l *Lock, ctx sdk.Context, tx componentTx, allowed bool) {
	t.Helper()
	calls := 0
	ante := l.WrapAnte(func(c sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) { calls++; return c, nil })
	_, err := ante(ctx, tx, false)
	if allowed {
		require.NoError(t, err)
		require.Equal(t, 1, calls)
	} else {
		require.ErrorIs(t, err, ErrLocked)
		require.Zero(t, calls)
	}
}

func TestRecoveryLockAnte(t *testing.T) {
	f := componentSetup(t)
	from, to, other := f.encode(t, f.listed), f.encode(t, f.recovery), f.encode(t, f.other)
	send := &banktypes.MsgSend{FromAddress: from, ToAddress: to}
	for _, payer := range []string{f.payer, f.second} {
		checkAnte(t, f.lock, f.ctx, sponsored(send, payer), true)
	}
	for _, payer := range []string{"", from, other} {
		checkAnte(t, f.lock, f.ctx, sponsored(send, payer), false)
	}
	tx := sponsored(send, f.payer)
	tx.fee.Granter = other
	checkAnte(t, f.lock, f.ctx, tx, false)
	tx.fee.Granter = ""
	tx.fee.Amount = nil
	checkAnte(t, f.lock, f.ctx, tx, false)
	tx.fee.Amount = sdk.NewCoins(sdk.NewInt64Coin("other", 1))
	checkAnte(t, f.lock, f.ctx, tx, false)
	checkAnte(t, f.lock, f.ctx, componentTx{}, true)
	inner := authz.NewMsgExec(f.other, []sdk.Msg{send})
	inner.Grantee = other
	outer := authz.NewMsgExec(f.other, []sdk.Msg{&inner})
	outer.Grantee = other
	checkAnte(t, f.lock, f.ctx, sponsored(&outer, f.payer), false)
}

func TestRecoveryLockCheckTx(t *testing.T) {
	f := componentSetup(t)
	tx := sponsored(&banktypes.MsgSend{FromAddress: f.encode(t, f.listed), ToAddress: f.encode(t, f.other)}, f.payer)
	before := f.ctx.WithBlockHeight(9)
	checkAnte(t, f.lock, before, tx, true)
	checkAnte(t, f.lock, before.WithIsCheckTx(true), tx, false)
	checkAnte(t, f.lock, f.ctx, tx, false)
	checkAnte(t, f.lock, f.ctx.WithBlockTime(time.Unix(100, 0)), tx, true)
	restart := f.ctx.WithIsCheckTx(true).WithBlockHeight(0).WithBlockTime(time.Time{})
	last := int64(8)
	f.lock.lastHeight = func() int64 { return last }
	checkAnte(t, f.lock, restart, tx, true)
	last = 10
	checkAnte(t, f.lock, restart, tx, false)
}

func TestRecoveryLockRestriction(t *testing.T) {
	f := componentSetup(t)
	send := f.lock.SendRestriction()
	coins := sdk.NewCoins(sdk.NewInt64Coin("aseda", 1))
	for _, dest := range []sdk.AccAddress{f.other, authtypes.NewModuleAddress(authtypes.FeeCollectorName)} {
		_, err := send(f.ctx, f.listed, dest, coins)
		require.ErrorIs(t, err, ErrLocked)
	}
	for _, tc := range []struct {
		ctx      sdk.Context
		from, to sdk.AccAddress
	}{
		{f.ctx, f.listed, f.recovery}, {f.ctx, f.other, f.listed},
		{f.ctx.WithBlockHeight(9), f.listed, f.other}, {f.ctx.WithBlockTime(time.Unix(100, 0)), f.listed, f.other},
	} {
		got, err := send(tc.ctx, tc.from, tc.to, coins)
		require.NoError(t, err)
		require.Equal(t, tc.to, got)
	}
}

type delegationBank struct {
	stakingtypes.BankKeeper
	senders []sdk.AccAddress
}

func (b *delegationBank) DelegateCoinsFromAccountToModule(_ context.Context, sender sdk.AccAddress, _ string, _ sdk.Coins) error {
	b.senders = append(b.senders, sender)
	return nil
}

func TestRecoveryLockStakingGuard(t *testing.T) {
	f := componentSetup(t)
	inner := &delegationBank{}
	bank := StakingBank{BankKeeper: inner, L: f.lock}
	coins := sdk.NewCoins(sdk.NewInt64Coin("aseda", 1))
	require.ErrorIs(t, bank.DelegateCoinsFromAccountToModule(f.ctx, f.listed, stakingtypes.BondedPoolName, coins), ErrLocked)
	require.Empty(t, inner.senders)
	require.NoError(t, bank.DelegateCoinsFromAccountToModule(f.ctx, f.other, stakingtypes.BondedPoolName, coins))
	require.Equal(t, []sdk.AccAddress{f.other}, inner.senders)
}

type testRouter struct{ calls int }

func (r *testRouter) Handler(sdk.Msg) baseapp.MsgServiceHandler {
	return func(sdk.Context, sdk.Msg) (*sdk.Result, error) { r.calls++; return &sdk.Result{}, nil }
}
func (r *testRouter) HandlerByTypeURL(string) baseapp.MsgServiceHandler { return r.Handler(nil) }

func TestRecoveryLockRouterDispatch(t *testing.T) {
	f := componentSetup(t)
	inner := &testRouter{}
	r := Router{Inner: inner, L: f.lock}
	send := &banktypes.MsgSend{FromAddress: f.encode(t, f.listed), ToAddress: f.encode(t, f.recovery)}
	for _, msg := range []sdk.Msg{send, &stakingtypes.MsgDelegate{DelegatorAddress: send.FromAddress}, &stakingtypes.MsgUndelegate{DelegatorAddress: send.FromAddress}} {
		_, err := r.Handler(msg)(f.ctx, msg)
		require.ErrorIs(t, err, ErrLocked)
		_, err = r.HandlerByTypeURL(sdk.MsgTypeURL(msg))(f.ctx, msg)
		require.ErrorIs(t, err, ErrLocked)
	}
	require.Zero(t, inner.calls)
	_, err := r.Handler(send)(f.ctx.WithBlockHeight(9), send)
	require.NoError(t, err)
	send.FromAddress = f.encode(t, f.other)
	_, err = r.Handler(send)(f.ctx, send)
	require.NoError(t, err)
	require.Equal(t, 2, inner.calls)
}

type withdrawStore struct {
	destinations map[string]sdk.AccAddress
	reads        int
}

func (s *withdrawStore) GetDelegatorWithdrawAddr(_ context.Context, a sdk.AccAddress) (sdk.AccAddress, error) {
	s.reads++
	if dest, ok := s.destinations[string(a)]; ok {
		return dest, nil
	}
	return a, nil
}
func (s *withdrawStore) DeleteDelegatorWithdrawAddr(_ context.Context, a, dest sdk.AccAddress) error {
	if !bytes.Equal(s.destinations[string(a)], dest) {
		return ErrLocked
	}
	delete(s.destinations, string(a))
	return nil
}

func TestRecoveryLockStakingHooksReset(t *testing.T) {
	f := componentSetup(t)
	store := &withdrawStore{destinations: make(map[string]sdk.AccAddress)}
	hooks := StakingHooks{L: f.lock, D: store}
	for _, tc := range []struct {
		name string
		run  func(context.Context, sdk.AccAddress, sdk.ValAddress) error
	}{
		{"shares", hooks.BeforeDelegationSharesModified},
		{"delegation removal", hooks.BeforeDelegationRemoved},
		{"validator removal", func(ctx context.Context, a sdk.AccAddress, _ sdk.ValAddress) error {
			return hooks.AfterValidatorRemoved(ctx, nil, sdk.ValAddress(a))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store.destinations[string(f.listed)] = f.other
			store.reads = 0
			require.NoError(t, tc.run(f.ctx.WithBlockHeight(9), f.listed, nil))
			require.NoError(t, tc.run(f.ctx.WithBlockTime(time.Unix(100, 0)), f.listed, nil))
			require.NoError(t, tc.run(f.ctx, f.other, nil))
			require.Zero(t, store.reads)
			require.NoError(t, tc.run(f.ctx, f.listed, nil))
			require.NotContains(t, store.destinations, string(f.listed))
			for _, safe := range []sdk.AccAddress{f.listed, f.recovery} {
				store.destinations[string(f.listed)] = safe
				require.NoError(t, tc.run(f.ctx, f.listed, nil))
				require.Equal(t, safe, store.destinations[string(f.listed)])
			}
		})
	}
}

func TestRecoveryLockWithdrawDestinations(t *testing.T) {
	f := componentSetup(t)
	val, err := authcodec.NewBech32Codec("sedavaloper").BytesToString(f.listed)
	require.NoError(t, err)
	from := f.encode(t, f.listed)
	for _, dest := range []sdk.AccAddress{f.listed, f.recovery, f.other} {
		l := New(f.lock.Cfg, f.lock.cdc, f.lock.addr, withdrawDestination{dest}, nil, nil)
		for _, msg := range []sdk.Msg{
			&distrtypes.MsgWithdrawValidatorCommission{ValidatorAddress: val},
			&stakingtypes.MsgCancelUnbondingDelegation{DelegatorAddress: from},
			&stakingtypes.MsgUndelegate{DelegatorAddress: from},
			&distrtypes.MsgWithdrawDelegatorReward{DelegatorAddress: from},
		} {
			checkAnte(t, l, f.ctx, sponsored(msg, f.payer), !dest.Equals(f.other))
			checkAnte(t, l, f.ctx, sponsored(msg, ""), false)
		}
	}
}

func TestRecoveryLockInternalSpends(t *testing.T) {
	f := componentSetup(t)
	pub := secp256k1.GenPrivKey().PubKey()
	key := hex.EncodeToString(pub.Bytes())
	cfg, err := core.NewConfig([][]byte{f.listed, pub.Address().Bytes()}, f.recovery, f.lock.Cfg.FeePayers(), 10, 100)
	require.NoError(t, err)
	f.lock.Cfg = cfg
	contract := f.encode(t, bytes.Repeat([]byte{7}, 32))
	f.lock.SetCoreRegistration(func(context.Context) (string, error) { return contract, nil })
	other, listed := f.encode(t, f.other), f.encode(t, f.listed)
	execute := func(payload string) *wasmtypes.MsgExecuteContract {
		return &wasmtypes.MsgExecuteContract{Sender: other, Contract: contract, Msg: []byte(payload)}
	}
	for _, tc := range []struct {
		name string
		msg  sdk.Msg
	}{
		{"clawback of listed account", &vestingtypes.MsgClawback{FunderAddress: other, AccountAddress: listed}},
		{"executor", execute(fmt.Sprintf(`{"unstake":{"public_key":%q,"proof":"abc1"}}`, key))},
		{"duplicate key", execute(`{"stake":{"public_key":"a","public_key":"b"}}`)},
		{"numeric key", execute(`{"stake":{"public_key":17}}`)},
		{"malformed JSON", execute(`{"stake":`)},
		{"register proxy", &dataproxytypes.MsgRegisterDataProxy{AdminAddress: other, PubKey: key}},
		{"edit proxy", &dataproxytypes.MsgEditDataProxy{Sender: other, PubKey: key}},
		{"transfer proxy", &dataproxytypes.MsgTransferAdmin{Sender: other, PubKey: key}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("ante", func(t *testing.T) {
				checkAnte(t, f.lock, f.ctx, sponsored(tc.msg, f.payer), false)
			})
			t.Run("router", func(t *testing.T) { checkRouterRefusal(t, f, tc.msg) })
		})
	}
	for _, tc := range []struct {
		name string
		msg  sdk.Msg
	}{
		{"execute", &wasmtypes.MsgExecuteContract{Sender: listed, Contract: contract, Msg: []byte(`{"claim":{}}`)}},
		{"clawback", &vestingtypes.MsgClawback{FunderAddress: listed, AccountAddress: other}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkRouterRefusal(t, f, tc.msg) })
	}
	unrelated := execute(`{"stake":{"public_key":17}}`)
	unrelated.Contract = f.encode(t, bytes.Repeat([]byte{8}, 32))
	checkAnte(t, f.lock, f.ctx, sponsored(unrelated, f.payer), true)
}

func checkRouterRefusal(t *testing.T, f componentFixture, msg sdk.Msg) {
	t.Helper()
	inner := &testRouter{}
	router := Router{Inner: inner, L: f.lock}
	_, err := router.Handler(msg)(f.ctx, msg)
	require.ErrorIs(t, err, ErrLocked)
	require.Zero(t, inner.calls)
}

func TestRecoveryLockContractDispatch(t *testing.T) {
	f := componentSetup(t)
	inner := &testRouter{}
	router := Router{Inner: inner, L: f.lock}
	handler := wasmkeeper.NewSDKMessageHandler(f.lock.cdc, router, wasmkeeper.DefaultEncoders(f.lock.cdc, nil))
	send := &banktypes.MsgSend{FromAddress: f.encode(t, f.listed), ToAddress: f.encode(t, f.recovery), Amount: sdk.NewCoins(sdk.NewInt64Coin("aseda", 1))}
	packed, err := codectypes.NewAnyWithValue(send)
	require.NoError(t, err)
	msg := wasmvmtypes.CosmosMsg{Any: &wasmvmtypes.AnyMsg{TypeURL: packed.TypeUrl, Value: packed.Value}}
	ctx := f.ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
	// Wasmd checks the actual contract address before routing the SDK message.
	_, _, _, err = handler.DispatchMsg(ctx, bytes.Repeat([]byte{7}, 32), "", msg)
	require.ErrorIs(t, err, sdkerrors.ErrUnauthorized)
	require.Zero(t, inner.calls)
	// Use a matching synthetic sender to exercise the router itself.
	_, _, _, err = handler.DispatchMsg(ctx, f.listed, "", msg)
	require.ErrorIs(t, err, ErrLocked)
	require.Zero(t, inner.calls)
	_, _, _, err = handler.DispatchMsg(ctx.WithBlockHeight(9), f.listed, "", msg)
	require.NoError(t, err)
	require.Equal(t, 1, inner.calls)
}

func TestRecoveryLockAuthzLimits(t *testing.T) {
	f := componentSetup(t)
	other := f.encode(t, f.other)
	send := &banktypes.MsgSend{FromAddress: other, ToAddress: f.encode(t, f.recovery)}
	listed := authz.NewMsgExec(f.listed, []sdk.Msg{send})
	listed.Grantee = f.encode(t, f.listed)
	var nested sdk.Msg = send
	for range codectypes.MaxUnpackAnyRecursionDepth {
		exec := authz.NewMsgExec(f.other, []sdk.Msg{nested})
		exec.Grantee = other
		nested = &exec
	}
	for _, tc := range []struct {
		name string
		msg  sdk.Msg
	}{
		{"listed grantee", &listed},
		{"depth limit", nested},
	} {
		t.Run(tc.name, func(t *testing.T) { checkAnte(t, f.lock, f.ctx, sponsored(tc.msg, f.payer), false) })
	}
}

type feeGrantRecorder struct{ calls int }

func (r *feeGrantRecorder) UseGrantedFees(context.Context, sdk.AccAddress, sdk.AccAddress, sdk.Coins, []sdk.Msg) error {
	r.calls++
	return nil
}

func TestRecoveryLockFeeGrants(t *testing.T) {
	f := componentSetup(t)
	for _, tc := range []struct {
		name    string
		granter sdk.AccAddress
		allowed bool
	}{
		{"listed", f.listed, false},
		{"unlisted", f.other, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := &feeGrantRecorder{}
			grants := FeeGrants{FeegrantKeeper: inner, L: f.lock}
			err := grants.UseGrantedFees(f.ctx, tc.granter, f.recovery, sdk.NewCoins(sdk.NewInt64Coin("aseda", 1)), nil)
			if tc.allowed {
				require.NoError(t, err)
				require.Equal(t, 1, inner.calls)
				return
			}
			require.ErrorIs(t, err, ErrLocked)
			require.Zero(t, inner.calls)
		})
	}
}
