package diskmanager

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDiskReadingsRejectInvalidPath verifies that every disk reading returns an error
// for a path the operating system cannot take, on all platforms.
func TestDiskReadingsRejectInvalidPath(t *testing.T) {
	t.Parallel()
	const path = "clips\x00"

	_, err := GetDetailedDiskUsage(path)
	require.Error(t, err)
	_, err = GetDiskUsage(path)
	require.Error(t, err)
	_, err = GetAvailableSpace(path)
	require.Error(t, err)
}
