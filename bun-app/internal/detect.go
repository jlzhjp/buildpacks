package internal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildpacks/libcnb/v2"
)

func envGetter(env map[string]string) func(string) string {
	return func(key string) string {
		if v, ok := env[key]; ok {
			return v
		}
		return os.Getenv(key)
	}
}

func hasLockfile(appDir string) bool {
	for _, name := range []string{"bun.lock", "bun.lockb"} {
		if _, err := os.Stat(filepath.Join(appDir, name)); err == nil {
			return true
		}
	}
	return false
}

// Detect requires package.json, a Bun lockfile, and either BP_BUN_FILTER or root scripts["buildpack:main"].
func Detect(context libcnb.DetectContext) (libcnb.DetectResult, error) {
	pkgPath := filepath.Join(context.ApplicationPath, "package.json")
	if _, statErr := os.Stat(pkgPath); errors.Is(statErr, os.ErrNotExist) || !hasLockfile(context.ApplicationPath) {
		return libcnb.DetectResult{Pass: false}, nil
	}

	getenv := envGetter(context.Platform.Environment)
	if strings.TrimSpace(getenv("BP_BUN_FILTER")) == "" {
		pkgData, err := os.ReadFile(pkgPath)
		if err != nil {
			return libcnb.DetectResult{}, fmt.Errorf("read package.json: %w", err)
		}
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if unmarshalErr := json.Unmarshal(pkgData, &pkg); unmarshalErr != nil {
			return libcnb.DetectResult{}, fmt.Errorf("parse package.json: %w", unmarshalErr)
		}
		if strings.TrimSpace(pkg.Scripts["buildpack:main"]) == "" {
			return libcnb.DetectResult{Pass: false}, nil
		}
	}

	return libcnb.DetectResult{
		Pass: true,
		Plans: []libcnb.BuildPlan{
			{
				Requires: []libcnb.BuildPlanRequire{
					{
						Name: "bun",
						Metadata: map[string]any{
							"build":  true,
							"launch": true,
						},
					},
				},
			},
		},
	}, nil
}
