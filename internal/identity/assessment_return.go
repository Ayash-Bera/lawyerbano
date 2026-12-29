package identity

import (
	"github.com/google/uuid"
	"strings"
)

func assessmentReturnPath(value string) bool {
	if value == "/assessments/certificates" {
		return true
	}
	id := ""
	if strings.HasPrefix(value, "/assessments/checkout/") {
		id = strings.TrimPrefix(value, "/assessments/checkout/")
	}
	if strings.HasPrefix(value, "/assessments/attempts/") && strings.HasSuffix(value, "/result") {
		id = strings.TrimSuffix(strings.TrimPrefix(value, "/assessments/attempts/"), "/result")
	}
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}
