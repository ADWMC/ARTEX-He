package pluginrt

import (
	"errors"
	"slices"
	"testing"
)

type sampleSettings struct {
	Enabled   bool    `json:"enabled" title:"Enabled" description:"Toggle plugin"`
	Mode      string  `json:"mode" title:"Mode" enum:"tag,suppress"`
	Threshold int     `json:"threshold" title:"Threshold" min:"1" max:"100"`
	Ratio     float64 `json:"ratio" title:"Ratio" min:"0" max:"1"`
	APIKey    string  `json:"api_key" title:"API Key" secret:"true"`
}

func TestSchemaBuildValidateAndMask(t *testing.T) {
	schema, defaults, err := BuildSchema(sampleSettings{
		Enabled:   true,
		Mode:      "tag",
		Threshold: 10,
		Ratio:     0.5,
		APIKey:    "sk-live-secret",
	})
	if err != nil {
		t.Fatalf("BuildSchema: %v", err)
	}
	if !slices.Equal(schema.Order, []string{"enabled", "mode", "threshold", "ratio", "api_key"}) {
		t.Fatalf("unexpected x-order: %v", schema.Order)
	}
	if err := schema.Validate(defaults); err != nil {
		t.Fatalf("defaults should validate: %v", err)
	}
	if err := schema.Validate(map[string]any{"mode": "invalid"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for bad enum, got %v", err)
	}
	if err := schema.Validate(map[string]any{"threshold": 200}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for max bound, got %v", err)
	}
	if err := schema.Validate(map[string]any{"unknown": true}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig for unknown key, got %v", err)
	}
	masked := maskConfig(schema, defaults)
	if masked["api_key"] != RedactedMarker {
		t.Fatalf("expected secret masked, got %v", masked["api_key"])
	}
}

func TestSchemaRejectsMissingTitle(t *testing.T) {
	type bad struct {
		Foo string `json:"foo"`
	}
	if _, _, err := BuildSchema(bad{}); err == nil {
		t.Fatal("expected error for missing title tag")
	}
}
