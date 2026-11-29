package layout

import (
	"fmt"
)

// ReadDeploymentPlan returns the bytes of .sdo/deployment/plan.yaml (the
// optional override) as a repository of the current schema holds them. A
// repository of an older schema is read as Migrate will leave it: the plan the
// registered migration would write, without touching the checkout. Every entry
// point that reads an accepted override before the startup Upkeep migration has
// committed (install, controller start, tree preparation) therefore parses the
// current schema strictly and still reaches that migration. An absent override
// is an error satisfying errors.Is(err, fs.ErrNotExist); a newer schema is
// refused.
func ReadDeploymentPlan(root string) ([]byte, error) {
	older, err := NeedsMigration(root)
	if err != nil {
		return nil, err
	}
	if older {
		migration, err := planDeploymentMigration(root)
		if err != nil {
			return nil, fmt.Errorf("migrate to schema %d: %w", CurrentSchemaVersion, err)
		}
		if w, ok := migration.writes[DeploymentPlanFile]; ok {
			return w.data, nil
		}
	}
	data, _, err := readRegularFile(root, DeploymentPlanFile)
	return data, err
}

// NeedsMigration reports whether the operational memory at root is of an older
// schema than this build reads, so Upkeep's migration will rewrite it. A newer
// schema is an error.
func NeedsMigration(root string) (bool, error) {
	version, err := readSchemaVersion(root)
	if err != nil {
		return false, err
	}
	if version < 0 || version > CurrentSchemaVersion {
		return false, fmt.Errorf("operational memory schema version %d is not one this build (schema %d) reads or migrates", version, CurrentSchemaVersion)
	}
	return version < CurrentSchemaVersion, nil
}
