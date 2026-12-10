package internal

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jlzhjp/buildpacks/internal/pkgmanager"
)

const (
	defaultDownloadBaseURL = "https://github.com/oven-sh/bun/releases/download"
	minChecksumFields      = 2
	sha256HexLength        = 64
	maxBunArchiveBytes     = 512 << 20
)

var semverPattern = regexp.MustCompile(`^\d+\.\d+\.\d+([+-].+)?$`)

func normalizeVersion(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	v = strings.TrimPrefix(v, "bun-v")
	v = strings.TrimPrefix(v, "v")
	if !semverPattern.MatchString(v) {
		return "", fmt.Errorf("invalid Bun version %q", raw)
	}
	return v, nil
}

func readPackageManagerVersion(appDir string) (string, string, bool, error) {
	spec, err := pkgmanager.Resolve(appDir, bunDependency)
	if err != nil {
		return "", "", false, err
	}
	if !spec.Found || spec.Version == "" {
		return "", "", false, nil
	}
	ver, normErr := normalizeVersion(spec.Version)
	if normErr != nil {
		return "", "", false, normErr
	}
	return ver, spec.Source, true, nil
}

func resolveVersionWithSource(appDir string, getenv func(string) string) (string, string, error) {
	if raw := strings.TrimSpace(getenv("BP_BUN_VERSION")); raw != "" {
		ver, err := normalizeVersion(raw)
		return ver, "BP_BUN_VERSION", err
	}

	data, err := os.ReadFile(filepath.Join(appDir, ".bun-version"))
	if err == nil {
		if raw := strings.TrimSpace(string(data)); raw != "" {
			ver, normErr := normalizeVersion(raw)
			return ver, ".bun-version", normErr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", fmt.Errorf("read .bun-version: %w", err)
	}

	if ver, source, ok, pmErr := readPackageManagerVersion(appDir); pmErr != nil {
		return "", "", pmErr
	} else if ok {
		return ver, source, nil
	}

	return "", "", nil
}

// ResolveVersion picks the Bun version from BP_BUN_VERSION, .bun-version, package.json, or defaultVersion.
func ResolveVersion(appDir string, getenv func(string) string, defaultVersion string) (string, error) {
	ver, _, err := resolveVersionWithSource(appDir, getenv)
	if err != nil {
		return "", err
	}
	if ver != "" {
		return ver, nil
	}

	if strings.TrimSpace(defaultVersion) == "" {
		return "", errors.New("no Bun version configured")
	}
	return normalizeVersion(defaultVersion)
}

// ResolveAsset maps target OS/arch/libc/baseline flags to the official Bun release archive name.
func ResolveAsset(osName, arch string, baseline, musl bool) (string, error) {
	if osName != "linux" {
		return "", fmt.Errorf("unsupported target OS %q", osName)
	}

	var bunArch string
	switch arch {
	case "amd64":
		bunArch = "x64"
	case "arm64":
		bunArch = "aarch64"
	default:
		return "", fmt.Errorf("unsupported target arch %q", arch)
	}

	variant := bunArch
	if musl {
		variant += "-musl"
	}
	if arch == "amd64" && baseline {
		variant += "-baseline"
	}
	return fmt.Sprintf("bun-linux-%s.zip", variant), nil
}

// FetchChecksum retrieves SHASUMS256.txt for the given Bun release and extracts the expected SHA-256 digest.
func FetchChecksum(ctx context.Context, client *http.Client, baseURL, version, asset string) (string, error) {
	url := fmt.Sprintf("%s/bun-v%s/SHASUMS256.txt", strings.TrimRight(baseURL, "/"), version)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("create request %s: %w", url, err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch %s: unexpected status %s", url, resp.Status)
	}

	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < minChecksumFields {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		name = strings.TrimPrefix(name, "./")
		if name == asset {
			digest := strings.ToLower(fields[0])
			if len(digest) != sha256HexLength {
				return "", fmt.Errorf("invalid sha256 digest for %s: %q", asset, fields[0])
			}
			return digest, nil
		}
	}
	if scanErr := scanner.Err(); scanErr != nil {
		return "", fmt.Errorf("read %s: %w", url, scanErr)
	}
	return "", fmt.Errorf("checksum for %s not found in SHASUMS256.txt", asset)
}

func downloadVerifiedArchive(
	ctx context.Context,
	client *http.Client,
	url, expectedSHA256 string,
) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("create request %s: %w", url, err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: unexpected status %s", url, resp.Status)
	}

	tmpFile, err := os.CreateTemp("", "bun-*.zip")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()

	hasher := sha256.New()
	if _, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), resp.Body); copyErr != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("write archive: %w", copyErr)
	}
	if closeErr := tmpFile.Close(); closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("close archive: %w", closeErr)
	}

	actualSHA256 := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actualSHA256, expectedSHA256) {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("checksum mismatch: got %s, want %s", actualSHA256, expectedSHA256)
	}
	return tmpPath, nil
}

func extractBunBinary(zipPath, asset, destBinDir string) error {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open zip %s: %w", asset, err)
	}
	defer reader.Close()

	for _, f := range reader.File {
		if f.FileInfo().IsDir() || path.Base(f.Name) != bunDependency {
			continue
		}

		rc, openErr := f.Open()
		if openErr != nil {
			return fmt.Errorf("open zip entry %s: %w", f.Name, openErr)
		}

		destBin := filepath.Join(destBinDir, bunDependency)
		//nolint:gosec // G302: bun binary must be executable.
		out, createErr := os.OpenFile(destBin, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if createErr != nil {
			_ = rc.Close()
			return fmt.Errorf("create %s: %w", destBin, createErr)
		}

		_, copyErr := io.Copy(out, io.LimitReader(rc, maxBunArchiveBytes))
		closeErr := out.Close()
		_ = rc.Close()
		if copyErr != nil {
			return fmt.Errorf("extract bun: %w", copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close bun: %w", closeErr)
		}
		return nil
	}

	return fmt.Errorf("bun binary not found in %s", asset)
}

// DownloadAndExtractBun downloads the release zip, verifies SHA-256, and installs bun + bunx into destBinDir.
func DownloadAndExtractBun(
	ctx context.Context,
	client *http.Client,
	baseURL, version, asset, expectedSHA256, destBinDir string,
) error {
	url := fmt.Sprintf("%s/bun-v%s/%s", strings.TrimRight(baseURL, "/"), version, asset)
	tmpPath, err := downloadVerifiedArchive(ctx, client, url, expectedSHA256)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)

	if mkdirErr := os.MkdirAll(destBinDir, 0o750); mkdirErr != nil {
		return fmt.Errorf("create bin dir: %w", mkdirErr)
	}

	if extractErr := extractBunBinary(tmpPath, asset, destBinDir); extractErr != nil {
		return extractErr
	}

	bunxPath := filepath.Join(destBinDir, "bunx")
	_ = os.Remove(bunxPath)
	if symlinkErr := os.Symlink(bunDependency, bunxPath); symlinkErr != nil {
		return fmt.Errorf("symlink bunx: %w", symlinkErr)
	}
	return nil
}
