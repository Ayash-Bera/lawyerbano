package workbookinvoice

import (
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/google/uuid"
)

// The fenced outbox persists this request and owns authorization, dispatch and retries.
func EmailRequest(snapshot finance.DocumentSnapshot, accountID, appOrigin string) (announcements.SendRequest, error) {
	if finance.ValidateDocumentSnapshot(snapshot) != nil || !validID(accountID) || !validText(snapshot.Number, 80) {
		return announcements.SendRequest{}, ErrValidation
	}
	nonproduction := false
	for _, note := range snapshot.Notes {
		if note == testNote {
			nonproduction = true
		}
	}
	origin, err := url.Parse(appOrigin)
	if err != nil || origin.Hostname() == "" || origin.User != nil || origin.Opaque != "" ||
		(origin.Path != "" && origin.Path != "/") || origin.RawPath != "" || origin.RawQuery != "" ||
		origin.ForceQuery || origin.Fragment != "" || origin.RawFragment != "" || strings.TrimSpace(appOrigin) != appOrigin {
		return announcements.SendRequest{}, ErrValidation
	}
	loopback := origin.Hostname() == "localhost"
	if ip := net.ParseIP(origin.Hostname()); ip != nil {
		loopback = ip.IsLoopback()
	}
	if origin.Scheme != "https" && !(origin.Scheme == "http" && loopback && nonproduction) {
		return announcements.SendRequest{}, ErrValidation
	}
	issued, err := time.Parse(time.RFC3339Nano, snapshot.IssuedAt)
	if err != nil {
		return announcements.SendRequest{}, ErrValidation
	}
	key := uuid.NewSHA1(uuid.NameSpaceOID, []byte("workbook-invoice-email:v1:"+snapshot.DocumentID+":"+accountID)).String()
	label := "Invoice"
	if snapshot.Kind == "credit_note" {
		label = "Credit note"
	}
	title := label + " " + snapshot.Number + " is available"
	body := label + " " + snapshot.Number + " is available in your account.\nDocument reference: " + snapshot.DocumentID
	if snapshot.OriginalDocument != nil {
		body += "\nOriginal invoice reference: " + snapshot.OriginalDocument.DocumentID
	}
	body += "\nOpen your account to download: " + strings.TrimSuffix(origin.String(), "/") + "/account"
	if nonproduction {
		title = "TEST / NONPRODUCTION: " + title
		body = testNote + "\n" + body
	}
	if !validText(title, 160) || len(body) > 4000 {
		return announcements.SendRequest{}, ErrValidation
	}
	return announcements.SendRequest{
		Channel: "email", AccountID: accountID, IdempotencyKey: key,
		Notice: announcements.Notice{
			Category: "operational", EventID: key, Revision: 1,
			Scope: announcements.Scope{Kind: "platform"}, Title: title, Body: body, CreatedAt: issued,
		},
	}, nil
}
