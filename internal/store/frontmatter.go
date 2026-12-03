package store

import (
	"bytes"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// SplitFrontmatter splits a Markdown file with YAML frontmatter delimited by "---".
// Line endings are normalized to "\n".
func SplitFrontmatter(raw []byte) (frontmatter []byte, body string, hasFM bool, err error) {
	normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")

	if !strings.HasPrefix(normalized, "---\n") {
		return nil, strings.Trim(normalized, "\n"), false, nil
	}

	rest := normalized[len("---\n"):]
	// Handle empty frontmatter "---\n---"
	if strings.HasPrefix(rest, "---\n") {
		after := rest[len("---\n"):]
		return []byte{}, strings.Trim(after, "\n"), true, nil
	}
	if rest == "---" {
		return []byte{}, "", true, nil
	}

	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return nil, "", false, fmt.Errorf("unterminated YAML frontmatter (missing closing '---')")
	}

	fmStr := rest[:idx]
	afterDelim := rest[idx+len("\n---"):]
	if afterDelim != "" && !strings.HasPrefix(afterDelim, "\n") {
		// Check if there are trailing spaces on the closing --- line.
		nl := strings.IndexByte(afterDelim, '\n')
		if nl < 0 {
			if strings.TrimSpace(afterDelim) != "" {
				return nil, "", false, fmt.Errorf("malformed closing frontmatter delimiter")
			}
			afterDelim = ""
		} else {
			if strings.TrimSpace(afterDelim[:nl]) != "" {
				return nil, "", false, fmt.Errorf("malformed closing frontmatter delimiter")
			}
			afterDelim = afterDelim[nl+1:]
		}
	}

	bodyStr := strings.Trim(afterDelim, "\n")
	return []byte(fmStr), bodyStr, true, nil
}

// MarshalFrontmatter renders deterministic YAML frontmatter + Markdown body with \n endings.
func MarshalFrontmatter(header any, body string) ([]byte, error) {
	var yamlBuf bytes.Buffer
	enc := yaml.NewEncoder(&yamlBuf)
	enc.SetIndent(2)
	if err := enc.Encode(header); err != nil {
		_ = enc.Close()
		return nil, fmt.Errorf("marshal frontmatter: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("close yaml encoder: %w", err)
	}

	var out bytes.Buffer
	out.WriteString("---\n")
	fmBytes := bytes.ReplaceAll(yamlBuf.Bytes(), []byte("\r\n"), []byte("\n"))
	out.Write(fmBytes)
	if len(fmBytes) > 0 && fmBytes[len(fmBytes)-1] != '\n' {
		out.WriteByte('\n')
	}
	out.WriteString("---\n")

	normBody := strings.ReplaceAll(body, "\r\n", "\n")
	normBody = strings.ReplaceAll(normBody, "\r", "\n")
	normBody = strings.Trim(normBody, "\n")
	if normBody != "" {
		out.WriteByte('\n')
		out.WriteString(normBody)
		out.WriteByte('\n')
	}

	return out.Bytes(), nil
}
