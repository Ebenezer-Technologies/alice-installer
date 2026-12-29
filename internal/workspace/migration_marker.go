package workspace

import "path/filepath"

// MigrationMarkerPath exists while a migration has written the workspace but not
// finished: detection then still offers the migration.
func MigrationMarkerPath(workspaceDir string) string {
	return filepath.Join(workspaceDir, "migration-not-completed")
}
