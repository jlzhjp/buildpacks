// Package pkgmanager resolves package manager configuration from package.json.
package pkgmanager

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// SourceDevEngines identifies devEngines.packageManager as the version source.
	SourceDevEngines = "devEngines.packageManager"
	// SourcePackageManager identifies the legacy packageManager field as the version source.
	SourcePackageManager = "packageManager"
	sha512HexLength      = 128
)

// Spec describes the resolved package manager configuration from package.json.
type Spec struct {
	Found        bool
	OtherManager string
	Version      string
	SHA512Hex    string
	Source       string
}

type devEngineEntry struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	OnFail  string `json:"onFail"`
}

func parseDevEngineEntries(raw json.RawMessage) ([]devEngineEntry, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false, nil
	}

	switch trimmed[0] {
	case '{':
		var single devEngineEntry
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return nil, false, fmt.Errorf("parse devEngines.packageManager: %w", err)
		}
		if strings.TrimSpace(single.Name) == "" {
			return nil, false, errors.New("devEngines.packageManager.name must be a non-empty string")
		}
		return []devEngineEntry{single}, true, nil
	case '[':
		var list []devEngineEntry
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, false, fmt.Errorf("parse devEngines.packageManager: %w", err)
		}
		if len(list) == 0 {
			return nil, false, nil
		}
		for i, entry := range list {
			if strings.TrimSpace(entry.Name) == "" {
				return nil, false, fmt.Errorf("devEngines.packageManager[%d].name must be a non-empty string", i)
			}
		}
		return list, true, nil
	default:
		return nil, false, errors.New("devEngines.packageManager must be an object or array")
	}
}

func resolveFromDevEngines(raw json.RawMessage, manager string) (Spec, bool, error) {
	entries, present, err := parseDevEngineEntries(raw)
	if err != nil || !present {
		return Spec{}, false, err
	}

	for _, entry := range entries {
		if strings.TrimSpace(entry.Name) == manager {
			return Spec{
				Found:   true,
				Version: strings.TrimSpace(entry.Version),
				Source:  SourceDevEngines,
			}, true, nil
		}
	}

	return Spec{
		Found:        false,
		OtherManager: strings.TrimSpace(entries[0].Name),
	}, true, nil
}

func parseSHA512Meta(raw, buildMeta string) (string, error) {
	hexPart, ok := strings.CutPrefix(buildMeta, "sha512.")
	if !ok {
		return "", nil
	}
	if len(hexPart) != sha512HexLength {
		return "", fmt.Errorf("invalid sha512 hash length in packageManager %q", raw)
	}
	if _, decodeErr := hex.DecodeString(hexPart); decodeErr != nil {
		return "", fmt.Errorf("invalid sha512 hash in packageManager %q: %w", raw, decodeErr)
	}
	return strings.ToLower(hexPart), nil
}

func parseLegacyPackageManager(raw, manager string) (Spec, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Spec{}, nil
	}

	name, verPart, hasAt := strings.Cut(trimmed, "@")
	name = strings.TrimSpace(name)
	verPart = strings.TrimSpace(verPart)
	if !hasAt || name == "" || verPart == "" {
		return Spec{}, fmt.Errorf("invalid packageManager %q: expected <name>@<version>", raw)
	}

	if name != manager {
		return Spec{
			Found:        false,
			OtherManager: name,
		}, nil
	}

	ver, buildMeta, hasPlus := strings.Cut(verPart, "+")
	ver = strings.TrimSpace(ver)
	if ver == "" {
		return Spec{}, fmt.Errorf("invalid packageManager %q: missing version", raw)
	}

	var sha512Hex string
	if hasPlus {
		var metaErr error
		sha512Hex, metaErr = parseSHA512Meta(raw, buildMeta)
		if metaErr != nil {
			return Spec{}, metaErr
		}
	}

	return Spec{
		Found:     true,
		Version:   ver,
		SHA512Hex: sha512Hex,
		Source:    SourcePackageManager,
	}, nil
}

// Resolve inspects package.json for devEngines.packageManager and packageManager matching manager.
func Resolve(appDir, manager string) (Spec, error) {
	data, err := os.ReadFile(filepath.Join(appDir, "package.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Spec{}, nil
		}
		return Spec{}, fmt.Errorf("read package.json: %w", err)
	}

	var pkg struct {
		PackageManager string `json:"packageManager"`
		DevEngines     struct {
			PackageManager json.RawMessage `json:"packageManager"`
		} `json:"devEngines"`
	}
	if unmarshalErr := json.Unmarshal(data, &pkg); unmarshalErr != nil {
		return Spec{}, fmt.Errorf("parse package.json: %w", unmarshalErr)
	}

	if spec, handled, devErr := resolveFromDevEngines(pkg.DevEngines.PackageManager, manager); devErr != nil {
		return Spec{}, devErr
	} else if handled {
		return spec, nil
	}

	return parseLegacyPackageManager(pkg.PackageManager, manager)
}
