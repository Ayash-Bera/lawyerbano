package identity

import (
	"strings"

	"github.com/google/uuid"
)

func assessmentReturnPath(value string) bool {
	if value == "/assessments/certificates" {
		return true
	}
	id := ""
	switch {
	case strings.HasPrefix(value, "/assessments/checkout/"):
		id = strings.TrimPrefix(value, "/assessments/checkout/")
	case strings.HasPrefix(value, "/assessments/attempts/"):
		id = strings.TrimSuffix(strings.TrimPrefix(value, "/assessments/attempts/"), "/result")
	case strings.HasPrefix(value, "/assessments/"):
		id = strings.TrimPrefix(value, "/assessments/")
	}
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}
