package v2

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tphakala/birdnet-go/internal/datastore/dbserver"
)

func TestV2TableName(t *testing.T) {
	tests := []struct {
		baseName string
		want     string
	}{
		{"labels", "v2_labels"},
		{"detections", "v2_detections"},
		{"migration_states", "v2_migration_states"},
	}

	for _, tt := range tests {
		t.Run(tt.baseName, func(t *testing.T) {
			got := V2TableName(tt.baseName)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestTableOptionsFor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		schemaCharset string
		wantOptions   string
		wantApply     bool
	}{
		{"utf8mb4 schema keeps its own default", dbserver.CharsetUTF8MB4, "", false},
		{"latin1 schema gets explicit utf8mb4", "latin1", utf8mb4TableOptions, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			options, apply := tableOptionsFor(tt.schemaCharset)
			assert.Equal(t, tt.wantApply, apply)
			assert.Equal(t, tt.wantOptions, options)
		})
	}
}
