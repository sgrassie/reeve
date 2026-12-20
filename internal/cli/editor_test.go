package cli

import (
	"slices"
	"testing"
)

func TestEditorCommandPrefersVisualThenEditorThenVi(t *testing.T) {
	cases := []struct {
		visual, editor string
		want           []string
	}{
		{"code --wait", "nano", []string{"code", "--wait"}},
		{"", "nano", []string{"nano"}},
		{"  ", "", []string{"vi"}},
	}
	for _, c := range cases {
		if got := editorCommand(c.visual, c.editor); !slices.Equal(got, c.want) {
			t.Errorf("editorCommand(%q, %q) = %q, want %q", c.visual, c.editor, got, c.want)
		}
	}
}
