package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveChainID(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "config", "genesis.json")
	require.NoError(t, os.Mkdir(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(`{"chain_id":"seda-1","initial_height":"1","app_state":{}}`), 0o600))

	id, err := resolveChainID(home, "", "")
	require.NoError(t, err)
	require.Equal(t, "seda-1", id)
	id, err = resolveChainID(home, "seda-1", path)
	require.NoError(t, err)
	require.Equal(t, "seda-1", id)
	_, err = resolveChainID(home, "seda-testnet", "config/genesis.json")
	require.ErrorContains(t, err, `configured chain ID "seda-testnet" conflicts with genesis chain ID "seda-1"`)
	id, err = resolveChainID(home, "seda-testnet", "missing.json")
	require.NoError(t, err)
	require.Equal(t, "seda-testnet", id)
}
