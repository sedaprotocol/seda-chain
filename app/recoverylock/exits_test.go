package recoverylock

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"

	"github.com/cosmos/cosmos-sdk/codec"
	authcodec "github.com/cosmos/cosmos-sdk/codec/address"
	codectestutil "github.com/cosmos/cosmos-sdk/codec/testutil"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/sedaprotocol/seda-chain/app/recoverylock/core"
)

type testCoreWasm struct {
	checksum []byte
}

func (w *testCoreWasm) GetContractInfo(context.Context, sdk.AccAddress) *wasmtypes.ContractInfo {
	return &wasmtypes.ContractInfo{CodeID: 1}
}

func (w *testCoreWasm) GetCodeInfo(context.Context, uint64) *wasmtypes.CodeInfo {
	return &wasmtypes.CodeInfo{CodeHash: w.checksum}
}

type testCoreServer struct {
	wasmtypes.MsgServer
	calls int
}

func (s *testCoreServer) ExecuteContract(context.Context, *wasmtypes.MsgExecuteContract) (*wasmtypes.MsgExecuteContractResponse, error) {
	s.calls++
	return &wasmtypes.MsgExecuteContractResponse{}, nil
}

func TestRecoveryLockCoreExecution(t *testing.T) {
	key := secp256k1.GenPrivKey().PubKey()
	listed := key.Address().Bytes()
	listedKey := hex.EncodeToString(key.Bytes())
	recovery := bytes.Repeat([]byte{2}, core.AddrLen)
	payer := bytes.Repeat([]byte{3}, core.AddrLen)
	cfg, err := core.NewConfig([][]byte{listed}, recovery, [][]byte{payer}, 2, 1000)
	require.NoError(t, err)
	ac := authcodec.NewBech32Codec(AccountPrefix)
	addr := func(raw []byte) string {
		t.Helper()
		value, err := ac.BytesToString(raw)
		require.NoError(t, err)
		return value
	}
	checksum, err := hex.DecodeString(coreChecksum)
	require.NoError(t, err)
	reader := &testCoreWasm{checksum: checksum}
	reg := codectestutil.CodecOptions{AccAddressPrefix: AccountPrefix}.NewInterfaceRegistry()
	wasmtypes.RegisterInterfaces(reg)
	l := New(cfg, codec.NewProtoCodec(reg), ac, nil, reader, nil)
	registered := addr(bytes.Repeat([]byte{4}, 32))
	l.SetCoreRegistration(func(context.Context) (string, error) { return registered, nil })
	inner := &testCoreServer{}
	server := WasmMsgServer{MsgServer: inner, L: l}
	ctx := sdk.Context{}.WithContext(context.Background()).WithBlockHeight(2).WithBlockTime(time.Unix(999, 0))
	msg := &wasmtypes.MsgExecuteContract{
		Sender:   addr(listed),
		Contract: registered,
		Msg:      []byte(fmt.Sprintf(`{"withdraw":{"public_key":%q,"proof":"abc1","withdraw_address":%q}}`, listedKey, addr(recovery))),
	}
	checkAnte(t, l, ctx, sponsored(msg, addr(payer)), true)
	checkAnte(t, l, ctx, sponsored(msg, ""), false)
	_, err = server.ExecuteContract(ctx, msg)
	require.NoError(t, err)
	require.Equal(t, 1, inner.calls)

	reader.checksum = bytes.Repeat([]byte{9}, 32)
	checkAnte(t, l, ctx, sponsored(msg, addr(payer)), false)
	_, err = server.ExecuteContract(ctx, msg)
	require.ErrorContains(t, err, "contract code is not approved")
	require.Equal(t, 1, inner.calls)

	msg.Sender = addr(payer)
	_, err = server.ExecuteContract(ctx, msg)
	require.ErrorContains(t, err, "listed executor keys")
	require.Equal(t, 1, inner.calls)
	msg.Contract = addr(bytes.Repeat([]byte{5}, 32))
	_, err = server.ExecuteContract(ctx, msg)
	require.NoError(t, err)
	require.Equal(t, 2, inner.calls)

	reader.checksum = checksum
	msg.Sender = addr(listed)
	_, err = server.ExecuteContract(ctx, msg)
	require.ErrorContains(t, err, "not the registered Core contract")
	require.Equal(t, 2, inner.calls)

	checkAnte(t, l, ctx, sponsored(msg, addr(payer)), false)
	other := msg.Contract
	unstake := fmt.Sprintf(`{"unstake":{"public_key":%q,"proof":"abc1"}}`, listedKey)
	for _, tc := range []struct {
		name, contract, payload string
	}{
		{"unregistered execute", other, `{"claim":{}}`},
		{"unregistered unstake", other, unstake},
		{"unknown Core action", registered, `{"claim":{}}`},
		{"duplicate proof", registered, fmt.Sprintf(`{"unstake":{"public_key":%q,"proof":"abc1","proof":"abc2"}}`, listedKey)},
		{"trailing data", registered, unstake + " {}"},
		{"wrong destination", registered, fmt.Sprintf(`{"withdraw":{"public_key":%q,"proof":"abc1","withdraw_address":%q}}`, listedKey, addr(payer))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execute := &wasmtypes.MsgExecuteContract{Sender: addr(listed), Contract: tc.contract, Msg: []byte(tc.payload)}
			checkAnte(t, l, ctx, sponsored(execute, addr(payer)), false)
			_, err := server.ExecuteContract(ctx, execute)
			require.ErrorIs(t, err, ErrLocked)
			require.Equal(t, 2, inner.calls)
		})
	}
	msg.Contract = registered
	msg.Msg = []byte(unstake)
	checkAnte(t, l, ctx, sponsored(msg, addr(payer)), true)
	_, err = server.ExecuteContract(ctx, msg)
	require.NoError(t, err)
	require.Equal(t, 3, inner.calls)
}
