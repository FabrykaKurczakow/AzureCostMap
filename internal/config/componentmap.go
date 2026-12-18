package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/spf13/viper"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// DefaultComponentMapPath is where LoadComponentMap looks, relative to the working
// directory, when classification.component_map_path is not set.
const DefaultComponentMapPath = "config/component-map.yaml"

// componentMapFile mirrors the on-disk component-map.yaml shape:
// the tag key carrying each of the three INDEPENDENT classification dimensions
// (solution, component, environment), all read verbatim, plus component_by_type — the
// ONLY structural fallback (lowercased ARM resource type → component) for resources
// that cannot carry a component tag. There is no allowed-set to parse; vocabulary is
// enforced externally by Azure Policy, not by this tool.
type componentMapFile struct {
	SolutionTagKey  string            `mapstructure:"solution_tag_key"`
	ComponentTagKey string            `mapstructure:"component_tag_key"`
	EnvTagKey       string            `mapstructure:"env_tag_key"`
	ComponentByType map[string]string `mapstructure:"component_by_type"`
}

// LoadComponentMap reads the component map into a model.ComponentMap. The source is,
// in order: path when set (a missing file is an error, never a silent fallback);
// else DefaultComponentMapPath in the working directory when it exists; else
// embedded, the copy built into the binary. It requires the three tag keys
// (solution/component/environment) to be present and lowercases the
// component_by_type keys (the ARM-type fallback for component). component_by_type is
// OPTIONAL — an absent or empty map is valid (every untagged resource then resolves
// to 'unassigned').
func LoadComponentMap(path string, embedded []byte) (model.ComponentMap, error) {
	// component_by_type keys are dotted ARM types (e.g. microsoft.compute/disks).
	// Viper's default "." key delimiter would split them into nested maps, so use a
	// delimiter that never appears in a tag key or ARM type.
	v := viper.NewWithOptions(viper.KeyDelimiter("\x00"))
	v.SetConfigType("yaml")

	if path == "" {
		switch _, err := os.Stat(DefaultComponentMapPath); {
		case err == nil:
			path = DefaultComponentMapPath
		case !errors.Is(err, fs.ErrNotExist):
			return model.ComponentMap{}, fmt.Errorf("checking component map %s: %w", DefaultComponentMapPath, err)
		}
	}
	if path == "" {
		path = "(embedded default)" // names the source in the errors below
		if err := v.ReadConfig(bytes.NewReader(embedded)); err != nil {
			return model.ComponentMap{}, fmt.Errorf("reading embedded component map: %w", err)
		}
	} else {
		v.SetConfigFile(path)
		if err := v.ReadInConfig(); err != nil {
			return model.ComponentMap{}, fmt.Errorf("reading component map %s: %w", path, err)
		}
	}

	var file componentMapFile
	if err := v.Unmarshal(&file); err != nil {
		return model.ComponentMap{}, fmt.Errorf("unmarshaling component map %s: %w", path, err)
	}

	if file.SolutionTagKey == "" {
		return model.ComponentMap{}, fmt.Errorf("component map %s: solution_tag_key is required", path)
	}
	if file.ComponentTagKey == "" {
		return model.ComponentMap{}, fmt.Errorf("component map %s: component_tag_key is required", path)
	}
	if file.EnvTagKey == "" {
		return model.ComponentMap{}, fmt.Errorf("component map %s: env_tag_key is required", path)
	}

	componentByType := make(map[string]string, len(file.ComponentByType))
	for armType, component := range file.ComponentByType {
		componentByType[strings.ToLower(armType)] = component
	}

	return model.ComponentMap{
		SolutionTagKey:  file.SolutionTagKey,
		ComponentTagKey: file.ComponentTagKey,
		EnvTagKey:       file.EnvTagKey,
		ComponentByType: componentByType,
	}, nil
}
