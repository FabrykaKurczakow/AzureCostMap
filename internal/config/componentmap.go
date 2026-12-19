package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"

	"github.com/FabrykaKurczakow/AzureCostMap/internal/domain/model"
)

// DefaultComponentMapPath is where LoadComponentMap looks, relative to the working
// directory, when classification.component_map_path is not set.
const DefaultComponentMapPath = "config/component-map.yaml"

// componentMapFile mirrors the on-disk component-map.yaml shape: the environment tag
// key and the ordered hierarchy of tag levels between environment and resource. There
// is no allowed-set to parse; vocabulary is enforced externally (e.g. Azure Policy),
// not by this tool.
type componentMapFile struct {
	EnvTagKey string               `mapstructure:"env_tag_key"`
	Hierarchy []hierarchyLevelFile `mapstructure:"hierarchy"`
}

// hierarchyLevelFile is one element of the hierarchy list.
type hierarchyLevelFile struct {
	Tag                  string            `mapstructure:"tag"`
	ByType               map[string]string `mapstructure:"by_type"`
	InheritFromManagedRG bool              `mapstructure:"inherit_from_managed_rg"`
}

// removedKeys are the keys of the fixed solution/component shape, each with what
// replaces it. A file that still sets one is rejected with both names.
var removedKeys = []struct{ key, replacement string }{
	{"solution_tag_key", "a hierarchy level: hierarchy: [{tag: solution, inherit_from_managed_rg: true}, ...]"},
	{"component_tag_key", "a hierarchy level: hierarchy: [..., {tag: component, by_type: {...}}]"},
	{"component_by_type", "the by_type map of a hierarchy level"},
}

// LoadComponentMap reads the classification config into a model.Classification. The
// source is, in order: path when set (a missing file is an error, never a silent
// fallback); else DefaultComponentMapPath in the working directory when it exists;
// else embedded, the copy built into the binary.
//
// env_tag_key and hierarchy are required; `hierarchy: []` is the explicit 0-level
// tree (environment → resource). Unknown keys, including a typo inside a level, are
// rejected, and so are the removed keys of the old fixed shape. by_type keys are
// lowercased. The result is checked with model.Classification.Validate.
func LoadComponentMap(path string, embedded []byte) (model.Classification, error) {
	// by_type keys are dotted ARM types (e.g. microsoft.compute/disks). Viper's
	// default "." key delimiter would split them into nested maps, so use a delimiter
	// that never appears in a tag key or ARM type.
	v := viper.NewWithOptions(viper.KeyDelimiter("\x00"))
	v.SetConfigType("yaml")

	if path == "" {
		switch _, err := os.Stat(DefaultComponentMapPath); {
		case err == nil:
			path = DefaultComponentMapPath
		case !errors.Is(err, fs.ErrNotExist):
			return model.Classification{}, fmt.Errorf("checking component map %s: %w", DefaultComponentMapPath, err)
		}
	}
	data := embedded
	if path == "" {
		path = "(embedded default)" // names the source in the errors below
	} else {
		var err error
		if data, err = os.ReadFile(path); err != nil { // #nosec G304 -- path is the operator's own component map setting (classification.component_map_path or the default path).
			return model.Classification{}, fmt.Errorf("reading component map %s: %w", path, err)
		}
	}
	if err := v.ReadConfig(bytes.NewReader(data)); err != nil {
		return model.Classification{}, fmt.Errorf("reading component map %s: %w", path, err)
	}

	// Checked before unmarshalling: UnmarshalExact would name the key but not what
	// replaces it.
	for _, rk := range removedKeys {
		if v.IsSet(rk.key) {
			return model.Classification{}, fmt.Errorf("component map %s: %s is no longer supported; use %s", path, rk.key, rk.replacement)
		}
	}
	if !v.IsSet("hierarchy") {
		return model.Classification{}, fmt.Errorf("component map %s: hierarchy is required; use `hierarchy: []` for environment → resource", path)
	}

	var file componentMapFile
	if err := v.UnmarshalExact(&file); err != nil {
		return model.Classification{}, fmt.Errorf("unmarshaling component map %s: %w", path, err)
	}
	if err := checkByTypeKeyCase(data); err != nil {
		return model.Classification{}, fmt.Errorf("component map %s: %w", path, err)
	}

	c := model.Classification{EnvTagKey: file.EnvTagKey, Levels: make([]model.HierarchyLevel, 0, len(file.Hierarchy))}
	for _, l := range file.Hierarchy {
		level := model.HierarchyLevel{Tag: l.Tag, InheritFromManagedRG: l.InheritFromManagedRG}
		if len(l.ByType) > 0 {
			level.ByType = make(map[string]string, len(l.ByType))
			for armType, value := range l.ByType {
				level.ByType[strings.ToLower(armType)] = value
			}
		}
		c.Levels = append(c.Levels, level)
	}
	if err := c.Validate(); err != nil {
		return model.Classification{}, fmt.Errorf("component map %s: %w", path, err)
	}
	return c, nil
}

// checkByTypeKeyCase rejects two by_type keys of one level that differ only in case:
// ARM types are case-insensitive, and viper lowercases map keys while reading, so one
// of the two would silently win. It parses the raw YAML, which keeps the keys as
// written; the shape was already checked by UnmarshalExact.
func checkByTypeKeyCase(data []byte) error {
	var raw struct {
		Hierarchy []struct {
			Tag    string         `yaml:"tag"`
			ByType map[string]any `yaml:"by_type"`
		} `yaml:"hierarchy"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("parsing by_type keys: %w", err)
	}
	for i, l := range raw.Hierarchy {
		seen := make(map[string]string, len(l.ByType))
		for _, armType := range slices.Sorted(maps.Keys(l.ByType)) {
			lower := strings.ToLower(armType)
			if prev, dup := seen[lower]; dup {
				return fmt.Errorf("hierarchy[%d] (tag %q): by_type keys %q and %q are the same ARM type (ARM types are case-insensitive)", i, l.Tag, prev, armType)
			}
			seen[lower] = armType
		}
	}
	return nil
}
