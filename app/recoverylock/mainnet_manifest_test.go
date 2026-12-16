//go:build recoverylock_test

package recoverylock

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	authcodec "github.com/cosmos/cosmos-sdk/codec/address"
)

// InstallMainnetManifest sets the block window and substitutes throwaway signers in memory.
func InstallMainnetManifest(t *testing.T, listed, payer []byte) []byte {
	t.Helper()
	originalList, originalParams := listedFile, paramsFile
	t.Cleanup(func() { listedFile, paramsFile = originalList, originalParams })
	var release manifest
	require.NoError(t, json.Unmarshal(bytes.ReplaceAll(paramsFile, []byte(`"SET_BEFORE_TAG"`), []byte("0")), &release))
	release.ActivationHeight, release.ExpiryTime = 2, 1700001000
	ac := authcodec.NewBech32Codec(AccountPrefix)
	wallet, err := ac.BytesToString(listed)
	require.NoError(t, err)
	wallets := strings.Split(strings.TrimSuffix(string(listedFile), "\n"), "\n")
	wallets = append(wallets, wallet)
	slices.Sort(wallets)
	listedFile = []byte(strings.Join(wallets, "\n") + "\n")
	hash := sha256.Sum256(listedFile)
	release.ListSHA256, release.ListCount = hex.EncodeToString(hash[:]), len(wallets)
	release.FeePayers[0], err = ac.BytesToString(payer)
	require.NoError(t, err)
	paramsFile, err = json.Marshal(release)
	require.NoError(t, err)
	cfg, err := ValidateRelease()
	require.NoError(t, err)
	return cfg.Recovery()
}
