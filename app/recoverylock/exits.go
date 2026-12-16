package recoverylock

import (
	"bytes"
	"context"
	"encoding/hex"

	ethcrypto "github.com/ethereum/go-ethereum/crypto"

	wasmtypes "github.com/CosmWasm/wasmd/x/wasm/types"

	storetypes "cosmossdk.io/store/types"

	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/sedaprotocol/seda-chain/app/recoverylock/core"
)

// WasmReader reads the code currently associated with a contract.
type WasmReader interface {
	GetContractInfo(context.Context, sdk.AccAddress) *wasmtypes.ContractInfo
	GetCodeInfo(context.Context, uint64) *wasmtypes.CodeInfo
}

// coreChecksum identifies the accepted SEDA Core code.
const coreChecksum = "886dee2b8952c56662dc949f728751367560fbfa6e07d6b4c6c7af81f0c00c69"

const (
	coreUnstakeAction  = "unstake"
	coreWithdrawAction = "withdraw"
)

// SetCoreRegistration sets the reader for the chain's registered Core address.
func (l *Lock) SetCoreRegistration(read func(context.Context) (string, error)) {
	l.coreRegistration = read
}

func (l *Lock) isCoreContract(ctx sdk.Context, address string) bool {
	if l.coreRegistration == nil {
		return false
	}
	registered, err := l.coreRegistration(ctx.WithGasMeter(storetypes.NewInfiniteGasMeter()))
	if err != nil || registered == "" {
		return false
	}
	expected, err := l.AddrBytes(registered)
	if err != nil {
		return false
	}
	target, err := l.AddrBytes(address)
	return err == nil && bytes.Equal(expected, target)
}

func (l *Lock) checkCoreExit(ctx sdk.Context, c *core.Config, msg *wasmtypes.MsgExecuteContract, signer []byte) error {
	if !l.isCoreContract(ctx, msg.Contract) {
		return lockedf("contract is not the registered Core contract")
	}
	contract, err := l.AddrBytes(msg.Contract)
	if err != nil {
		return err
	}
	info := l.wasm.GetContractInfo(ctx, contract)
	if info == nil {
		return lockedf("contract does not exist")
	}
	code := l.wasm.GetCodeInfo(ctx, info.CodeID)
	if code == nil || hex.EncodeToString(code.CodeHash) != coreChecksum {
		return lockedf("contract code is not approved for recovery exits")
	}
	value, err := core.StrictJSON(msg.Msg)
	if err != nil {
		return err
	}
	top, ok := value.(map[string]any)
	if !ok || len(top) != 1 {
		return lockedf("expected one Core action")
	}
	action, body, owner := coreStakingAction(top)
	if !bytes.Equal(owner, signer) {
		return lockedf("executor key must belong to the recovery signer")
	}
	if action == coreUnstakeAction && len(body) == 2 && body["proof"] != nil {
		return nil
	}
	if action == coreWithdrawAction && len(body) == 3 && body["proof"] != nil {
		if dest, ok := body["withdraw_address"].(string); ok {
			raw, err := l.AddrBytes(dest)
			if err == nil && c.IsRecovery(raw) {
				return nil
			}
		}
	}
	return lockedf("Core recovery allows unstaking and withdrawing to the recovery address")
}

func coreExecutorOwner(raw []byte) ([]byte, error) {
	value, err := core.StrictJSON(raw)
	if err != nil {
		return nil, lockedf("invalid Core JSON: %v", err)
	}
	top, ok := value.(map[string]any)
	if !ok || len(top) != 1 {
		return nil, lockedf("expected one Core action")
	}
	for _, action := range []string{"stake", coreUnstakeAction, coreWithdrawAction, "commit_data_result", "reveal_data_result"} {
		body, ok := top[action].(map[string]any)
		if !ok {
			continue
		}
		key, ok := body["public_key"].(string)
		if !ok {
			return nil, lockedf("expected a string Core public key")
		}
		return secp256k1Address(key), nil
	}
	return nil, nil
}

func coreStakingAction(top map[string]any) (string, map[string]any, []byte) {
	for _, action := range []string{"stake", coreUnstakeAction, coreWithdrawAction} {
		body, ok := top[action].(map[string]any)
		if !ok {
			continue
		}
		key, _ := body["public_key"].(string)
		return action, body, secp256k1Address(key)
	}
	return "", nil, nil
}

func secp256k1Address(key string) []byte {
	publicKey, err := hex.DecodeString(key)
	if err != nil {
		return nil
	}
	if len(publicKey) != secp256k1.PubKeySize {
		decoded, err := ethcrypto.UnmarshalPubkey(publicKey)
		if err != nil {
			return nil
		}
		publicKey = ethcrypto.CompressPubkey(decoded)
	}
	return (&secp256k1.PubKey{Key: publicKey}).Address()
}
