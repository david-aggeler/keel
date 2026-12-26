package testbridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/david-aggeler/keel/vscode"
)

// ConfigResult reports whether config init or upgrade changed the workspace
// file.
// DHF-REQ: keel/requirement-168
type ConfigResult struct {
	// Path is the path to the workspace config file that InitConfig or
	// UpgradeConfig inspected or wrote. It is empty when the operation returns
	// an error.
	Path string
	// Changed reports whether InitConfig or UpgradeConfig wrote the config
	// file. False means the file was already present or already matched the
	// current format, so the operation left it unchanged.
	Changed bool
	// FromVersion is the schema version read from the config file before the
	// operation. Zero means one of three cases: InitConfig created a new
	// file; InitConfig read an existing file with version zero; or the
	// operation returned an error. UpgradeConfig never migrates a version-0
	// file: it returns an error, so for UpgradeConfig zero means only the
	// error case.
	FromVersion int
	// ToVersion is the schema version of the config file after the operation.
	// Zero occurs when the operation returns an error or when InitConfig reads
	// an existing file whose version is zero.
	ToVersion int
}

// InitConfig writes template to .vscode/test-bridge.json when absent.
//
// DHF-REQ: keel/requirement-58
func InitConfig(root string, template vscode.TestBridgeConfig) (ConfigResult, error) {
	target := vscode.TestBridgeConfigPath(root)
	if _, err := os.Stat(target); err == nil {
		cfg, readErr := readConfig(target)
		if readErr != nil {
			return ConfigResult{}, readErr
		}
		return ConfigResult{Path: target, FromVersion: cfg.Version, ToVersion: cfg.Version}, nil
	} else if !os.IsNotExist(err) {
		return ConfigResult{}, err
	}
	if err := writeConfig(target, template); err != nil {
		return ConfigResult{}, err
	}
	return ConfigResult{Path: target, Changed: true, FromVersion: 0, ToVersion: template.Version}, nil
}

// UpgradeConfig migrates known older config files to the current version while
// preserving consumer-owned command, args, display name, and env values.
//
// DHF-REQ: keel/requirement-58
func UpgradeConfig(root string, template vscode.TestBridgeConfig) (ConfigResult, error) {
	target := vscode.TestBridgeConfigPath(root)
	before, err := os.ReadFile(target)
	if err != nil {
		return ConfigResult{}, err
	}
	var cfg vscode.TestBridgeConfig
	if err := json.Unmarshal(before, &cfg); err != nil {
		return ConfigResult{}, fmt.Errorf("keel/testbridge: parse test bridge config: %w", err)
	}
	from := cfg.Version
	if from > vscode.CurrentConfigVersion {
		return ConfigResult{}, fmt.Errorf("keel/testbridge: test bridge config version %d is newer than this binary supports (%d); refusing to write", from, vscode.CurrentConfigVersion)
	}
	for cfg.Version < vscode.CurrentConfigVersion {
		next, err := vscode.MigrateTestBridgeConfig(cfg, template)
		if err != nil {
			return ConfigResult{}, err
		}
		cfg = next
	}
	after, err := marshalConfig(cfg)
	if err != nil {
		return ConfigResult{}, err
	}
	if bytes.Equal(before, after) {
		return ConfigResult{Path: target, FromVersion: from, ToVersion: cfg.Version}, nil
	}
	if err := os.WriteFile(target, after, 0o644); err != nil {
		return ConfigResult{}, err
	}
	return ConfigResult{Path: target, Changed: true, FromVersion: from, ToVersion: cfg.Version}, nil
}

func readConfig(path string) (vscode.TestBridgeConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return vscode.TestBridgeConfig{}, err
	}
	var cfg vscode.TestBridgeConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return vscode.TestBridgeConfig{}, fmt.Errorf("keel/testbridge: parse test bridge config: %w", err)
	}
	return cfg, nil
}

func writeConfig(path string, cfg vscode.TestBridgeConfig) error {
	if err := ValidateDocument(cfg); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	body, err := marshalConfig(cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(path, body, 0o644)
}

func marshalConfig(cfg vscode.TestBridgeConfig) ([]byte, error) {
	body, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}
