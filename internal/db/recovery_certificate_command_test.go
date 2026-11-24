package db

import (
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func certificateBrowserCommand(raw string) recovery.CertificateCommandRequestV2 {
	return recovery.CertificateCommandRequestV2{Version: 2, ActorID: uuid.NewString(), Channel: recovery.CertificateFamily, OperationID: uuid.NewString(), BatchID: uuid.NewString(), FamilyID: uuid.NewString(), Kind: "correct_name", ChannelGeneration: 1, RequestSHA256: recovery.DigestBytes([]byte(raw)), RequestBody: raw}
}

func TestCertificateCommandSeparatesRawAndTypedDigests(t *testing.T) {
	first := certificateBrowserCommand(`{"expected_revision":1,"reason":"Retained correction","source_ref":"review-1","name":"Asha"}`)
	second := first
	second.RequestBody = " { \"name\":\"Asha\", \"source_ref\":\"review-1\", \"reason\":\"Retained \\u0063orrection\", \"expected_revision\":1 } "
	second.RequestSHA256 = recovery.DigestBytes([]byte(second.RequestBody))
	change, err := decodeCertificateCommandChange(first)
	if err != nil {
		t.Fatal(err)
	}
	other, err := decodeCertificateCommandChange(second)
	if err != nil || change != other || first.RequestSHA256 == second.RequestSHA256 {
		t.Fatal("raw and typed association", err)
	}
	a, err := certificateCommandBindingFor(first, first.ActorID, change)
	if err != nil {
		t.Fatal(err)
	}
	b, err := certificateCommandBindingFor(second, first.ActorID, change)
	if err != nil || a.EnvelopeSHA256 == b.EnvelopeSHA256 || certificateHash(certificateJSON(change)) == first.RequestSHA256 {
		t.Fatal("distinct digest boundaries", err)
	}
	for _, mutate := range []func(*certificates.Change){
		func(c *certificates.Change) { c.Key = uuid.NewString() },
		func(c *certificates.Change) { c.BatchID = uuid.NewString() },
		func(c *certificates.Change) { c.FamilyID = uuid.NewString() },
		func(c *certificates.Change) { c.Kind = "reissue"; c.Name = "" },
		func(c *certificates.Change) { c.ExpectedRevision++ },
	} {
		changed := change
		mutate(&changed)
		if got, err := certificateCommandBindingFor(first, first.ActorID, changed); err == nil || got != (recovery.ArrivalCommandBinding{}) {
			t.Fatal("substituted typed change accepted", err)
		}
	}
	if got, err := certificateCommandBindingFor(first, uuid.NewString(), change); err == nil || got != (recovery.ArrivalCommandBinding{}) {
		t.Fatal("foreign actor accepted", err)
	}
	if _, err := certificateCommandBindingFor(first, first.ActorID, change); err != nil {
		t.Fatal("restored association", err)
	}
}

func TestCertificateCommandStrictOriginalBody(t *testing.T) {
	good := `{"expected_revision":1,"reason":"Retained correction","source_ref":"review-1","name":"Asha"}`
	for _, raw := range []string{
		strings.Replace(good, `"expected_revision":1`, `"expected_revision":1,"expected_revision":1`, 1),
		strings.Replace(good, `"reason":`, `"extra":true,"reason":`, 1),
		strings.Replace(good, `"expected_revision":1`, `"expected_revision":null`, 1),
		strings.Replace(good, `"expected_revision":1,`, ``, 1),
		strings.Replace(good, `"expected_revision":1`, `"expected_revision":1.0`, 1),
		strings.Replace(good, `"expected_revision":1`, `"expected_revision":9007199254740992`, 1),
		`[]`, `null`, good + ` {}`, `{"request":` + good + `}`,
	} {
		if got, err := decodeCertificateCommandChange(certificateBrowserCommand(raw)); err == nil || got != (certificates.Change{}) {
			t.Fatal("invalid original body accepted", raw, err)
		}
		if _, err := decodeCertificateCommandChange(certificateBrowserCommand(good)); err != nil {
			t.Fatal("restored body", err)
		}
	}
	finalize := certificateBrowserCommand(`{"expected_revision":0,"curriculum_sha256":"` + strings.Repeat("a", 64) + `","completion_date":"2026-11-23"}`)
	finalize.Channel, finalize.Kind, finalize.FamilyID = recovery.CertificateFinalize, "finalize", ""
	if c, err := decodeCertificateCommandChange(finalize); err != nil || c.Kind != "finalize" || c.ExpectedRevision != 0 {
		t.Fatal("finalization original", err)
	}
	for _, kind := range []string{"revoke", "reissue"} {
		v := certificateBrowserCommand(`{"expected_revision":1,"reason":"Reviewed change","source_ref":"review-1"}`)
		v.Kind = kind
		if c, err := decodeCertificateCommandChange(v); err != nil || c.Kind != kind {
			t.Fatal(kind, err)
		}
	}
}
