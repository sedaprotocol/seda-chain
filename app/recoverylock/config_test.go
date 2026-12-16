package recoverylock

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	authcodec "github.com/cosmos/cosmos-sdk/codec/address"

	"github.com/sedaprotocol/seda-chain/app/params"
)

func TestRecoveryLockManifest(t *testing.T) {
	require.Equal(t, params.Bech32PrefixAccAddr, AccountPrefix)
	keys := make([]string, 0, len(manifestKeys))
	typ := reflect.TypeFor[manifest]()
	for i := 0; i < typ.NumField(); i++ {
		keys = append(keys, typ.Field(i).Tag.Get("json"))
	}
	require.ElementsMatch(t, manifestKeys, keys)
	configured := bytes.ReplaceAll(paramsFile, []byte(`"SET_BEFORE_TAG"`), []byte("2000000000"))
	cfg, err := parseManifest(listedFile, configured)
	require.NoError(t, err)
	require.Len(t, cfg.Listed(), 28)
	require.Len(t, cfg.FeePayers(), 2)

	_, err = parseManifest(append(bytes.Clone(listedFile), '\n'), configured)
	require.ErrorContains(t, err, "hash or format mismatch")
	_, err = parseManifest(listedFile, bytes.Replace(configured, []byte(": false"), []byte(": true"), 1))
	require.ErrorContains(t, err, "requires production values")
	var release manifest
	require.NoError(t, json.Unmarshal(configured, &release))
	fakeRecovery, err := hex.DecodeString(testRecovery)
	require.NoError(t, err)
	release.RecoveryAddress, err = authcodec.NewBech32Codec(AccountPrefix).BytesToString(fakeRecovery)
	require.NoError(t, err)
	withTestAddress, err := json.Marshal(release)
	require.NoError(t, err)
	_, err = parseManifest(listedFile, withTestAddress)
	require.ErrorContains(t, err, "test addresses are forbidden")
	if bytes.Contains(paramsFile, []byte("SET_BEFORE_TAG")) {
		_, err = ValidateRelease()
		require.ErrorContains(t, err, "requires a release value")
		require.Panics(t, func() { ConfigForChain(MainnetChainID) })
	}
	require.Nil(t, ConfigForChain("seda-testnet"))
}

func TestRecoveryLockRejectsFixtureTiming(t *testing.T) {
	configured := bytes.ReplaceAll(paramsFile, []byte(`"SET_BEFORE_TAG"`), []byte("2000000000"))
	var release manifest
	require.NoError(t, json.Unmarshal(configured, &release))
	for _, tc := range []struct {
		name           string
		height, expiry int64
		rejected       bool
	}{
		{"fixture pair", testActivationHeight, testExpiryTime, true},
		{"fixture height only", testActivationHeight, testExpiryTime + 1, false},
		{"fixture expiry only", testActivationHeight + 1, testExpiryTime, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release.ActivationHeight, release.ExpiryTime = tc.height, tc.expiry
			raw, err := json.Marshal(release)
			require.NoError(t, err)
			_, err = parseManifest(listedFile, raw)
			if tc.rejected {
				require.ErrorContains(t, err, "test activation and expiry")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestRecoveryLockReleaseManifest(t *testing.T) {
	if os.Getenv("SEDA_REQUIRE_RELEASE_MANIFEST") != "1" {
		t.Skip("release manifest gate only")
	}
	_, err := ValidateRelease()
	require.NoError(t, err)
}

func BenchmarkRecoveryLockList(b *testing.B) {
	configured := bytes.ReplaceAll(paramsFile, []byte(`"SET_BEFORE_TAG"`), []byte("2000000000"))
	cfg, err := parseManifest(listedFile, configured)
	require.NoError(b, err)
	listed := cfg.Listed()
	recovery := cfg.Recovery()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !cfg.IsListed(listed[i%len(listed)]) || cfg.IsListed(recovery) {
			b.Fatal("unexpected list membership")
		}
	}
}
