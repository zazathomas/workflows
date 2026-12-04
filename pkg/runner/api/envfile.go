package api

import (
	"fmt"
	"io"
	"strings"
)

// ParseEnvFile parses a `.env` file, the input format of `argo-runner-broker
// credential import`, into env vars in file order. At most MaxEnvFileBytes
// are read; a larger input is an error.
//
// Each line is blank, a `#` comment, or `KEY=VALUE` with an optional
// `export ` prefix. A value may be single-quoted (taken literally), or
// double-quoted with the escapes ParseEnvValue describes; an unquoted value
// is taken literally. A key that appears more than once is returned each
// time, in order, so the caller decides whether a later entry overrides an
// earlier one.
//
// Errors name the line but never the file: callers wrap them with the path.
func ParseEnvFile(r io.Reader) ([]EnvVar, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxEnvFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading env file: %w", err)
	}
	if len(data) > MaxEnvFileBytes {
		return nil, fmt.Errorf("env file exceeds %d byte limit", MaxEnvFileBytes)
	}
	var entries []EnvVar
	lineNo := 0
	for line := range strings.SplitSeq(string(data), "\n") {
		lineNo++
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if after, ok := strings.CutPrefix(line, "export "); ok {
			line = strings.TrimSpace(after)
		}
		name, rawValue, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE", lineNo)
		}
		name = strings.TrimSpace(name)
		if !ValidEnvVarName(name) {
			return nil, fmt.Errorf("line %d: invalid variable name %q", lineNo, name)
		}
		value, err := ParseEnvValue(strings.TrimSpace(rawValue))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		entries = append(entries, EnvVar{Name: name, Value: value})
	}
	return entries, nil
}

// ValidEnvVarName reports whether name is usable as an environment variable
// name: a letter or underscore, then letters, digits or underscores. It is
// the rule Validate applies to EnvVar.Name.
func ValidEnvVarName(name string) bool {
	return envNamePattern.MatchString(name)
}

// ParseEnvValue interprets the VALUE side of a `KEY=VALUE` line, already
// trimmed of surrounding whitespace. Single quotes delimit a literal value
// with no escapes. Inside double quotes, `\n`, `\r`, `\t`, `\"` and `\\` are
// escapes and any other backslash sequence is kept as written. An unquoted
// value is literal, and an empty one is the empty string.
func ParseEnvValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if strings.HasPrefix(raw, "'") {
		if len(raw) < 2 || !strings.HasSuffix(raw, "'") {
			return "", fmt.Errorf("unterminated single-quoted value")
		}
		return raw[1 : len(raw)-1], nil
	}
	if strings.HasPrefix(raw, "\"") {
		if len(raw) < 2 || !strings.HasSuffix(raw, "\"") {
			return "", fmt.Errorf("unterminated double-quoted value")
		}
		inner := raw[1 : len(raw)-1]
		var b strings.Builder
		b.Grow(len(inner))
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' && i+1 < len(inner) {
				i++
				switch inner[i] {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				case '"':
					b.WriteByte('"')
				case '\\':
					b.WriteByte('\\')
				default:
					b.WriteByte('\\')
					b.WriteByte(inner[i])
				}
				continue
			}
			b.WriteByte(inner[i])
		}
		return b.String(), nil
	}
	return raw, nil
}
