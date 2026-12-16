//go:build !recoverylock_test

package recoverylock

import "github.com/sedaprotocol/seda-chain/app/recoverylock/core"

func testConfigForChain(string) *core.Config { return nil }
