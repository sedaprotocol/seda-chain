//go:build recoverylock_test

package recoverylock

import (
	"encoding/hex"

	"github.com/sedaprotocol/seda-chain/app/recoverylock/core"
)

func testConfigForChain(chainID string) *core.Config {
	if chainID != "seda-recovery-lock-test" {
		return nil
	}
	listed, _ := hex.DecodeString(testListed)
	payer, _ := hex.DecodeString(testPayer)
	second, _ := hex.DecodeString(testSecondPayer)
	recovery, _ := hex.DecodeString(testRecovery)
	cfg, err := core.NewConfig([][]byte{listed}, recovery, [][]byte{payer, second}, testActivationHeight, testExpiryTime)
	if err != nil {
		panic(err)
	}
	return cfg
}
