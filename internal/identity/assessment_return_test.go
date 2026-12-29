package identity

import (
	"net/url"
	"strings"
	"testing"
)

func TestAssessmentReturnPaths(t *testing.T) {
	id := "12345678-abcd-4123-8123-123456789abc"
	for _, p := range []string{"/assessments/" + id, "/assessments/attempts/" + id, "/assessments/attempts/" + id + "/result", "/assessments/checkout/" + id, "/assessments/certificates"} {
		if !allowedReturnPath(p) || !allowedReturnPath(ProfileContinuation(p)) {
			t.Fatal("safe continuation", p)
		}
		for _, bad := range []string{p + "?token=x", p + "#x", p + "/../staff", "https://external.test" + p, "/" + p, url.QueryEscape(p), p + "/", strings.ReplaceAll(p, id, strings.ToUpper(id))} {
			if bad != p && allowedReturnPath(bad) {
				t.Fatal("unsafe continuation", bad)
			}
		}
	}
	for _, p := range []string{"/assessments/attempts/00000000-0000-0000-0000-000000000000/result", "/assessments/00000000-0000-0000-0000-000000000000", "/assessments/attempts/00000000-0000-0000-0000-000000000000", "/assessments/checkout/" + id + "/result", "/assessments/" + id + "/result", "/assessments/attempts/" + id + "/answers"} {
		if allowedReturnPath(p) {
			t.Fatal(p)
		}
	}
}
