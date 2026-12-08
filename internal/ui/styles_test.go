package ui

import (
	"image/color"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGetModelColour(t *testing.T) {
	tests := []struct {
		name  string
		model string
		want  color.Color
	}{
		{name: "fable", model: "Fable", want: ColorFable},
		{name: "mythos", model: "Mythos", want: ColorMythos},
		{name: "opus", model: "claude-opus-4-20250514", want: ColorOpus},
		{name: "sonnet", model: "claude-sonnet-4", want: ColorSonnet},
		{name: "haiku", model: "Haiku 4.5", want: ColorHaiku},
		{name: "case insensitive", model: "FABLE", want: ColorFable},
		{name: "unknown model falls back", model: "Nimbus", want: ColorModelUnknown},
		{name: "empty falls back", model: "", want: ColorModelUnknown},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, GetModelColour(tt.model))
		})
	}
}

// Fable must not collide with Opus's mellow pink, or the two weekly bars
// become indistinguishable.
func TestModelColoursAreDistinct(t *testing.T) {
	colours := map[string]color.Color{
		"sonnet":  ColorSonnet,
		"opus":    ColorOpus,
		"haiku":   ColorHaiku,
		"fable":   ColorFable,
		"mythos":  ColorMythos,
		"unknown": ColorModelUnknown,
	}

	seen := make(map[color.Color]string, len(colours))
	for model, colour := range colours {
		if other, dup := seen[colour]; dup {
			t.Errorf("models %q and %q share colour %s", model, other, colour)
		}
		seen[colour] = model
	}
}
