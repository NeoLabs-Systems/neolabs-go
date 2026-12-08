package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var trailingComma = regexp.MustCompile(`,\s*([}\]])`)

// parseArgs reads a tool call's arguments, repairing what weaker models often
// get wrong: code fences, trailing commas, an empty string for no arguments.
func parseArgs(raw string) (map[string]any, error) {
	text := strings.TrimSpace(raw)
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(text, "```")
	text = strings.TrimSpace(text)
	if text == "" || text == "null" {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err == nil {
		return orEmpty(out), nil
	}
	fixed := trailingComma.ReplaceAllString(text, "$1")
	if err := json.Unmarshal([]byte(fixed), &out); err == nil {
		return orEmpty(out), nil
	}
	// Some models double-encode: "{\"a\":1}".
	var inner string
	if json.Unmarshal([]byte(text), &inner) == nil {
		if err := json.Unmarshal([]byte(inner), &out); err == nil {
			return orEmpty(out), nil
		}
	}
	return nil, fmt.Errorf("arguments are not a JSON object")
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// conform checks args against an object schema and coerces near misses (a
// number sent as a string, an enum in the wrong case). Unknown properties are
// dropped. The error lists every problem so the model can fix them in one go.
func conform(schema map[string]any, args map[string]any) (map[string]any, error) {
	props, _ := schema["properties"].(map[string]any)
	out := map[string]any{}
	var problems []string
	for name, value := range args {
		prop, ok := props[name].(map[string]any)
		if !ok {
			continue
		}
		fixed, err := coerce(prop, value)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		out[name] = fixed
	}
	for _, name := range requiredOf(schema) {
		if _, ok := out[name]; !ok {
			problems = append(problems, name+": required")
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return out, nil
}

func requiredOf(schema map[string]any) []string {
	switch list := schema["required"].(type) {
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if name, ok := item.(string); ok {
				out = append(out, name)
			}
		}
		return out
	}
	return nil
}

func enumOf(prop map[string]any) []string {
	switch list := prop["enum"].(type) {
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			out = append(out, fmt.Sprint(item))
		}
		return out
	}
	return nil
}

func coerce(prop map[string]any, value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	kind, _ := prop["type"].(string)
	switch kind {
	case "string":
		text, ok := value.(string)
		if !ok {
			text = fmt.Sprint(value)
		}
		if options := enumOf(prop); len(options) > 0 {
			for _, option := range options {
				if strings.EqualFold(option, strings.TrimSpace(text)) {
					return option, nil
				}
			}
			return nil, fmt.Errorf("must be one of %s", strings.Join(options, ", "))
		}
		return text, nil
	case "number", "integer":
		var number float64
		switch v := value.(type) {
		case float64:
			number = v
		case string:
			if strings.TrimSpace(v) == "" || strings.EqualFold(strings.TrimSpace(v), "null") {
				// Weak models send "" or "null" for "no value".
				return nil, nil
			}
			parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				return nil, fmt.Errorf("must be a number")
			}
			number = parsed
		default:
			return nil, fmt.Errorf("must be a number")
		}
		if kind == "integer" && number != float64(int64(number)) {
			return nil, fmt.Errorf("must be a whole number")
		}
		return number, nil
	case "boolean":
		switch v := value.(type) {
		case bool:
			return v, nil
		case string:
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "true", "yes", "on", "1":
				return true, nil
			case "false", "no", "off", "0":
				return false, nil
			}
		}
		return nil, fmt.Errorf("must be true or false")
	case "array":
		list, ok := value.([]any)
		if !ok {
			// A single value where a list was wanted.
			list = []any{value}
		}
		items, _ := prop["items"].(map[string]any)
		if items == nil {
			return list, nil
		}
		out := make([]any, 0, len(list))
		for i, item := range list {
			fixed, err := coerce(items, item)
			if err != nil {
				return nil, fmt.Errorf("item %d %v", i+1, err)
			}
			out = append(out, fixed)
		}
		return out, nil
	case "object":
		obj, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("must be an object")
		}
		if _, has := prop["properties"]; has {
			return conform(prop, obj)
		}
		return obj, nil
	}
	return value, nil
}
