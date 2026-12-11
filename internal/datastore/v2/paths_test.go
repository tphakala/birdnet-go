package v2

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDeriveV2Path(t *testing.T) {
	tests := []struct {
		name           string
		configuredPath string
		expectedV2Path string
	}{
		{
			name:           "standard db extension",
			configuredPath: "/data/birdnet.db",
			expectedV2Path: "/data/birdnet_v2.db",
		},
		{
			name:           "sqlite extension",
			configuredPath: "/data/mybirds.sqlite",
			expectedV2Path: "/data/mybirds_v2.sqlite",
		},
		{
			name:           "no extension",
			configuredPath: "/data/database",
			expectedV2Path: "/data/database_v2",
		},
		{
			name:           "multiple dots in filename",
			configuredPath: "/data/my.bird.db",
			expectedV2Path: "/data/my.bird_v2.db",
		},
		{
			name:           "hidden file with extension",
			configuredPath: "/data/.birdnet.db",
			expectedV2Path: "/data/.birdnet_v2.db",
		},
		{
			name:           "relative path",
			configuredPath: "birdnet.db",
			expectedV2Path: "birdnet_v2.db",
		},
		{
			name:           "nested directory",
			configuredPath: "/home/user/data/db/birdnet.db",
			expectedV2Path: "/home/user/data/db/birdnet_v2.db",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := deriveV2Path(tt.configuredPath)
			// deriveV2Path uses filepath, which emits OS-native separators
			// (backslashes on Windows). The cases use forward-slash literals, so
			// normalize before comparing to assert the path structure, not the
			// platform separator.
			assert.Equal(t, tt.expectedV2Path, filepath.ToSlash(result))
		})
	}
}
