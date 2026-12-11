// Package v2 provides the v2 normalized database implementation.
package v2

import (
	"path/filepath"
	"strings"
)

// deriveV2Path derives the v2 migration path from the configured path.
// Inserts "_v2" before the file extension.
func deriveV2Path(configuredPath string) string {
	dir := filepath.Dir(configuredPath)
	base := filepath.Base(configuredPath)
	ext := filepath.Ext(base)
	name := strings.TrimSuffix(base, ext)

	// Insert _v2 before extension
	// birdnet.db → birdnet_v2.db
	// mybirds.sqlite → mybirds_v2.sqlite
	// database → database_v2
	return filepath.Join(dir, name+"_v2"+ext)
}

// V2MigrationPathFromConfigured is a convenience function that derives
// the v2 migration path from a configured path.
func V2MigrationPathFromConfigured(configuredPath string) string {
	return deriveV2Path(configuredPath)
}
