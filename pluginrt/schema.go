package pluginrt

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// JSONSchema is a minimal settings schema generated from a plugin's struct tags.
type JSONSchema struct {
	Type       string                `json:"type"`
	Properties map[string]SchemaProp `json:"properties"`
	Order      []string              `json:"x-order"`
}

// SchemaProp describes one field in a plugin settings schema.
type SchemaProp struct {
	Type        string   `json:"type"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Min         *float64 `json:"minimum,omitempty"`
	Max         *float64 `json:"maximum,omitempty"`
	Default     any      `json:"default,omitempty"`
	Secret      bool     `json:"x-secret,omitempty"`
}

// BuildSchema reflects a struct value (or pointer to struct) into a JSONSchema
// and extracts its default values map.
func BuildSchema(sample any) (*JSONSchema, map[string]any, error) {
	v := reflect.ValueOf(sample)
	if v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return nil, nil, fmt.Errorf("settings sample pointer is nil")
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil, nil, fmt.Errorf("settings sample must be a struct, got %s", v.Kind())
	}
	t := v.Type()
	s := &JSONSchema{
		Type:       "object",
		Properties: make(map[string]SchemaProp, t.NumField()),
		Order:      make([]string, 0, t.NumField()),
	}
	defaults := make(map[string]any, t.NumField())

	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name := jsonFieldName(f)
		if name == "-" {
			continue
		}
		title := strings.TrimSpace(f.Tag.Get("title"))
		if title == "" {
			return nil, nil, fmt.Errorf("field %s missing required title tag", f.Name)
		}
		prop, defVal, err := buildProp(f, v.Field(i))
		if err != nil {
			return nil, nil, fmt.Errorf("field %s: %w", f.Name, err)
		}
		prop.Title = title
		prop.Description = f.Tag.Get("description")
		prop.Secret = f.Tag.Get("secret") == "true"
		prop.Default = defVal
		s.Properties[name] = prop
		s.Order = append(s.Order, name)
		defaults[name] = defVal
	}
	return s, defaults, nil
}

func jsonFieldName(f reflect.StructField) string {
	tag := f.Tag.Get("json")
	if tag == "" {
		return strings.ToLower(f.Name)
	}
	name, _, _ := strings.Cut(tag, ",")
	if name == "" {
		return strings.ToLower(f.Name)
	}
	return name
}

func buildProp(f reflect.StructField, fv reflect.Value) (SchemaProp, any, error) {
	var prop SchemaProp
	var defVal any
	switch f.Type.Kind() {
	case reflect.Bool:
		prop.Type = "boolean"
		defVal = fv.Bool()
	case reflect.Int, reflect.Int32, reflect.Int64:
		prop.Type = "integer"
		defVal = fv.Int()
	case reflect.Float64:
		prop.Type = "number"
		defVal = fv.Float()
	case reflect.String:
		prop.Type = "string"
		defVal = fv.String()
	default:
		return SchemaProp{}, nil, fmt.Errorf("unsupported settings field type %s", f.Type.Kind())
	}

	if rawEnum := f.Tag.Get("enum"); rawEnum != "" {
		for _, item := range strings.Split(rawEnum, ",") {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				prop.Enum = append(prop.Enum, trimmed)
			}
		}
	}
	if rawMin := f.Tag.Get("min"); rawMin != "" {
		n, err := strconv.ParseFloat(rawMin, 64)
		if err != nil {
			return SchemaProp{}, nil, fmt.Errorf("invalid min tag %q: %w", rawMin, err)
		}
		prop.Min = &n
	}
	if rawMax := f.Tag.Get("max"); rawMax != "" {
		n, err := strconv.ParseFloat(rawMax, 64)
		if err != nil {
			return SchemaProp{}, nil, fmt.Errorf("invalid max tag %q: %w", rawMax, err)
		}
		prop.Max = &n
	}
	return prop, defVal, nil
}

// Validate checks cfg against s, returning ErrInvalidConfig wrapped with the first violation.
func (s *JSONSchema) Validate(cfg map[string]any) error {
	if s == nil {
		return nil
	}
	for k := range cfg {
		if _, ok := s.Properties[k]; !ok {
			return fmt.Errorf("%w: unknown setting %q", ErrInvalidConfig, k)
		}
	}
	for name, prop := range s.Properties {
		val, exists := cfg[name]
		if !exists {
			continue
		}
		if err := validateValue(name, prop, val); err != nil {
			return err
		}
	}
	return nil
}

func validateValue(name string, prop SchemaProp, val any) error {
	switch prop.Type {
	case "boolean":
		if _, ok := val.(bool); !ok {
			return fmt.Errorf("%w: %q must be boolean", ErrInvalidConfig, name)
		}
	case "string":
		str, ok := val.(string)
		if !ok {
			return fmt.Errorf("%w: %q must be string", ErrInvalidConfig, name)
		}
		if len(prop.Enum) > 0 && !containsString(prop.Enum, str) {
			return fmt.Errorf("%w: %q must be one of %v", ErrInvalidConfig, name, prop.Enum)
		}
	case "integer":
		n, ok := toFloat(val)
		if !ok || math.Trunc(n) != n {
			return fmt.Errorf("%w: %q must be integer", ErrInvalidConfig, name)
		}
		return checkBounds(name, prop, n)
	case "number":
		n, ok := toFloat(val)
		if !ok {
			return fmt.Errorf("%w: %q must be number", ErrInvalidConfig, name)
		}
		return checkBounds(name, prop, n)
	}
	return nil
}

func checkBounds(name string, prop SchemaProp, n float64) error {
	if prop.Min != nil && n < *prop.Min {
		return fmt.Errorf("%w: %q must be >= %v", ErrInvalidConfig, name, *prop.Min)
	}
	if prop.Max != nil && n > *prop.Max {
		return fmt.Errorf("%w: %q must be <= %v", ErrInvalidConfig, name, *prop.Max)
	}
	return nil
}

func toFloat(val any) (float64, bool) {
	switch v := val.(type) {
	case int:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case float32:
		return float64(v), true
	case float64:
		return v, true
	default:
		return 0, false
	}
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func maskConfig(schema *JSONSchema, cfg map[string]any) map[string]any {
	out := cloneMap(cfg)
	if schema == nil {
		return out
	}
	for name, prop := range schema.Properties {
		if !prop.Secret {
			continue
		}
		if v, ok := out[name].(string); ok && v != "" {
			out[name] = RedactedMarker
		}
	}
	return out
}
