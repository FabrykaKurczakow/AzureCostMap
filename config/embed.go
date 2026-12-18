// Package config embeds the default component-map.yaml, so a binary built with go
// build or go install classifies resources without the file on disk. The YAML next
// to this file is the single source; a file at the configured path or at
// config/component-map.yaml in the working directory takes precedence over it.
package config

import _ "embed"

//go:embed component-map.yaml
var componentMap []byte

// ComponentMap returns the embedded default component-map.yaml.
func ComponentMap() []byte {
	return componentMap
}
