//go:build recoverylock_test

package recoverylock_test

import (
	"crypto/sha256"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"

	db "github.com/cosmos/cosmos-db"

	"cosmossdk.io/log"
	"cosmossdk.io/x/feegrant"

	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	clienttx "github.com/cosmos/cosmos-sdk/client/tx"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	signing "github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"

	"github.com/sedaprotocol/seda-chain/app"
)

const testChainID = "seda-recovery-lock-test"

func TestRecoveryLockApplicationRoutes(t *testing.T) {
	ledger := app.NewApp(log.NewNopLogger(), db.NewMemDB(), nil, false, nil, 0,
		simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()}, baseapp.SetChainID(testChainID))
	listed := fixtureKey("listed")
	payer := fixtureKey("payer")
	recovery := fixtureKey("recovery")
	other := fixtureKey("other")
	actors := []cryptotypes.PrivKey{listed, payer, recovery, other}
	denom := "aseda"
	balance := sdk.NewInt64Coin(denom, 100)
	// Initialize accounts and bank state for the real ante and message routes.
	ledger.SetInitChainer(func(ctx sdk.Context, _ *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
		var balances []banktypes.Balance
		require.NoError(t, ledger.AccountKeeper.Params.Set(ctx, authtypes.DefaultParams()))
		for _, actor := range actors {
			addr := sdk.AccAddress(actor.PubKey().Address())
			ledger.AccountKeeper.SetAccount(ctx, ledger.AccountKeeper.NewAccountWithAddress(ctx, addr))
			balances = append(balances, banktypes.Balance{Address: addr.String(), Coins: sdk.NewCoins(balance)})
		}
		require.NoError(t, ledger.DistrKeeper.Params.Set(ctx, distrtypes.DefaultParams()))
		authorization := authz.NewGenericAuthorization(sdk.MsgTypeURL(&banktypes.MsgSend{}))
		require.NoError(t, ledger.AuthzKeeper.SaveGrant(ctx, sdk.AccAddress(other.PubKey().Address()),
			sdk.AccAddress(listed.PubKey().Address()), authorization, nil))
		allowance := &feegrant.BasicAllowance{SpendLimit: sdk.NewCoins(balance)}
		require.NoError(t, ledger.FeeGrantKeeper.GrantAllowance(ctx, sdk.AccAddress(listed.PubKey().Address()),
			sdk.AccAddress(other.PubKey().Address()), allowance))
		require.NoError(t, ledger.FeeGrantKeeper.GrantAllowance(ctx, sdk.AccAddress(other.PubKey().Address()),
			sdk.AccAddress(listed.PubKey().Address()), allowance))
		ledger.BankKeeper.InitGenesis(ctx, banktypes.NewGenesisState(banktypes.DefaultParams(), balances, sdk.NewCoins(sdk.NewInt64Coin(denom, 400)), nil, nil))
		return &abci.ResponseInitChain{}, nil
	})
	ledger.SetPreBlocker(nil)
	ledger.SetBeginBlocker(nil)
	ledger.SetEndBlocker(nil)
	require.NoError(t, ledger.LoadLatestVersion())

	blockTime := time.Unix(1000000000, 0)
	_, err := ledger.InitChain(&abci.RequestInitChain{ChainId: testChainID, Time: blockTime, ConsensusParams: simtestutil.DefaultConsensusParams})
	require.NoError(t, err)
	send := func(from, to cryptotypes.PrivKey) *banktypes.MsgSend {
		return banktypes.NewMsgSend(sdk.AccAddress(from.PubKey().Address()), sdk.AccAddress(to.PubKey().Address()), sdk.NewCoins(sdk.NewInt64Coin(denom, 1)))
	}
	asCoins := func(key cryptotypes.PrivKey) int64 {
		ctx := ledger.NewUncachedContext(false, ledger.NewContext(true).BlockHeader())
		return ledger.BankKeeper.GetBalance(ctx, sdk.AccAddress(key.PubKey().Address()), denom).Amount.Int64()
	}
	block := func(tx []byte) *abci.ExecTxResult {
		height := ledger.LastBlockHeight() + 1
		resp, err := ledger.FinalizeBlock(&abci.RequestFinalizeBlock{Height: height, Time: blockTime, Txs: [][]byte{tx}})
		require.NoError(t, err)
		require.Len(t, resp.TxResults, 1)
		_, err = ledger.Commit()
		require.NoError(t, err)
		return resp.TxResults[0]
	}
	// The lock starts at height 2.
	res := block(signRecoveryTx(t, ledger, send(listed, other), nil, listed))
	require.Zero(t, res.Code, res.Log)
	require.EqualValues(t, 98, asCoins(listed))

	res = block(signRecoveryTx(t, ledger, send(listed, other), payer, listed, payer))
	require.NotZero(t, res.Code)
	require.Contains(t, res.Log, "only the recovery address")
	require.EqualValues(t, 98, asCoins(listed))
	require.EqualValues(t, 100, asCoins(payer))

	res = block(signRecoveryTx(t, ledger, send(listed, recovery), nil, listed))
	require.NotZero(t, res.Code)
	require.Contains(t, res.Log, "configured fee payers")
	require.EqualValues(t, 98, asCoins(listed))

	res = block(signRecoveryTx(t, ledger, send(listed, recovery), payer, listed, other))
	require.NotZero(t, res.Code)
	require.EqualValues(t, 98, asCoins(listed))
	require.EqualValues(t, 100, asCoins(payer))

	res = block(signRecoveryTx(t, ledger, send(listed, recovery), payer, listed, payer))
	require.Zero(t, res.Code, res.Log)
	require.EqualValues(t, 97, asCoins(listed))
	require.EqualValues(t, 101, asCoins(recovery))
	require.EqualValues(t, 99, asCoins(payer))

	inner := authz.NewMsgExec(sdk.AccAddress(other.PubKey().Address()), []sdk.Msg{send(listed, recovery)})
	outer := authz.NewMsgExec(sdk.AccAddress(other.PubKey().Address()), []sdk.Msg{&inner})
	res = block(signRecoveryTx(t, ledger, &outer, nil, other))
	require.NotZero(t, res.Code)
	require.Contains(t, res.Log, "top-level recovery message")
	require.EqualValues(t, 97, asCoins(listed))
	require.EqualValues(t, 101, asCoins(other))

	dispatchCtx := ledger.NewUncachedContext(false, cmtproto.Header{Height: ledger.LastBlockHeight(), Time: blockTime})
	_, err = ledger.AuthzKeeper.DispatchActions(dispatchCtx, sdk.AccAddress(other.PubKey().Address()), []sdk.Msg{send(listed, recovery)})
	require.ErrorContains(t, err, "top-level recovery message")
	require.EqualValues(t, 97, asCoins(listed))

	grantSpend := signRecoveryMessages(t, ledger, []sdk.Msg{send(other, recovery)}, other, listed, other)
	res = block(grantSpend)
	require.NotZero(t, res.Code)
	require.Contains(t, res.Log, "listed accounts cannot grant fees")
	require.EqualValues(t, 97, asCoins(listed))
	require.EqualValues(t, 101, asCoins(other))

	grantSpend = signRecoveryMessages(t, ledger, []sdk.Msg{send(listed, recovery)}, listed, other, listed)
	res = block(grantSpend)
	require.NotZero(t, res.Code)
	require.Contains(t, res.Log, "configured fee payers")
	require.EqualValues(t, 97, asCoins(listed))
	require.EqualValues(t, 101, asCoins(other))

	res = block(signRecoveryTx(t, ledger, send(other, recovery), nil, other))
	require.Zero(t, res.Code, res.Log)
	require.EqualValues(t, 99, asCoins(other))

	setWithdraw := &distrtypes.MsgSetWithdrawAddress{
		DelegatorAddress: sdk.AccAddress(listed.PubKey().Address()).String(),
		WithdrawAddress:  sdk.AccAddress(recovery.PubKey().Address()).String(),
	}
	raw := signRecoveryMessages(t, ledger, []sdk.Msg{setWithdraw, send(listed, recovery)}, payer, nil, listed, payer)
	res = block(raw)
	require.NotZero(t, res.Code)
	require.Contains(t, res.Log, "requires a separate transaction")
	require.EqualValues(t, 97, asCoins(listed))

	res = block(signRecoveryTx(t, ledger, setWithdraw, payer, listed, payer))
	require.Zero(t, res.Code, res.Log)
	stored, err := ledger.DistrKeeper.GetDelegatorWithdrawAddr(dispatchCtx, sdk.AccAddress(listed.PubKey().Address()))
	require.NoError(t, err)
	require.Equal(t, sdk.AccAddress(recovery.PubKey().Address()), stored)

	listedAddress := sdk.AccAddress(listed.PubKey().Address())
	otherAddress := sdk.AccAddress(other.PubKey().Address())
	sendType := sdk.MsgTypeURL(&banktypes.MsgSend{})
	revoke := authz.NewMsgRevoke(listedAddress, otherAddress, sendType)
	payerBalance := asCoins(payer)
	for _, tc := range []struct {
		tx     []byte
		reason string
	}{
		{signRecoveryTx(t, ledger, &revoke, nil, listed), "configured fee payers"},
		{signRecoveryMessages(t, ledger, []sdk.Msg{&revoke}, payer, other, listed, payer), "fee grants are not allowed"},
	} {
		res = block(tc.tx)
		require.NotZero(t, res.Code)
		require.Contains(t, res.Log, tc.reason)
		require.EqualValues(t, 97, asCoins(listed))
		require.Equal(t, payerBalance, asCoins(payer))
	}

	nestedRevoke := authz.NewMsgExec(otherAddress, []sdk.Msg{&revoke})
	res = block(signRecoveryTx(t, ledger, &nestedRevoke, nil, other))
	require.NotZero(t, res.Code)
	require.Contains(t, res.Log, "top-level recovery message")
	ctx := ledger.NewUncachedContext(false, cmtproto.Header{Height: ledger.LastBlockHeight(), Time: blockTime})
	grant, _ := ledger.AuthzKeeper.GetAuthorization(ctx, otherAddress, listedAddress, sendType)
	require.NotNil(t, grant)

	res = block(signRecoveryTx(t, ledger, &revoke, payer, listed, payer))
	require.Zero(t, res.Code, res.Log)
	require.EqualValues(t, 97, asCoins(listed))
	require.Equal(t, payerBalance-1, asCoins(payer))
	ctx = ledger.NewUncachedContext(false, cmtproto.Header{Height: ledger.LastBlockHeight(), Time: blockTime})
	grant, _ = ledger.AuthzKeeper.GetAuthorization(ctx, otherAddress, listedAddress, sendType)
	require.Nil(t, grant)

	blockTime = time.Unix(2000000000, 0)
	res = block(signRecoveryTx(t, ledger, send(listed, other), nil, listed))
	require.Zero(t, res.Code, res.Log)
	require.EqualValues(t, 95, asCoins(listed))
}

func fixtureKey(role string) cryptotypes.PrivKey {
	secret := sha256.Sum256([]byte("seda-recovery-lock-test-" + role))
	return &secp256k1.PrivKey{Key: secret[:]}
}

func signRecoveryTx(t *testing.T, ledger *app.App, msg sdk.Msg, payer cryptotypes.PrivKey, keys ...cryptotypes.PrivKey) []byte {
	t.Helper()
	return signRecoveryMessages(t, ledger, []sdk.Msg{msg}, payer, nil, keys...)
}

func signRecoveryMessages(t *testing.T, ledger *app.App, msgs []sdk.Msg, payer, granter cryptotypes.PrivKey, keys ...cryptotypes.PrivKey) []byte {
	t.Helper()
	ctx := ledger.NewUncachedContext(false, ledger.NewContext(true).BlockHeader())
	if ledger.LastBlockHeight() == 0 {
		ctx = ledger.GetContextForFinalizeBlock(nil)
	}
	txConfig := ledger.TxConfig()
	builder := txConfig.NewTxBuilder()
	require.NoError(t, builder.SetMsgs(msgs...))
	builder.SetGasLimit(300000)
	builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin("aseda", 1)))
	if payer != nil {
		builder.SetFeePayer(sdk.AccAddress(payer.PubKey().Address()))
	}
	if granter != nil {
		builder.SetFeeGranter(sdk.AccAddress(granter.PubKey().Address()))
	}
	placeholder := make([]signing.SignatureV2, 0, len(keys))
	for _, key := range keys {
		account := ledger.AccountKeeper.GetAccount(ctx, sdk.AccAddress(key.PubKey().Address()))
		placeholder = append(placeholder, signing.SignatureV2{
			PubKey: key.PubKey(), Sequence: account.GetSequence(),
			Data: &signing.SingleSignatureData{SignMode: signing.SignMode_SIGN_MODE_DIRECT},
		})
	}
	require.NoError(t, builder.SetSignatures(placeholder...))
	sigs := make([]signing.SignatureV2, 0, len(keys))
	for _, key := range keys {
		account := ledger.AccountKeeper.GetAccount(ctx, sdk.AccAddress(key.PubKey().Address()))
		data := authsigning.SignerData{ChainID: ledger.ChainID(), AccountNumber: account.GetAccountNumber(), Sequence: account.GetSequence()}
		sig, err := clienttx.SignWithPrivKey(ctx, signing.SignMode_SIGN_MODE_DIRECT, data, builder, key, txConfig, account.GetSequence())
		require.NoError(t, err)
		sigs = append(sigs, sig)
	}
	require.NoError(t, builder.SetSignatures(sigs...))
	raw, err := txConfig.TxEncoder()(builder.GetTx())
	require.NoError(t, err)
	return raw
}
