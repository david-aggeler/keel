package vscode

import (
	"embed"
	"fmt"
)

// SchemaFS embeds the discover/desired-state/run schema source of truth.
//
//go:embed schemas/*.json
var SchemaFS embed.FS

// SchemaName is one embedded VS Code protocol schema.
type SchemaName string

const (
	// SchemaDiscovery selects the embedded discovery JSON Schema
	// (schemas/discovery.json).
	SchemaDiscovery SchemaName = "discovery"
	// SchemaDesiredState selects the embedded desired-state JSON Schema
	// (schemas/desired-state.json).
	SchemaDesiredState SchemaName = "desired-state"
	// SchemaRunEvent selects the embedded run-event JSON Schema
	// (schemas/run-event.json).
	SchemaRunEvent SchemaName = "run-event"
	// SchemaRunLock selects the embedded run-lock JSON Schema
	// (schemas/run-lock.json).
	SchemaRunLock SchemaName = "run-lock"
	// SchemaTestBridgeConfig selects the embedded test-bridge configuration
	// JSON Schema (schemas/test-bridge-config.json).
	SchemaTestBridgeConfig SchemaName = "test-bridge-config"
)

// SchemaBytes returns one embedded JSON Schema by logical name.
//
// DHF-REQ: keel/requirement-34
func SchemaBytes(name SchemaName) ([]byte, error) {
	switch name {
	case SchemaDiscovery, SchemaDesiredState, SchemaRunEvent, SchemaRunLock, SchemaTestBridgeConfig:
		return SchemaFS.ReadFile("schemas/" + string(name) + ".json")
	default:
		return nil, fmt.Errorf("keel/vscode: unknown schema %q", name)
	}
}
