package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestStressDefaultPathIsNotExpandedAtInit checks that the default stress test path is kept as
// "~/.edssser" and is expanded only when the stress command runs. So cel-shed does not need a home
// dir to start.
func TestStressDefaultPathIsNotExpandedAtInit(t *testing.T) {
	flag := edsStoreStress.Flags().Lookup(edsStorePathFlag)
	require.NotNil(t, flag)
	require.Equal(t, "~/.edssser", flag.DefValue)
}
