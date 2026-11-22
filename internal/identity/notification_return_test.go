package identity

import "testing"

func TestNotificationReturnPaths(t *testing.T) {
	for _, value := range []string{"/notifications", "/notifications/preferences"} {
		if !allowedReturnPath(value) {
			t.Errorf("exact notification path refused: %q", value)
		}
	}
	for _, value := range []string{"/notifications/", "/notifications/other", "/notifications/preferences/other", "/notifications/preferences/", "/notifications?next=/staff", "/notifications/preferences?x=1", "/notifications#fragment", "/%6eotifications", "/notifications/%70references", "//notifications", "/notifications/../staff", "/notifications\\preferences", "https://example.test/notifications"} {
		if allowedReturnPath(value) {
			t.Errorf("nonexact notification path accepted: %q", value)
		}
	}
}
