//go:build recoverylock_test

package recoverylock_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/crypto/ed25519"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmttypes "github.com/cometbft/cometbft/types"

	db "github.com/cosmos/cosmos-db"

	"cosmossdk.io/log"

	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"

	"github.com/sedaprotocol/seda-chain/app"
	"github.com/sedaprotocol/seda-chain/app/recoverylock"
)

func TestRecoveryLockMainnetConstruction(t *testing.T) {
	chainID := recoverylock.MainnetChainID
	require.Equal(t, "seda-1", chainID)

	listed, payer := secp256k1.GenPrivKey(), secp256k1.GenPrivKey()
	wallet, sponsor := sdk.AccAddress(listed.PubKey().Address()), sdk.AccAddress(payer.PubKey().Address())
	recovery := sdk.AccAddress(recoverylock.InstallMainnetManifest(t, wallet, sponsor))
	ledger := app.NewApp(log.NewNopLogger(), db.NewMemDB(), nil, true, nil, 0,
		simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()}, baseapp.SetChainID(chainID))
	keeperGenesis := app.NewDefaultGenesisState(ledger.AppCodec())
	pubkey := ed25519.PubKey(bytes.Repeat([]byte{25}, ed25519.PubKeySize))
	validators := cmttypes.NewValidatorSet([]*cmttypes.Validator{cmttypes.NewValidator(pubkey, 1)})
	delegator := authtypes.NewBaseAccountWithAddress(sdk.AccAddress(bytes.Repeat([]byte{18}, 20)))
	const denom = "aseda"
	funds := sdk.NewCoins(sdk.NewInt64Coin(denom, 10))
	genesis, err := simtestutil.GenesisStateWithValSet(ledger.AppCodec(), keeperGenesis, validators,
		[]authtypes.GenesisAccount{delegator, authtypes.NewBaseAccountWithAddress(wallet), authtypes.NewBaseAccountWithAddress(sponsor)},
		banktypes.Balance{Address: wallet.String(), Coins: funds}, banktypes.Balance{Address: sponsor.String(), Coins: funds})
	require.NoError(t, err)
	consensusAddress := sdk.ConsAddress(pubkey.Address())
	signingInfo := slashingtypes.NewValidatorSigningInfo(consensusAddress, 0, 0, time.Unix(0, 0).UTC(), false, 0)
	slashing := slashingtypes.NewGenesisState(slashingtypes.DefaultParams(), []slashingtypes.SigningInfo{
		{Address: consensusAddress.String(), ValidatorSigningInfo: signingInfo},
	}, nil)
	genesis[slashingtypes.ModuleName] = ledger.AppCodec().MustMarshalJSON(slashing)
	state, err := json.Marshal(genesis)
	require.NoError(t, err)
	initialTime := time.Unix(1700000000, 0)
	init, err := ledger.InitChain(&abci.RequestInitChain{
		ChainId: chainID, Time: initialTime, InitialHeight: 1,
		AppStateBytes: state, ConsensusParams: simtestutil.DefaultConsensusParams,
	})
	require.NoError(t, err)
	require.Len(t, init.Validators, 1)
	balance := func(addr sdk.AccAddress) int64 {
		ctx := ledger.NewUncachedContext(false, ledger.NewContext(true).BlockHeader())
		return ledger.BankKeeper.GetBalance(ctx, addr, denom).Amount.Int64()
	}
	for height := int64(1); height <= 3; height++ {
		now := initialTime.Add(time.Duration(height) * time.Second)
		var commit abci.CommitInfo
		var txs [][]byte
		if height > 1 {
			target := recovery
			if height == 3 {
				target = delegator.GetAddress()
			}
			send := banktypes.NewMsgSend(wallet, target, sdk.NewCoins(sdk.NewInt64Coin(denom, 2)))
			txs = [][]byte{signRecoveryTx(t, ledger, send, payer, listed, payer)}
			commit.Votes = []abci.VoteInfo{
				{Validator: abci.Validator{Address: pubkey.Address(), Power: 1}, BlockIdFlag: cmtproto.BlockIDFlagCommit},
			}
		}
		result, err := ledger.FinalizeBlock(&abci.RequestFinalizeBlock{
			Height: height, Txs: txs, Time: now, Hash: bytes.Repeat([]byte{byte(height)}, 32),
			ProposerAddress: pubkey.Address(), DecidedLastCommit: commit,
		})
		require.NoError(t, err)
		require.NotEmpty(t, result.AppHash)
		_, err = ledger.Commit()
		require.NoError(t, err)
		require.Equal(t, height, ledger.LastBlockHeight())
		if height == 1 {
			require.EqualValues(t, 10, balance(wallet))
			require.EqualValues(t, 10, balance(sponsor))
			continue
		}
		require.Len(t, result.TxResults, 1)
		tx := result.TxResults[0]
		if height == 2 {
			require.Zero(t, tx.Code, tx.Log)
		} else {
			require.NotZero(t, tx.Code)
			require.Contains(t, tx.Log, "only the recovery address")
		}
		require.EqualValues(t, 8, balance(wallet))
		require.EqualValues(t, 9, balance(sponsor))
		require.EqualValues(t, 2, balance(recovery))
		require.Zero(t, balance(delegator.GetAddress()))
	}
}
