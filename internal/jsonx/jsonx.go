// Package jsonx extracts JSON from free-form model output.
package jsonx

import (
	"encoding/json"
	"errors"
	"strings"
)

// Extract finds the first top-level JSON object or array in s (ignoring
// markdown fences and surrounding prose) and unmarshals it into v.
func Extract(s string, v any) error {
	s = strings.TrimSpace(s)
	start := strings.IndexAny(s, "{[")
	if start < 0 {
		return errors.New("jsonx: no JSON found in model output")
	}
	open := s[start]
	closeCh := byte('}')
	if open == '[' {
		closeCh = ']'
	}
	depth := 0
	inStr := false
	esc := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case open:
			depth++
		case closeCh:
			depth--
			if depth == 0 {
				return json.Unmarshal([]byte(s[start:i+1]), v)
			}
		}
	}
	return errors.New("jsonx: unterminated JSON in model output")
}
