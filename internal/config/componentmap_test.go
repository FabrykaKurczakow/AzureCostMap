package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	defaults "github.com/FabrykaKurczakow/AzureCostMap/config"
	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// componentMapPath is the real curated map, loaded from the repo root (tests run
// from the package directory, so step up two levels to the repo root).
const componentMapPath = "../../config/component-map.yaml"

func TestLoadComponentMap_RealFile(t *testing.T) {
	t.Parallel()

	got, err := LoadComponentMap(componentMapPath, nil)
	if err != nil {
		t.Fatalf("LoadComponentMap: %v", err)
	}
	want := model.Classification{
		EnvTagKey: "environment",
		Levels: []model.HierarchyLevel{
			{Tag: "solution", InheritFromManagedRG: true},
			{Tag: "component", ByType: map[string]string{
				"microsoft.compute/disks":             "storage",
				"microsoft.network/loadbalancers":     "network",
				"microsoft.network/publicipaddresses": "network",
			}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("LoadComponentMap = %+v, want %+v", got, want)
	}
}

// TestLoadComponentMap_DottedByTypeKeysSurvive: with the \x00 key delimiter, dotted ARM
// types inside a list element stay one key, and keys are lowercased.
func TestLoadComponentMap_DottedByTypeKeysSurvive(t *testing.T) {
	t.Parallel()

	path := writeTempYAML(t, `env_tag_key: env
hierarchy:
  - tag: team
    by_type:
      Microsoft.Compute/Disks: storage
      microsoft.web/sites.slots: web
  - tag: app
`)
	c, err := LoadComponentMap(path, nil)
	if err != nil {
		t.Fatalf("LoadComponentMap: %v", err)
	}
	want := map[string]string{"microsoft.compute/disks": "storage", "microsoft.web/sites.slots": "web"}
	if len(c.Levels) != 2 || !reflect.DeepEqual(c.Levels[0].ByType, want) || c.Levels[1].ByType != nil {
		t.Errorf("levels = %+v, want team by_type %v and app with none", c.Levels, want)
	}
}

func TestLoadComponentMap_EmptyHierarchyIsZeroLevels(t *testing.T) {
	t.Parallel()

	c, err := LoadComponentMap(writeTempYAML(t, "env_tag_key: environment\nhierarchy: []\n"), nil)
	if err != nil {
		t.Fatalf("LoadComponentMap: %v", err)
	}
	if c.EnvTagKey != "environment" || len(c.Levels) != 0 {
		t.Errorf("got %+v, want environment and 0 levels", c)
	}
}

func TestLoadComponentMap_Rejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		yaml    string
		wantErr []string
	}{
		{"missing hierarchy", "env_tag_key: environment\n",
			[]string{"hierarchy is required", "hierarchy: []"}},
		{"null hierarchy", "env_tag_key: environment\nhierarchy:\n",
			[]string{"hierarchy is required"}},
		{"missing env_tag_key", "hierarchy: []\n", []string{"env_tag_key is required"}},
		{"removed solution_tag_key", "env_tag_key: e\nsolution_tag_key: solution\nhierarchy: []\n",
			[]string{"solution_tag_key", "hierarchy level"}},
		{"removed component_tag_key", "env_tag_key: e\ncomponent_tag_key: component\nhierarchy: []\n",
			[]string{"component_tag_key", "hierarchy level"}},
		{"removed component_by_type", "env_tag_key: e\nhierarchy: []\ncomponent_by_type:\n  microsoft.compute/disks: storage\n",
			[]string{"component_by_type", "by_type map of a hierarchy level"}},
		{"typo inside a level", "env_tag_key: e\nhierarchy:\n  - tag: solution\n    inherit_from_managedrg: true\n",
			[]string{"inherit_from_managedrg"}},
		{"unknown top-level key", "env_tag_key: e\nhierarchy: []\nextra: 1\n", []string{"extra"}},
		{"empty tag", "env_tag_key: e\nhierarchy:\n  - tag: a\n  - by_type: {x/y: z}\n",
			[]string{"hierarchy[1]", "tag is empty"}},
		{"duplicate tag case-insensitive", "env_tag_key: e\nhierarchy:\n  - tag: Team\n  - tag: app\n  - tag: team\n",
			[]string{"hierarchy[2]", `"team"`, "hierarchy[0]"}},
		{"tag equals env_tag_key", "env_tag_key: Env\nhierarchy:\n  - tag: env\n",
			[]string{"hierarchy[0]", `"env"`, "env_tag_key"}},
		{"fixed level name tenant", "env_tag_key: e\nhierarchy:\n  - tag: Tenant\n", []string{"hierarchy[0]", `"Tenant"`, "fixed tree level"}},
		{"fixed level name environment", "env_tag_key: e\nhierarchy:\n  - tag: environment\n", []string{"hierarchy[0]", "fixed tree level"}},
		{"fixed level name resource", "env_tag_key: e\nhierarchy:\n  - tag: resource\n", []string{"fixed tree level"}},
		{"fixed level name category", "env_tag_key: e\nhierarchy:\n  - tag: category\n", []string{"fixed tree level"}},
		{"fixed level name meter", "env_tag_key: e\nhierarchy:\n  - tag: METER\n", []string{"fixed tree level"}},
		{"export column collision between levels", "env_tag_key: e\nhierarchy:\n  - tag: cost-center\n  - tag: cost_center\n",
			[]string{"hierarchy[1]", "x_Cost_center", "collides"}},
		// The only tags whose column would be x_Environment are fixed level names.
		{"tag whose column is x_Environment", "env_tag_key: env\nhierarchy:\n  - tag: Environment\n",
			[]string{"hierarchy[0]"}},
		{"empty by_type value", "env_tag_key: e\nhierarchy:\n  - tag: app\n  - tag: team\n    by_type:\n      microsoft.compute/disks: \"\"\n",
			[]string{"hierarchy[1]", `"team"`, `by_type value for "microsoft.compute/disks" is empty`}},
		{"whitespace-only by_type value", "env_tag_key: e\nhierarchy:\n  - tag: team\n    by_type:\n      microsoft.compute/disks: \"  \"\n",
			[]string{"hierarchy[0]", `"team"`, "is empty"}},
		{"null by_type value", "env_tag_key: e\nhierarchy:\n  - tag: team\n    by_type:\n      microsoft.compute/disks:\n",
			[]string{"hierarchy[0]", `"team"`, "is empty"}},
		{"by_type keys colliding after lowercasing", "env_tag_key: e\nhierarchy:\n  - tag: team\n    by_type:\n      Microsoft.Compute/Disks: storage\n      microsoft.compute/disks: disk\n",
			[]string{"hierarchy[0]", `"team"`, `"Microsoft.Compute/Disks"`, `"microsoft.compute/disks"`, "same ARM type"}},
		{"tag with leading whitespace", "env_tag_key: e\nhierarchy:\n  - tag: \" team\"\n",
			[]string{"hierarchy[0]", `" team"`, "leading or trailing whitespace"}},
		{"tag with trailing whitespace", "env_tag_key: e\nhierarchy:\n  - tag: app\n  - tag: \"team \"\n",
			[]string{"hierarchy[1]", `"team "`, "leading or trailing whitespace"}},
		{"env_tag_key with whitespace", "env_tag_key: \"env \"\nhierarchy: []\n",
			[]string{"env_tag_key", `"env "`, "leading or trailing whitespace"}},
		{"whitespace-only env_tag_key", "env_tag_key: \"  \"\nhierarchy: []\n", []string{"env_tag_key is required"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadComponentMap(writeTempYAML(t, tt.yaml), nil)
			if err == nil {
				t.Fatalf("want an error containing %q, got nil", tt.wantErr)
			}
			for _, w := range tt.wantErr {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error = %q, want it to contain %q", err.Error(), w)
				}
			}
		})
	}
}

// TestFOCUSLevelColumn pins the export column naming: x_ + sanitized tag with its first
// rune upper-cased.
func TestFOCUSLevelColumn(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"solution":    "x_Solution",
		"component":   "x_Component",
		"cost-center": "x_Cost_center",
		"Team.Name":   "x_Team_Name",
		"9lives":      "x_9lives",
		"żółw":        "x____w",
	}
	for tag, want := range tests {
		if got := model.FOCUSLevelColumn(tag); got != want {
			t.Errorf("FOCUSLevelColumn(%q) = %q, want %q", tag, got, want)
		}
	}
}

// The precedence tests change the working directory, so they cannot run in parallel.

func TestLoadComponentMap_EmbeddedWhenNoFile(t *testing.T) {
	want, err := LoadComponentMap(componentMapPath, nil)
	if err != nil {
		t.Fatalf("LoadComponentMap of the repo file: %v", err)
	}
	t.Chdir(t.TempDir())

	got, err := LoadComponentMap("", defaults.ComponentMap())
	if err != nil {
		t.Fatalf("LoadComponentMap from the embedded default: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("embedded map = %+v, want the content of config/component-map.yaml %+v", got, want)
	}
}

func TestLoadComponentMap_WorkingDirFileOverridesEmbedded(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	local := "env_tag_key: env\nhierarchy:\n  - tag: sol\n"
	if err := os.WriteFile(filepath.Join(dir, DefaultComponentMapPath), []byte(local), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	c, err := LoadComponentMap("", defaults.ComponentMap())
	if err != nil {
		t.Fatalf("LoadComponentMap: %v", err)
	}
	if got := c.Keys(); !reflect.DeepEqual(got, []string{"sol"}) {
		t.Errorf("keys = %v, want [sol] from the working-directory file", got)
	}

	// An explicit path beats both the working-directory file and the embedded copy.
	explicit := writeTempYAML(t, "env_tag_key: e\nhierarchy:\n  - tag: explicit\n")
	if c, err = LoadComponentMap(explicit, defaults.ComponentMap()); err != nil {
		t.Fatalf("LoadComponentMap(explicit): %v", err)
	}
	if got := c.Keys(); !reflect.DeepEqual(got, []string{"explicit"}) {
		t.Errorf("keys = %v, want [explicit]", got)
	}
}

func TestLoadComponentMap_MissingExplicitPathFails(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "nope.yaml")
	if _, err := LoadComponentMap(missing, defaults.ComponentMap()); err == nil {
		t.Fatal("want an error for a missing explicit path, not a fallback to the embedded map")
	}
}

func TestLoad_ComponentMapPathFromEnv(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "t")
	t.Setenv("AZURE_CLIENT_ID", "c")
	t.Setenv("AZURE_CLIENT_SECRET", "s")
	t.Setenv("AZURECOSTMAP_MGMT_GROUP", "mg")
	t.Setenv("NEO4J_PASSWORD", "pw")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Classification.ComponentMapPath != "" {
		t.Errorf("default component map path = %q, want empty (working dir, then embedded)", cfg.Classification.ComponentMapPath)
	}
	t.Setenv("AZURECOSTMAP_CLASSIFICATION_COMPONENT_MAP_PATH", "/etc/costmap/map.yaml")
	if cfg, err = Load(""); err != nil {
		t.Fatalf("Load with env path: %v", err)
	}
	if cfg.Classification.ComponentMapPath != "/etc/costmap/map.yaml" {
		t.Errorf("component map path = %q, want the env value", cfg.Classification.ComponentMapPath)
	}
}

// writeTempYAML writes content to a .yaml file in the test's temp dir and returns
// its path.
func writeTempYAML(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "component-map.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing temp yaml: %v", err)
	}
	return path
}
