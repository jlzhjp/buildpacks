package internal

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/Masterminds/semver/v3"
)

const (
	defaultRegistryURL       = "https://registry.npmjs.org"
	abbreviatedPackumentType = "application/vnd.npm.install-v1+json"
	maxPnpmMetadataBytes     = 16 << 20
	maxPnpmTarballBytes      = 128 << 20
	maxPnpmExtractBytes      = 256 << 20
	semverParts              = 3
)

type binMap map[string]string

// UnmarshalJSON decodes npm's package.json bin field from either a string or an object map.
func (b *binMap) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*b = nil
		return nil
	}

	var single string
	if err := json.Unmarshal(trimmed, &single); err == nil {
		if pathStr := strings.TrimSpace(single); pathStr != "" {
			*b = binMap{pnpmDependency: pathStr}
		} else {
			*b = nil
		}
		return nil
	}

	var multi map[string]string
	if err := json.Unmarshal(trimmed, &multi); err != nil {
		return fmt.Errorf("parse bin field: %w", err)
	}
	*b = multi
	return nil
}

// PackageRelease describes the resolved pnpm package tarball metadata from the npm registry.
type PackageRelease struct {
	Version    string
	TarballURL string
	Integrity  string
	Bin        map[string]string
}

type registryVersion struct {
	Version string `json:"version"`
	Dist    struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
	} `json:"dist"`
	Bin binMap `json:"bin"`
}

func isASCIIAlphaNumDashDot(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		ch := s[i]
		isDigit := ch >= '0' && ch <= '9'
		isLower := ch >= 'a' && ch <= 'z'
		isUpper := ch >= 'A' && ch <= 'Z'
		if !isDigit && !isLower && !isUpper && ch != '.' && ch != '-' {
			return false
		}
	}
	return true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// IsExactVersion reports whether raw is an exact X.Y.Z(-prerelease) version and returns it without leading v.
func IsExactVersion(raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	v = strings.TrimPrefix(v, "v")
	if v == "" {
		return "", false
	}

	core, pre, hasPre := strings.Cut(v, "-")
	if hasPre && !isASCIIAlphaNumDashDot(pre) {
		return "", false
	}

	parts := strings.Split(core, ".")
	if len(parts) != semverParts {
		return "", false
	}
	for _, part := range parts {
		if !isDigits(part) {
			return "", false
		}
	}
	return v, true
}

// ValidateVersionSpec validates a pnpm version or (when allowRange is true) a SemVer range constraint.
func ValidateVersionSpec(raw string, allowRange bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("pnpm version must not be empty")
	}
	if exact, ok := IsExactVersion(trimmed); ok {
		return exact, nil
	}
	if !allowRange {
		return "", fmt.Errorf("pnpm version %q must be an exact version", raw)
	}
	if _, err := semver.NewConstraint(trimmed); err != nil {
		return "", fmt.Errorf("invalid pnpm version constraint %q: %w", raw, err)
	}
	return trimmed, nil
}

func fetchJSON(ctx context.Context, client *http.Client, endpoint, accept string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("create request %s: %w", endpoint, err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch %s: unexpected status %s", endpoint, resp.Status)
	}

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxPnpmMetadataBytes+1))
	if readErr != nil {
		return fmt.Errorf("read %s: %w", endpoint, readErr)
	}
	if int64(len(data)) > maxPnpmMetadataBytes {
		return fmt.Errorf("metadata from %s exceeds %d bytes", endpoint, maxPnpmMetadataBytes)
	}

	if unmarshalErr := json.Unmarshal(data, out); unmarshalErr != nil {
		return fmt.Errorf("decode %s: %w", endpoint, unmarshalErr)
	}
	return nil
}

func validateReleaseMeta(meta registryVersion, fallbackVersion string) (PackageRelease, error) {
	ver := strings.TrimSpace(meta.Version)
	if ver == "" {
		ver = fallbackVersion
	}
	if meta.Dist.Tarball == "" {
		return PackageRelease{}, fmt.Errorf("pnpm@%s missing dist.tarball", ver)
	}
	if !strings.HasPrefix(meta.Dist.Integrity, "sha512-") {
		return PackageRelease{}, fmt.Errorf("pnpm@%s missing sha512 dist.integrity", ver)
	}
	return PackageRelease{
		Version:    ver,
		TarballURL: meta.Dist.Tarball,
		Integrity:  meta.Dist.Integrity,
		Bin:        meta.Bin,
	}, nil
}

// ResolveRelease queries the npm registry for either an exact pnpm version or the highest match for a SemVer range.
func ResolveRelease(ctx context.Context, client *http.Client, registryURL, versionSpec string) (PackageRelease, error) {
	base := strings.TrimRight(registryURL, "/")
	if exact, ok := IsExactVersion(versionSpec); ok {
		var meta registryVersion
		endpoint := fmt.Sprintf("%s/pnpm/%s", base, url.PathEscape(exact))
		if err := fetchJSON(ctx, client, endpoint, "", &meta); err != nil {
			return PackageRelease{}, err
		}
		return validateReleaseMeta(meta, exact)
	}

	constraint, err := semver.NewConstraint(versionSpec)
	if err != nil {
		return PackageRelease{}, fmt.Errorf("invalid pnpm version constraint %q: %w", versionSpec, err)
	}

	var packument struct {
		Versions map[string]registryVersion `json:"versions"`
	}
	endpoint := base + "/pnpm"
	if fetchErr := fetchJSON(ctx, client, endpoint, abbreviatedPackumentType, &packument); fetchErr != nil {
		return PackageRelease{}, fetchErr
	}

	var bestSemver *semver.Version
	var bestMeta registryVersion
	var bestKey string
	for verStr, meta := range packument.Versions {
		sv, parseErr := semver.StrictNewVersion(verStr)
		if parseErr != nil || !constraint.Check(sv) {
			continue
		}
		if bestSemver == nil || sv.GreaterThan(bestSemver) {
			bestSemver = sv
			bestMeta = meta
			bestKey = verStr
		}
	}

	if bestSemver == nil {
		return PackageRelease{}, fmt.Errorf("no pnpm release matching constraint %q", versionSpec)
	}
	return validateReleaseMeta(bestMeta, bestKey)
}

func downloadVerifiedTarball(
	ctx context.Context,
	client *http.Client,
	release PackageRelease,
	expectedSHA512Hex string,
) (string, error) {
	expectedSRI, ok := strings.CutPrefix(release.Integrity, "sha512-")
	if !ok {
		return "", fmt.Errorf("unsupported integrity format %q", release.Integrity)
	}
	expectedBytes, decodeErr := base64.StdEncoding.DecodeString(expectedSRI)
	if decodeErr != nil {
		return "", fmt.Errorf("invalid sha512 integrity %q: %w", release.Integrity, decodeErr)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, release.TarballURL, nil)
	if err != nil {
		return "", fmt.Errorf("create request %s: %w", release.TarballURL, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", release.TarballURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: unexpected status %s", release.TarballURL, resp.Status)
	}

	tmpFile, err := os.CreateTemp("", "pnpm-*.tgz")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()

	hasher := sha512.New()
	written, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), io.LimitReader(resp.Body, maxPnpmTarballBytes+1))
	closeErr := tmpFile.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("write tarball: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("close tarball: %w", closeErr)
	}
	if written > maxPnpmTarballBytes {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("pnpm tarball exceeds %d bytes", maxPnpmTarballBytes)
	}

	actualBytes := hasher.Sum(nil)
	if subtle.ConstantTimeCompare(actualBytes, expectedBytes) != 1 {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf(
			"integrity mismatch: got sha512-%s, want %s",
			base64.StdEncoding.EncodeToString(actualBytes),
			release.Integrity,
		)
	}

	if expectedSHA512Hex != "" {
		actualHex := hex.EncodeToString(actualBytes)
		if !strings.EqualFold(actualHex, expectedSHA512Hex) {
			_ = os.Remove(tmpPath)
			return "", fmt.Errorf("packageManager sha512 mismatch: got %s, want %s", actualHex, expectedSHA512Hex)
		}
	}

	return tmpPath, nil
}

func sanitizeTarTarget(pkgDir, headerName string) (string, bool, error) {
	normalized := strings.ReplaceAll(headerName, "\\", "/")
	cleanPosix := path.Clean(normalized)
	if cleanPosix == "." || cleanPosix == "package" {
		return "", true, nil
	}
	if strings.HasPrefix(cleanPosix, "/") || cleanPosix == ".." || strings.HasPrefix(cleanPosix, "../") {
		return "", false, fmt.Errorf("invalid archive path %q", headerName)
	}

	rel := strings.TrimPrefix(cleanPosix, "package/")
	if rel == "" || rel == "." {
		return "", true, nil
	}
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false, fmt.Errorf("archive path escapes package dir: %q", headerName)
	}

	target := filepath.Join(pkgDir, filepath.FromSlash(rel))
	relCheck, relErr := filepath.Rel(pkgDir, target)
	if relErr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", false, fmt.Errorf("archive target escapes package dir: %q", headerName)
	}
	return target, false, nil
}

func extractTarRegularFile(tr *tar.Reader, target string, size, remaining int64) (int64, error) {
	if size < 0 || size > remaining {
		return 0, fmt.Errorf("extracted pnpm package exceeds %d bytes", maxPnpmExtractBytes)
	}
	if mkdirErr := os.MkdirAll(filepath.Dir(target), 0o750); mkdirErr != nil {
		return 0, fmt.Errorf("create parent dir for %s: %w", target, mkdirErr)
	}

	out, createErr := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if createErr != nil {
		return 0, fmt.Errorf("create %s: %w", target, createErr)
	}

	written, copyErr := io.Copy(out, io.LimitReader(tr, remaining+1))
	closeErr := out.Close()
	if copyErr != nil {
		return 0, fmt.Errorf("extract %s: %w", target, copyErr)
	}
	if closeErr != nil {
		return 0, fmt.Errorf("close %s: %w", target, closeErr)
	}
	if written > remaining {
		return 0, fmt.Errorf("extracted pnpm package exceeds %d bytes", maxPnpmExtractBytes)
	}
	return written, nil
}

func extractTarEntry(tr *tar.Reader, hdr *tar.Header, pkgDir string, remaining int64) (int64, error) {
	switch hdr.Typeflag {
	case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
		return 0, nil
	case tar.TypeSymlink, tar.TypeLink:
		return 0, fmt.Errorf("disallowed link entry in pnpm tarball: %q", hdr.Name)
	}

	target, skip, pathErr := sanitizeTarTarget(pkgDir, hdr.Name)
	if pathErr != nil || skip {
		return 0, pathErr
	}

	switch hdr.Typeflag {
	case tar.TypeDir:
		if mkdirErr := os.MkdirAll(target, 0o750); mkdirErr != nil {
			return 0, fmt.Errorf("create dir %s: %w", target, mkdirErr)
		}
		return 0, nil
	case tar.TypeReg:
		return extractTarRegularFile(tr, target, hdr.Size, remaining)
	default:
		return 0, nil
	}
}

func extractTarGz(tgzPath, pkgDir string) error {
	if mkdirErr := os.MkdirAll(pkgDir, 0o750); mkdirErr != nil {
		return fmt.Errorf("create package dir: %w", mkdirErr)
	}

	f, err := os.Open(tgzPath)
	if err != nil {
		return fmt.Errorf("open tarball: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip stream: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var extractedBytes int64
	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			return nil
		}
		if nextErr != nil {
			return fmt.Errorf("read tarball entry: %w", nextErr)
		}
		written, entryErr := extractTarEntry(tr, hdr, pkgDir, maxPnpmExtractBytes-extractedBytes)
		if entryErr != nil {
			return entryErr
		}
		extractedBytes += written
	}
}

func resolveBinEntries(pkgDir string, metadataBin map[string]string) (map[string]string, error) {
	if len(metadataBin) > 0 {
		return metadataBin, nil
	}

	data, err := os.ReadFile(filepath.Join(pkgDir, "package.json"))
	if err != nil {
		return nil, fmt.Errorf("read extracted pnpm package.json: %w", err)
	}
	var pkg struct {
		Bin binMap `json:"bin"`
	}
	if unmarshalErr := json.Unmarshal(data, &pkg); unmarshalErr != nil {
		return nil, fmt.Errorf("parse extracted pnpm package.json: %w", unmarshalErr)
	}
	return pkg.Bin, nil
}

func linkBins(layerPath, pkgDir string, bins map[string]string) error {
	if _, ok := bins[pnpmDependency]; !ok {
		return errors.New("pnpm package missing bin.pnpm entrypoint")
	}

	binDir := filepath.Join(layerPath, "bin")
	if mkdirErr := os.MkdirAll(binDir, 0o750); mkdirErr != nil {
		return fmt.Errorf("create bin dir: %w", mkdirErr)
	}

	for cmdName, rawTarget := range bins {
		if cmdName == "" || cmdName == "." || cmdName == ".." ||
			strings.ContainsAny(cmdName, "/\\") || filepath.Base(cmdName) != cmdName {
			return fmt.Errorf("invalid bin command name %q", cmdName)
		}

		cleanTarget := path.Clean(strings.TrimPrefix(strings.TrimSpace(rawTarget), "./"))
		if cleanTarget == "" || cleanTarget == "." || cleanTarget == ".." ||
			strings.HasPrefix(cleanTarget, "/") || strings.HasPrefix(cleanTarget, "../") {
			return fmt.Errorf("invalid bin target %q for %s", rawTarget, cmdName)
		}

		targetAbs := filepath.Join(pkgDir, filepath.FromSlash(cleanTarget))
		info, statErr := os.Lstat(targetAbs)
		if statErr != nil {
			return fmt.Errorf("stat bin target %s: %w", cleanTarget, statErr)
		}
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("bin target %s is not a regular file", cleanTarget)
		}

		//nolint:gosec // G302: pnpm entrypoint must be executable.
		if chmodErr := os.Chmod(targetAbs, 0o755); chmodErr != nil {
			return fmt.Errorf("chmod bin target %s: %w", cleanTarget, chmodErr)
		}

		linkPath := filepath.Join(binDir, cmdName)
		_ = os.Remove(linkPath)
		symlinkRel := filepath.Join("..", "package", filepath.FromSlash(cleanTarget))
		if symlinkErr := os.Symlink(symlinkRel, linkPath); symlinkErr != nil {
			return fmt.Errorf("symlink %s: %w", cmdName, symlinkErr)
		}
	}
	return nil
}

// DownloadAndExtractPnpm downloads the pnpm tarball, verifies SHA-512, extracts it, and links bin commands.
func DownloadAndExtractPnpm(
	ctx context.Context,
	client *http.Client,
	release PackageRelease,
	expectedSHA512Hex, layerPath string,
) error {
	tmpPath, err := downloadVerifiedTarball(ctx, client, release, expectedSHA512Hex)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)

	pkgDir := filepath.Join(layerPath, "package")
	if extractErr := extractTarGz(tmpPath, pkgDir); extractErr != nil {
		return extractErr
	}

	bins, err := resolveBinEntries(pkgDir, release.Bin)
	if err != nil {
		return err
	}
	return linkBins(layerPath, pkgDir, bins)
}
