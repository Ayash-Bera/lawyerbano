package leads

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/nyaruka/phonenumbers"
)

var ErrRateLimited = errors.New("callback rate limited")
var ErrCourseUnavailable = errors.New("course unavailable")

type Input struct {
	Name       string `json:"name"`
	Phone      string `json:"phone"`
	Email      string `json:"email,omitempty"`
	Message    string `json:"message,omitempty"`
	CourseSlug string `json:"course_slug,omitempty"`
}
type Receipt struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}
type Repository interface {
	Create(context.Context, Input, string) (Receipt, error)
}

func Validate(in Input) (Input, map[string]string) {
	in.Name = strings.TrimSpace(in.Name)
	in.Phone = strings.TrimSpace(in.Phone)
	in.Email = strings.TrimSpace(in.Email)
	in.Message = strings.TrimSpace(in.Message)
	fields := map[string]string{}
	if n := utf8.RuneCountInString(in.Name); n < 2 || n > 120 || strings.ContainsAny(in.Name, "\r\n\x00") {
		fields["name"] = "Use 2 to 120 characters."
	}
	number, err := phonenumbers.Parse(in.Phone, "IN")
	if err != nil || len(in.Phone) > 40 || !phonenumbers.IsValidNumber(number) || number.GetExtension() != "" {
		fields["phone"] = "Enter a valid phone number including its country code."
	} else {
		in.Phone = phonenumbers.Format(number, phonenumbers.E164)
	}
	if in.Email != "" {
		address, err := mail.ParseAddress(in.Email)
		if err != nil || len(in.Email) > 254 || address.Address != in.Email {
			fields["email"] = "Enter a valid email address."
		}
	}
	if utf8.RuneCountInString(in.Message) > 2000 || strings.ContainsRune(in.Message, 0) {
		fields["message"] = "Use at most 2000 characters."
	}
	if in.CourseSlug != "" && (len(in.CourseSlug) > 120 || !catalog.SlugPattern.MatchString(in.CourseSlug)) {
		fields["course_slug"] = "Select a published course."
	}
	return in, fields
}
