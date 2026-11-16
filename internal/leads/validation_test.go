package leads

import "testing"

func TestNormalizeAndValidateCallback(t *testing.T) {
	input, fields := Validate(Input{Name: "  Local Learner  ", Phone: "9476261576", Email: "student@example.com"})
	if len(fields) != 0 || input.Phone != "+919476261576" || input.Name != "Local Learner" {
		t.Fatalf("normalization: %+v %v", input, fields)
	}
	for _, tc := range []struct {
		name  string
		input Input
		field string
	}{
		{"missing name", Input{Phone: "9476261576"}, "name"},
		{"bad phone", Input{Name: "Student", Phone: "123"}, "phone"},
		{"display address", Input{Name: "Student", Phone: "9476261576", Email: "Name <test@example.com>"}, "email"},
		{"bad slug", Input{Name: "Student", Phone: "9476261576", CourseSlug: "../staff"}, "course_slug"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, fields := Validate(tc.input)
			if fields[tc.field] == "" {
				t.Fatalf("expected %s error", tc.field)
			}
		})
	}
}
