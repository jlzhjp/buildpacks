package internal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type bunLockfile struct {
	Packages map[string]json.RawMessage `json:"packages"`
}

func skipWhitespaceAndComments(data []byte, idx int) int {
	for idx < len(data) {
		b := data[idx]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			idx++
			continue
		}
		if b == '/' && idx+1 < len(data) {
			if data[idx+1] == '/' {
				idx += 2
				for idx < len(data) && data[idx] != '\n' {
					idx++
				}
				continue
			}
			if data[idx+1] == '*' {
				idx += 2
				for idx+1 < len(data) && (data[idx] != '*' || data[idx+1] != '/') {
					idx++
				}
				if idx+1 < len(data) {
					idx += 2
				} else {
					idx = len(data)
				}
				continue
			}
		}
		break
	}
	return idx
}

// StripJSONC removes line/block comments and trailing commas from JSONC input.
func StripJSONC(data []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(data))

	inString := false
	escaped := false

	for i := 0; i < len(data); i++ {
		b := data[i]
		if inString {
			out.WriteByte(b)
			if escaped {
				escaped = false
				continue
			}
			if b == '\\' {
				escaped = true
				continue
			}
			if b == '"' {
				inString = false
			}
			continue
		}

		if b == '"' {
			inString = true
			out.WriteByte(b)
			continue
		}

		if b == '/' && i+1 < len(data) {
			if data[i+1] == '/' {
				i += 2
				for i < len(data) && data[i] != '\n' {
					i++
				}
				if i < len(data) {
					out.WriteByte('\n')
				}
				continue
			}
			if data[i+1] == '*' {
				i += 2
				for i+1 < len(data) && (data[i] != '*' || data[i+1] != '/') {
					i++
				}
				i++
				continue
			}
		}

		if b == ',' {
			next := skipWhitespaceAndComments(data, i+1)
			if next < len(data) && (data[next] == '}' || data[next] == ']') {
				continue
			}
		}

		out.WriteByte(b)
	}

	return out.Bytes()
}

func extractVersionFromEntry(dep string, raw json.RawMessage) (string, error) {
	var entry []json.RawMessage
	if err := json.Unmarshal(raw, &entry); err != nil || len(entry) == 0 {
		return "", fmt.Errorf("invalid bun.lock entry for %q", dep)
	}
	var spec string
	if err := json.Unmarshal(entry[0], &spec); err != nil {
		return "", fmt.Errorf("invalid bun.lock package spec for %q: %w", dep, err)
	}
	atIdx := strings.LastIndex(spec, "@")
	if atIdx <= 0 || atIdx == len(spec)-1 {
		return "", fmt.Errorf("unable to extract version from %q for %q", spec, dep)
	}
	return spec[atIdx+1:], nil
}

// ResolveLockedVersions reads bun.lock and returns the locked version for each requested dependency.
func ResolveLockedVersions(lockfilePath string, deps []string) (map[string]string, error) {
	rawBytes, err := os.ReadFile(lockfilePath)
	if err != nil {
		return nil, fmt.Errorf("read bun.lock: %w", err)
	}
	cleanBytes := StripJSONC(rawBytes)

	var lock bunLockfile
	if unmarshalErr := json.Unmarshal(cleanBytes, &lock); unmarshalErr != nil {
		return nil, fmt.Errorf("parse bun.lock: %w", unmarshalErr)
	}

	versions := make(map[string]string, len(deps))
	for _, dep := range deps {
		raw, ok := lock.Packages[dep]
		if !ok {
			for k, v := range lock.Packages {
				if strings.HasSuffix(k, "/"+dep) {
					raw = v
					ok = true
					break
				}
			}
		}
		if !ok {
			return nil, fmt.Errorf("package %q not found in bun.lock", dep)
		}
		version, verErr := extractVersionFromEntry(dep, raw)
		if verErr != nil {
			return nil, verErr
		}
		versions[dep] = version
	}
	return versions, nil
}
