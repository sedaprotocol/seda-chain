package recoverylock

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	authcodec "github.com/cosmos/cosmos-sdk/codec/address"

	"github.com/sedaprotocol/seda-chain/app/recoverylock/core"
)

const (
	MainnetChainID = "seda-1"
	AccountPrefix  = "seda"
)

const (
	testActivationHeight = 2
	testExpiryTime       = 2000000000
	testListed           = "f7707ed6d22fa8b4f60eb5440266357212217e73"
	testPayer            = "8c7c447d29019a791110544234b122b0e2046044"
	testSecondPayer      = "3815e0ab37edb526d2cbcc68f06852598f381678"
	testRecovery         = "11e10ae2fe3b70292ce3f05942159cec523fc2b7"
)

type manifest struct {
	ActivationHeight int64    `json:"activation_height"`
	ExpiryTime       int64    `json:"expiry_time"`
	RecoveryAddress  string   `json:"recovery_address"`
	FeePayers        []string `json:"fee_payers"`
	ListSHA256       string   `json:"list_sha256"`
	ListCount        int      `json:"list_count"`
	TestValues       bool     `json:"test_values"`
}

var manifestKeys = []string{
	"activation_height", "expiry_time", "recovery_address", "fee_payers",
	"list_sha256", "list_count", "test_values",
}

// ValidateRelease checks the embedded mainnet configuration.
func ValidateRelease() (*core.Config, error) {
	return parseManifest(listedFile, paramsFile)
}

// ConfigForChain loads the production configuration only for its chain.
func ConfigForChain(chainID string) *core.Config {
	if chainID != MainnetChainID {
		return testConfigForChain(chainID)
	}
	cfg, err := ValidateRelease()
	if err != nil {
		panic(fmt.Errorf("SEDA recovery lock manifest: %w", err))
	}
	return cfg
}

func parseManifest(list, params []byte) (*core.Config, error) {
	value, err := core.StrictJSON(params)
	if err != nil {
		return nil, err
	}
	fields, ok := value.(map[string]any)
	if !ok || len(fields) != len(manifestKeys) {
		return nil, fmt.Errorf("invalid recovery lock manifest fields")
	}
	for _, key := range manifestKeys {
		if fields[key] == nil {
			return nil, fmt.Errorf("missing manifest field %q", key)
		}
		if field, ok := fields[key].(string); ok && field == "SET_BEFORE_TAG" {
			return nil, fmt.Errorf("manifest field %q requires a release value", key)
		}
	}
	var p manifest
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	if p.TestValues || len(p.FeePayers) != 2 || p.FeePayers[0] == p.FeePayers[1] {
		return nil, fmt.Errorf("release requires production values and two distinct fee payers")
	}
	if p.ActivationHeight == testActivationHeight && p.ExpiryTime == testExpiryTime {
		return nil, fmt.Errorf("test activation and expiry are forbidden in release")
	}
	hash := sha256.Sum256(list)
	lines, ok := strings.CutSuffix(string(list), "\n")
	if !ok || hex.EncodeToString(hash[:]) != p.ListSHA256 {
		return nil, fmt.Errorf("release list hash or format mismatch")
	}
	addresses := strings.Split(lines, "\n")
	if len(addresses) != p.ListCount {
		return nil, fmt.Errorf("release list count mismatch")
	}
	ac := authcodec.NewBech32Codec(AccountPrefix)
	decode := func(addr string) ([]byte, error) {
		raw, err := ac.StringToBytes(addr)
		if err != nil {
			return nil, err
		}
		canonical, err := ac.BytesToString(raw)
		if err != nil || canonical != addr {
			return nil, fmt.Errorf("noncanonical release address")
		}
		switch hex.EncodeToString(raw) {
		case testListed, testPayer, testSecondPayer, testRecovery:
			return nil, fmt.Errorf("test addresses are forbidden in release")
		}
		return raw, nil
	}
	listed := make([][]byte, 0, len(addresses))
	for i, addr := range addresses {
		if i > 0 && addresses[i-1] >= addr {
			return nil, fmt.Errorf("release list is not strictly sorted")
		}
		raw, err := decode(addr)
		if err != nil {
			return nil, err
		}
		listed = append(listed, raw)
	}
	recovery, err := decode(p.RecoveryAddress)
	if err != nil {
		return nil, err
	}
	payers := make([][]byte, 0, len(p.FeePayers))
	for _, payer := range p.FeePayers {
		raw, err := decode(payer)
		if err != nil {
			return nil, err
		}
		payers = append(payers, raw)
	}
	return core.NewConfig(listed, recovery, payers, p.ActivationHeight, p.ExpiryTime)
}
