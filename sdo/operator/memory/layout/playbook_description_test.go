package layout_test

import (
	"testing"

	"sdo.dev/operator/memory/layout"
)

// A playbook describes itself: its front matter description, else its README's first heading, else its first line.
func TestPlaybookDescriptionIsThePlaybooksOwnWords(t *testing.T) {
	for _, tc := range []struct{ name, readme, want string }{
		{"front matter description", "---\nschema_version: 1\ndescription: Copy the CA into the webhook.\n---\n\n# Title\n\nBody.\n", "Copy the CA into the webhook."},
		{"heading", "---\nschema_version: 1\n---\n\n# Restart a stuck worker\n\nBody.\n", "Restart a stuck worker"},
		{"first body line", "---\nschema_version: 1\n---\n\nUse when the queue stops.\nMore.\n", "Use when the queue stops."},
		{"no front matter", "# Plain\n", "Plain"},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := layout.PlaybookDescription([]byte(tc.readme)); got != tc.want {
				t.Fatalf("PlaybookDescription = %q, want %q", got, tc.want)
			}
		})
	}
}
