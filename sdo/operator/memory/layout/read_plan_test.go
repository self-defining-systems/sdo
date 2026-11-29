package layout

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
)

// An entry point that reads the override of a repository Upkeep has not yet
// migrated reads it as the registered migration will write it, so a field a
// later schema retired never stops a start the migration would let through.
func TestReadDeploymentPlanOfAnOlderSchemaIsWhatMigrationWrites(t *testing.T) {
	files := map[string]string{
		SchemaVersionFile:                     "14\n",
		DeploymentPlanFile:                    `{"source":{"rendererId":"raw","config":{"@type":"type.googleapis.com/sdodev.contracts.v1alpha1.RawRenderConfig","paths":[".sdo/deployment/manifests"]}},"expectedWorkloadIds":["Deployment/app/web"]}` + "\n",
		DeploymentDir + "/manifests/web.yaml": "kind: Deployment\n",
	}
	root := deployTree(t, files)
	read, err := ReadDeploymentPlan(root)
	if err != nil {
		t.Fatal(err)
	}
	if text, _ := readTree(t, root, DeploymentPlanFile); text != files[DeploymentPlanFile] {
		t.Fatalf("reading changed the checkout: %q", text)
	}
	if _, err := Migrate(root); err != nil {
		t.Fatal(err)
	}
	migrated, _ := readTree(t, root, DeploymentPlanFile)
	if string(read) != migrated || strings.Contains(migrated, "expectedWorkloadIds") {
		t.Fatalf("read %q, migration wrote %q", read, migrated)
	}
}

// A current tree is read byte for byte (strict parsing stays the caller's);
// an absent override is fs.ErrNotExist at any schema; a newer schema is refused.
func TestReadDeploymentPlanOfTheCurrentSchemaIsTheFile(t *testing.T) {
	retired := `{"expectedWorkloadIds":["Deployment/app/web"]}` + "\n"
	current := deployTree(t, map[string]string{SchemaVersionFile: "15\n", DeploymentPlanFile: retired})
	if got, err := ReadDeploymentPlan(current); err != nil || string(got) != retired {
		t.Fatalf("current = %q, %v", got, err)
	}
	for _, version := range []string{"14\n", "15\n"} {
		if _, err := ReadDeploymentPlan(deployTree(t, map[string]string{SchemaVersionFile: version})); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("absent override at schema %q: %v", version, err)
		}
	}
	if _, err := ReadDeploymentPlan(deployTree(t, map[string]string{SchemaVersionFile: "99\n", DeploymentPlanFile: retired})); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a newer schema must be refused: %v", err)
	}
}
