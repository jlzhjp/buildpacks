package internal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/buildpacks/libcnb/v2"
)

const buildpackMainScript = "buildpack:main"

var (
	processTypePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	bunScriptPattern   = regexp.MustCompile(`^bun [a-zA-Z0-9_./-]+$`)
)

type packageJSON struct {
	Name       string          `json:"name"`
	Scripts    map[string]any  `json:"scripts"`
	Workspaces json.RawMessage `json:"workspaces"`
	Buildpack  struct {
		Include json.RawMessage `json:"include"`
	} `json:"buildpack"`
}

type workspaceMatcher struct {
	negated bool
	re      *regexp.Regexp
}

type workspaceCandidate struct {
	dir  string
	rel  string
	name string
}

func parseWorkspaces(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var obj struct {
		Packages []string `json:"packages"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("parse workspaces: %w", err)
	}
	return obj.Packages, nil
}

func compileWorkspaceGlob(pattern string) (*regexp.Regexp, error) {
	cleaned := strings.Trim(strings.TrimPrefix(filepath.ToSlash(pattern), "./"), "/")
	if cleaned == "" {
		return nil, fmt.Errorf("empty workspace pattern %q", pattern)
	}
	parts := strings.Split(cleaned, "/")
	var b strings.Builder
	b.WriteByte('^')
	for i, part := range parts {
		if part == "**" {
			switch {
			case i == 0 && len(parts) == 1:
				b.WriteString(".+")
			case i == len(parts)-1:
				b.WriteString("/.+")
			case i == 0:
				b.WriteString("(?:.+/)?")
			default:
				b.WriteString("/(?:.+/)?")
			}
			continue
		}
		if i > 0 && parts[i-1] != "**" {
			b.WriteByte('/')
		}
		for _, r := range part {
			switch r {
			case '*':
				b.WriteString("[^/]*")
			case '?':
				b.WriteString("[^/]")
			default:
				b.WriteString(regexp.QuoteMeta(string(r)))
			}
		}
	}
	b.WriteByte('$')
	return regexp.Compile(b.String())
}

func compileWorkspaceMatchers(patterns []string) ([]workspaceMatcher, error) {
	matchers := make([]workspaceMatcher, 0, len(patterns))
	for _, pat := range patterns {
		negated := strings.HasPrefix(pat, "!")
		if negated {
			pat = strings.TrimPrefix(pat, "!")
		}
		re, err := compileWorkspaceGlob(pat)
		if err != nil {
			return nil, err
		}
		matchers = append(matchers, workspaceMatcher{negated: negated, re: re})
	}
	return matchers, nil
}

func matchesWorkspace(relSlash string, matchers []workspaceMatcher) bool {
	included := false
	for _, m := range matchers {
		if m.re.MatchString(relSlash) {
			included = !m.negated
		}
	}
	return included
}

func findWorkspaceCandidates(appDir string, matchers []workspaceMatcher) ([]workspaceCandidate, error) {
	var candidates []workspaceCandidate
	err := filepath.WalkDir(appDir, func(current string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() || current == appDir {
			return nil
		}
		if d.Name() == "node_modules" || d.Name() == ".git" {
			return filepath.SkipDir
		}
		pkgBytes, readErr := os.ReadFile(filepath.Join(current, "package.json"))
		if errors.Is(readErr, os.ErrNotExist) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
		rel, relErr := filepath.Rel(appDir, current)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if !matchesWorkspace(relSlash, matchers) {
			return nil
		}
		var pkg packageJSON
		if unmarshalErr := json.Unmarshal(pkgBytes, &pkg); unmarshalErr != nil {
			return fmt.Errorf("parse %s/package.json: %w", relSlash, unmarshalErr)
		}
		candidates = append(candidates, workspaceCandidate{dir: current, rel: relSlash, name: pkg.Name})
		return nil
	})
	return candidates, err
}

func normalizeFilterPath(filter string) string {
	cleaned := strings.TrimPrefix(filepath.ToSlash(filter), "./")
	return strings.TrimRight(cleaned, "/")
}

// ResolveSelectedPackage resolves the target package directory for BP_BUN_FILTER.
func ResolveSelectedPackage(appDir, filter string) (string, error) {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return appDir, nil
	}

	rootData, err := os.ReadFile(filepath.Join(appDir, "package.json"))
	if err != nil {
		return "", fmt.Errorf("read root package.json: %w", err)
	}
	var rootPkg packageJSON
	if unmarshalErr := json.Unmarshal(rootData, &rootPkg); unmarshalErr != nil {
		return "", fmt.Errorf("parse root package.json: %w", unmarshalErr)
	}
	patterns, err := parseWorkspaces(rootPkg.Workspaces)
	if err != nil {
		return "", err
	}
	if len(patterns) == 0 {
		return "", errors.New("BP_BUN_FILTER requires workspaces in root package.json")
	}

	matchers, err := compileWorkspaceMatchers(patterns)
	if err != nil {
		return "", err
	}
	candidates, err := findWorkspaceCandidates(appDir, matchers)
	if err != nil {
		return "", err
	}

	filterPath := normalizeFilterPath(filter)
	var matched []workspaceCandidate
	for _, c := range candidates {
		if c.name == filter || c.rel == filterPath {
			matched = append(matched, c)
		}
	}
	if len(matched) != 1 {
		return "", fmt.Errorf("BP_BUN_FILTER %q must select exactly one package (matched %d)", filter, len(matched))
	}
	return matched[0].dir, nil
}

func normalizeRelativePath(entry string) (string, error) {
	if entry == "" || filepath.IsAbs(entry) {
		return "", fmt.Errorf("invalid runtime path: %q", entry)
	}
	cleaned := path.Clean(filepath.ToSlash(entry))
	cleaned = strings.TrimRight(cleaned, "/")
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("invalid runtime path: %q", entry)
	}
	return cleaned, nil
}

func assertNoSymlinks(root, relSlash, label string) (fs.FileInfo, error) {
	current := root
	var info fs.FileInfo
	for part := range strings.SplitSeq(relSlash, "/") {
		current = filepath.Join(current, part)
		var err error
		info, err = os.Lstat(current)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s must not traverse a symlink: %s", label, relSlash)
		}
	}
	return info, nil
}

func isIncluded(relSlash string, retained []string) bool {
	for _, item := range retained {
		if relSlash == item || strings.HasPrefix(relSlash, item+"/") {
			return true
		}
	}
	return false
}

func hasIncludedChild(relSlash string, retained []string) bool {
	for _, item := range retained {
		if strings.HasPrefix(item, relSlash+"/") {
			return true
		}
	}
	return false
}

func cleanWorkspace(dir, relPrefix string, retained []string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		child := entry.Name()
		if relPrefix != "" {
			child = relPrefix + "/" + entry.Name()
		}
		if isIncluded(child, retained) {
			continue
		}
		full := filepath.Join(dir, entry.Name())
		if entry.IsDir() && hasIncludedChild(child, retained) {
			if cleanErr := cleanWorkspace(full, child, retained); cleanErr != nil {
				return cleanErr
			}
		} else if rmErr := os.RemoveAll(full); rmErr != nil {
			return rmErr
		}
	}
	return nil
}

func collectBuildpackScripts(scripts map[string]any) ([]string, error) {
	var scriptNames []string
	for name := range scripts {
		if strings.HasPrefix(name, "buildpack:") {
			scriptNames = append(scriptNames, name)
		}
	}
	sort.Slice(scriptNames, func(i, j int) bool {
		if scriptNames[i] == buildpackMainScript {
			return true
		}
		if scriptNames[j] == buildpackMainScript {
			return false
		}
		return scriptNames[i] < scriptNames[j]
	})
	if len(scriptNames) == 0 || scriptNames[0] != buildpackMainScript {
		return nil, fmt.Errorf("missing %s script", buildpackMainScript)
	}
	return scriptNames, nil
}

func validateIncludes(appDir string, raw json.RawMessage) ([]string, error) {
	var includes []string
	if len(raw) == 0 || json.Unmarshal(raw, &includes) != nil || len(includes) == 0 {
		return nil, errors.New("buildpack.include must contain runtime paths")
	}

	retained := make([]string, 0, len(includes))
	for _, entry := range includes {
		rel, err := normalizeRelativePath(entry)
		if err != nil {
			return nil, err
		}
		if _, symErr := assertNoSymlinks(appDir, rel, "runtime path"); symErr != nil {
			return nil, symErr
		}
		retained = append(retained, rel)
	}
	return retained, nil
}

func buildProcesses(
	appDir string,
	scripts map[string]any,
	scriptNames, retained []string,
) ([]libcnb.Process, error) {
	processes := make([]libcnb.Process, 0, len(scriptNames))
	for _, name := range scriptNames {
		procType := strings.TrimPrefix(name, "buildpack:")
		script, ok := scripts[name].(string)
		if !processTypePattern.MatchString(procType) || !ok || !bunScriptPattern.MatchString(script) {
			return nil, fmt.Errorf("invalid direct process: %s=%v", name, scripts[name])
		}
		entry, err := normalizeRelativePath(strings.TrimPrefix(script, "bun "))
		if err != nil {
			return nil, err
		}
		if !isIncluded(entry, retained) {
			return nil, fmt.Errorf("process %s is not included in buildpack.include", name)
		}
		info, err := assertNoSymlinks(appDir, entry, fmt.Sprintf("process %s entrypoint", name))
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("process %s entrypoint is not a file", name)
		}
		processes = append(processes, libcnb.Process{
			Type:    procType,
			Command: []string{"bun", entry},
			Default: procType == "main",
		})
	}
	return processes, nil
}

// PrepareRuntime validates buildpack:* scripts and buildpack.include, prunes non-runtime files, and returns processes.
func PrepareRuntime(appDir, pkgDir string) ([]libcnb.Process, error) {
	pkgBytes, err := os.ReadFile(filepath.Join(pkgDir, "package.json"))
	if err != nil {
		return nil, fmt.Errorf("read selected package.json: %w", err)
	}
	var pkg packageJSON
	if unmarshalErr := json.Unmarshal(pkgBytes, &pkg); unmarshalErr != nil {
		return nil, fmt.Errorf("parse selected package.json: %w", unmarshalErr)
	}

	scriptNames, err := collectBuildpackScripts(pkg.Scripts)
	if err != nil {
		return nil, err
	}
	retained, err := validateIncludes(appDir, pkg.Buildpack.Include)
	if err != nil {
		return nil, err
	}
	processes, err := buildProcesses(appDir, pkg.Scripts, scriptNames, retained)
	if err != nil {
		return nil, err
	}

	if cleanErr := cleanWorkspace(appDir, "", retained); cleanErr != nil {
		return nil, fmt.Errorf("clean workspace: %w", cleanErr)
	}
	return processes, nil
}
