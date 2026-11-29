package operatorcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sdo.dev/operator/internal/testutil"
	"sdo.dev/operator/memory/layout"
)

// unmigratedRepository is a synthetic schema-14 checkout whose override still
// carries a field schema 15 retired. Upkeep's startup migration drops it.
func unmigratedRepository(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for rel, text := range map[string]string{
		layout.SchemaVersionFile:  "14\n",
		layout.DeploymentPlanFile: `{"source":` + kustomizeSourceJSON + `,"expectedWorkloadIds":["Deployment/shop/web"]}` + "\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// install-existing reads an older repository's override as the startup
// migration will leave it, instead of refusing a field the migration drops.
func TestInstallExistingReadsAnUnmigratedOverride(t *testing.T) {
	source, err := installDeploymentSource(InstallExistingConfig{Repository: unmigratedRepository(t)})
	if err != nil || source.GetRendererId() != "kustomize" {
		t.Fatalf("install-existing on a schema-14 override = %v, %v", source, err)
	}
}

// The controller's start check lets an older repository through to the
// startup Upkeep migration, which it would otherwise never reach.
func TestControllerStartsOnAnUnmigratedOverride(t *testing.T) {
	if err := checkControllerStartPlan(unmigratedRepository(t)); err != nil {
		t.Fatalf("controller start check on a schema-14 override: %v", err)
	}
	current := unmigratedRepository(t)
	if err := os.WriteFile(filepath.Join(current, filepath.FromSlash(layout.SchemaVersionFile)), []byte("15\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkControllerStartPlan(current); err == nil {
		t.Fatal("a current repository whose override carries a retired field must not start")
	}
}

// The accepted audit reports what the controller will run: an older accepted
// repository is checked as its startup Upkeep migration leaves it, so the
// audit of a schema-14 tree reports exactly what the audit of its migrated
// tree reports, and the checkout is left as it was.
func TestAcceptedMemoryCheckAuditsAnUnmigratedTreeAsMigrated(t *testing.T) {
	audit := func(root string) string {
		testutil.InitGit(t, root)
		testutil.Git(t, root, "add", "-A")
		testutil.Git(t, root, "commit", "-qm", "synthetic")
		_, stdout, stderr := runMemory(t, memoryCheckEnv(t), "check", "--accepted", "--root", root)
		if stderr != "" {
			t.Fatalf("accepted check failed: %s", stderr)
		}
		if status := testutil.Git(t, root, "status", "--porcelain"); strings.TrimSpace(status) != "" {
			t.Fatalf("the audit changed the checkout: %s", status)
		}
		return stdout
	}
	old := unmigratedRepository(t)
	migrated := unmigratedRepository(t)
	if _, err := layout.Migrate(migrated); err != nil {
		t.Fatal(err)
	}
	if got, want := audit(old), audit(migrated); got != want {
		t.Fatalf("schema-14 audit:\n%s\nmigrated audit:\n%s", got, want)
	}
}
