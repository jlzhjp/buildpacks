package internal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildpacks/libcnb/v2"
	"github.com/jlzhjp/buildpacks/internal/pkgmanager"
)

const (
	pnpmDependency = "pnpm"
	nodeDependency = "node"
)

func envGetter(env map[string]string) func(string) string {
	return func(key string) string {
		if v, ok := env[key]; ok {
			return v
		}
		return os.Getenv(key)
	}
}

type detectRequirement struct {
	detected      bool
	conflict      bool
	version       string
	versionSource string
}

func resolveDetectRequirement(appDir string, getenv func(string) string) (detectRequirement, error) {
	pm, err := pkgmanager.Resolve(appDir, pnpmDependency)
	if err != nil {
		return detectRequirement{}, err
	}

	if raw := strings.TrimSpace(getenv("BP_PNPM_VERSION")); raw != "" {
		spec, valErr := ValidateVersionSpec(raw, true)
		if valErr != nil {
			return detectRequirement{}, valErr
		}
		return detectRequirement{
			detected:      true,
			version:       spec,
			versionSource: "BP_PNPM_VERSION",
		}, nil
	}

	if pm.Found {
		if pm.Version == "" {
			return detectRequirement{detected: true}, nil
		}
		spec, valErr := ValidateVersionSpec(pm.Version, pm.Source == pkgmanager.SourceDevEngines)
		if valErr != nil {
			return detectRequirement{}, valErr
		}
		return detectRequirement{
			detected:      true,
			version:       spec,
			versionSource: pm.Source,
		}, nil
	}

	if pm.OtherManager != "" {
		return detectRequirement{conflict: true}, nil
	}

	if _, statErr := os.Stat(filepath.Join(appDir, "pnpm-lock.yaml")); statErr == nil {
		return detectRequirement{detected: true}, nil
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return detectRequirement{}, fmt.Errorf("stat pnpm-lock.yaml: %w", statErr)
	}

	return detectRequirement{}, nil
}

// Detect provides pnpm and emits a pnpm build requirement when pnpm markers or configuration are present.
func Detect(context libcnb.DetectContext) (libcnb.DetectResult, error) {
	getenv := envGetter(context.Platform.Environment)
	req, err := resolveDetectRequirement(context.ApplicationPath, getenv)
	if err != nil {
		return libcnb.DetectResult{}, err
	}
	if req.conflict {
		return libcnb.DetectResult{Pass: false}, nil
	}

	requires := []libcnb.BuildPlanRequire{
		{
			Name:     nodeDependency,
			Metadata: map[string]any{"build": true},
		},
	}

	if req.detected {
		meta := map[string]any{"build": true}
		if req.version != "" {
			meta["version"] = req.version
			meta["version-source"] = req.versionSource
		}
		requires = append(requires, libcnb.BuildPlanRequire{
			Name:     pnpmDependency,
			Metadata: meta,
		})
	}

	return libcnb.DetectResult{
		Pass: true,
		Plans: []libcnb.BuildPlan{
			{
				Provides: []libcnb.BuildPlanProvide{{Name: pnpmDependency}},
				Requires: requires,
			},
		},
	}, nil
}
