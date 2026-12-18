package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	defaults "github.com/FabrykaKurczakow/AzureCostMap/config"
)

// componentMapPath is the real curated map, loaded from the repo root (tests run
// from the package directory, so step up two levels to the repo root).
const componentMapPath = "../../config/component-map.yaml"

func TestLoadComponentMap_RealFile(t *testing.T) {
	t.Parallel()

	cm, err := LoadComponentMap(componentMapPath, nil)
	if err != nil {
		t.Fatalf("LoadComponentMap: %v", err)
	}

	// The three tag keys naming each independent dimension are read verbatim.
	if cm.SolutionTagKey != "solution" {
		t.Errorf("SolutionTagKey = %q, want solution", cm.SolutionTagKey)
	}
	if cm.ComponentTagKey != "component" {
		t.Errorf("ComponentTagKey = %q, want component", cm.ComponentTagKey)
	}
	if cm.EnvTagKey != "environment" {
		t.Errorf("EnvTagKey = %q, want environment", cm.EnvTagKey)
	}

	t.Run("component_by_type override keys lowercased", func(t *testing.T) {
		tests := []struct {
			armType       string
			wantComponent string
		}{
			{"microsoft.compute/disks", "storage"},
			{"microsoft.network/loadbalancers", "network"},
			{"microsoft.network/publicipaddresses", "network"},
		}
		for _, tt := range tests {
			if got := cm.ComponentByType[tt.armType]; got != tt.wantComponent {
				t.Errorf("ComponentByType[%q] = %q, want %q", tt.armType, got, tt.wantComponent)
			}
		}
		if _, ok := cm.ComponentByType["not-a-type"]; ok {
			t.Errorf("unexpected component_by_type entry for a bogus type")
		}
	})

	t.Run("Classify precedence (tag -> type override -> unassigned)", func(t *testing.T) {
		// Component tag value wins verbatim (no closed-set validation).
		if got := cm.Classify("anything-goes", "microsoft.compute/disks"); got != "anything-goes" {
			t.Errorf("tag-value precedence: got %q, want anything-goes", got)
		}
		// No tag → component_by_type override on the ARM type.
		if got := cm.Classify("", "microsoft.compute/disks"); got != "storage" {
			t.Errorf("type override: got %q, want storage", got)
		}
		// Type override lookup is case-insensitive on the ARM type key.
		if got := cm.Classify("", "Microsoft.Compute/Disks"); got != "storage" {
			t.Errorf("case-insensitive type: got %q, want storage", got)
		}
		// No tag, type not in the override → unassigned.
		if got := cm.Classify("", "microsoft.unknown/things"); got != "unassigned" {
			t.Errorf("catch-all: got %q, want unassigned", got)
		}
	})
}

func TestLoadComponentMap_MissingTagKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name:    "missing solution_tag_key",
			yaml:    "component_tag_key: component\nenv_tag_key: environment\n",
			wantErr: "solution_tag_key is required",
		},
		{
			name:    "missing component_tag_key",
			yaml:    "solution_tag_key: solution\nenv_tag_key: environment\n",
			wantErr: "component_tag_key is required",
		},
		{
			name:    "missing env_tag_key",
			yaml:    "solution_tag_key: solution\ncomponent_tag_key: component\n",
			wantErr: "env_tag_key is required",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := writeTempYAML(t, tt.yaml)
			_, err := LoadComponentMap(path, nil)
			if err == nil {
				t.Fatalf("LoadComponentMap(%q): want error containing %q, got nil", tt.name, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestLoadComponentMap_ComponentByTypeOptional(t *testing.T) {
	t.Parallel()

	// The three tag keys present, no component_by_type at all — valid (every untagged
	// resource then resolves to 'unassigned').
	path := writeTempYAML(t, "solution_tag_key: solution\ncomponent_tag_key: component\nenv_tag_key: environment\n")
	cm, err := LoadComponentMap(path, nil)
	if err != nil {
		t.Fatalf("LoadComponentMap with no component_by_type: %v", err)
	}
	if len(cm.ComponentByType) != 0 {
		t.Errorf("ComponentByType = %v, want empty", cm.ComponentByType)
	}
	if got := cm.Classify("", "microsoft.compute/disks"); got != "unassigned" {
		t.Errorf("Classify with empty override: got %q, want unassigned", got)
	}
}

// The precedence tests change the working directory, so they cannot run in parallel.

func TestLoadComponentMap_EmbeddedWhenNoFile(t *testing.T) {
	want, err := LoadComponentMap(componentMapPath, nil)
	if err != nil {
		t.Fatalf("LoadComponentMap of the repo file: %v", err)
	}
	t.Chdir(t.TempDir())

	cm, err := LoadComponentMap("", defaults.ComponentMap())
	if err != nil {
		t.Fatalf("LoadComponentMap from the embedded default: %v", err)
	}
	if cm.SolutionTagKey != want.SolutionTagKey || cm.ComponentTagKey != want.ComponentTagKey ||
		cm.EnvTagKey != want.EnvTagKey || len(cm.ComponentByType) != len(want.ComponentByType) {
		t.Errorf("embedded map = %+v, want the content of config/component-map.yaml %+v", cm, want)
	}
}

func TestLoadComponentMap_WorkingDirFileOverridesEmbedded(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	local := "solution_tag_key: sol\ncomponent_tag_key: comp\nenv_tag_key: env\n"
	if err := os.WriteFile(filepath.Join(dir, DefaultComponentMapPath), []byte(local), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	cm, err := LoadComponentMap("", defaults.ComponentMap())
	if err != nil {
		t.Fatalf("LoadComponentMap: %v", err)
	}
	if cm.SolutionTagKey != "sol" {
		t.Errorf("SolutionTagKey = %q, want sol from the working-directory file", cm.SolutionTagKey)
	}

	// An explicit path beats both the working-directory file and the embedded copy.
	explicit := writeTempYAML(t, "solution_tag_key: explicit\ncomponent_tag_key: c\nenv_tag_key: e\n")
	if cm, err = LoadComponentMap(explicit, defaults.ComponentMap()); err != nil {
		t.Fatalf("LoadComponentMap(explicit): %v", err)
	}
	if cm.SolutionTagKey != "explicit" {
		t.Errorf("SolutionTagKey = %q, want explicit", cm.SolutionTagKey)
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
