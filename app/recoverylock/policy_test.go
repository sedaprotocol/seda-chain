package recoverylock

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"

	ibctransfertypes "github.com/cosmos/ibc-go/v10/modules/apps/transfer/types"

	"cosmossdk.io/x/feegrant"

	"github.com/cosmos/cosmos-sdk/codec"
	authcodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectestutil "github.com/cosmos/cosmos-sdk/codec/testutil"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/cosmos/cosmos-sdk/x/group"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	"github.com/sedaprotocol/seda-chain/app/recoverylock/core"
	dataproxytypes "github.com/sedaprotocol/seda-chain/x/data-proxy/types"
	vestingtypes "github.com/sedaprotocol/seda-chain/x/vesting/types"
	wasmstoragetypes "github.com/sedaprotocol/seda-chain/x/wasm-storage/types"
)

type withdrawDestination struct{ address sdk.AccAddress }

func (d withdrawDestination) GetDelegatorWithdrawAddr(context.Context, sdk.AccAddress) (sdk.AccAddress, error) {
	return d.address, nil
}

func TestRecoveryLockPolicy(t *testing.T) {
	ac := authcodec.NewBech32Codec(AccountPrefix)
	addr := func(fill byte) sdk.AccAddress {
		return bytes.Repeat([]byte{fill}, 20)
	}
	asString := func(raw sdk.AccAddress) string {
		t.Helper()
		address, err := ac.BytesToString(raw)
		require.NoError(t, err)
		return address
	}
	listed, recovery, other := addr(1), addr(2), addr(3)
	from, to, unlisted := asString(listed), asString(recovery), asString(other)
	cfg, err := core.NewConfig([][]byte{listed}, recovery, [][]byte{addr(4), addr(5)}, 8, 100)
	require.NoError(t, err)
	reg := codectestutil.CodecOptions{AccAddressPrefix: AccountPrefix, ValAddressPrefix: "sedavaloper"}.NewInterfaceRegistry()
	wasmtypes.RegisterInterfaces(reg)
	banktypes.RegisterInterfaces(reg)
	distrtypes.RegisterInterfaces(reg)
	stakingtypes.RegisterInterfaces(reg)
	authz.RegisterInterfaces(reg)
	govtypes.RegisterInterfaces(reg)
	group.RegisterInterfaces(reg)
	feegrant.RegisterInterfaces(reg)
	ibctransfertypes.RegisterInterfaces(reg)
	dataproxytypes.RegisterInterfaces(reg)
	vestingtypes.RegisterInterfaces(reg)
	wasmstoragetypes.RegisterInterfaces(reg)
	cdc := codec.NewProtoCodec(reg)
	l := New(cfg, cdc, ac, withdrawDestination{listed}, nil, func() int64 { return 7 })
	ctx := sdk.Context{}.WithBlockHeight(8).WithBlockTime(time.Unix(99, 0))

	for _, tc := range []struct {
		name    string
		msg     sdk.Msg
		allowed bool
	}{
		{"send to recovery", &banktypes.MsgSend{FromAddress: from, ToAddress: to}, true},
		{"send elsewhere", &banktypes.MsgSend{FromAddress: from, ToAddress: unlisted}, false},
		{"send from unlisted", &banktypes.MsgSend{FromAddress: unlisted, ToAddress: from}, true},
		{"undelegate", &stakingtypes.MsgUndelegate{DelegatorAddress: from}, true},
		{"cancel unbonding", &stakingtypes.MsgCancelUnbondingDelegation{DelegatorAddress: from}, true},
		{"withdraw rewards", &distrtypes.MsgWithdrawDelegatorReward{DelegatorAddress: from}, true},
		{"withdraw address to self", &distrtypes.MsgSetWithdrawAddress{DelegatorAddress: from, WithdrawAddress: from}, true},
		{"withdraw address to recovery", &distrtypes.MsgSetWithdrawAddress{DelegatorAddress: from, WithdrawAddress: to}, true},
		{"withdraw address elsewhere", &distrtypes.MsgSetWithdrawAddress{DelegatorAddress: from, WithdrawAddress: unlisted}, false},
		{"delegate", &stakingtypes.MsgDelegate{DelegatorAddress: from}, false},
		{"redelegate", &stakingtypes.MsgBeginRedelegate{DelegatorAddress: from}, false},
		{"grant from listed", &feegrant.MsgGrantAllowance{Granter: from, Grantee: unlisted}, false},
		{"grant to listed", &feegrant.MsgGrantAllowance{Granter: unlisted, Grantee: from}, false},
		{"transfer over IBC", &ibctransfertypes.MsgTransfer{Sender: from}, false},
		{"group execution", &group.MsgExec{Executor: from}, false},
		{"governance submission", &govtypes.MsgSubmitProposal{Proposer: from}, false},
		{"wasm execute with funds", &wasmtypes.MsgExecuteContract{Sender: from, Funds: sdk.NewCoins(sdk.NewInt64Coin("aseda", 1))}, false},
		{"wasm instantiate", &wasmtypes.MsgInstantiateContract{Sender: from}, false},
		{"wasm migrate", &wasmtypes.MsgMigrateContract{Sender: from}, false},
		{"wasm admin", &wasmtypes.MsgUpdateAdmin{Sender: from}, false},
		{"create vesting", &vestingtypes.MsgCreateVestingAccount{FromAddress: from}, false},
		{"vesting clawback", &vestingtypes.MsgClawback{FunderAddress: unlisted, AccountAddress: from}, false},
		{"proxy fee change", &dataproxytypes.MsgEditDataProxy{Sender: from}, false},
		{"proxy admin change", &dataproxytypes.MsgTransferAdmin{Sender: from}, false},
		{"wasm storage fee", &wasmstoragetypes.MsgStoreOracleProgram{Sender: from}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := l.checkMsg(ctx, tc.msg, false)
			if tc.allowed {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrLocked)
			}
		})
	}

	l = New(cfg, cdc, ac, withdrawDestination{other}, nil, nil)
	_, err = l.checkMsg(ctx, &stakingtypes.MsgUndelegate{DelegatorAddress: from}, false)
	require.ErrorContains(t, err, "set it first")
	_, err = l.checkMsg(ctx, &distrtypes.MsgWithdrawDelegatorReward{DelegatorAddress: from}, false)
	require.ErrorContains(t, err, "set it first")
	require.True(t, l.active(ctx))
	require.False(t, l.active(ctx.WithBlockHeight(7)))
	require.False(t, l.active(ctx.WithBlockTime(time.Unix(100, 0))))
}
