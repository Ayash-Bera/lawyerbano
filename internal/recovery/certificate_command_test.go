package recovery

import (
	"strings"
	"testing"
)

func certificateCommandFixture() CertificateCommandRequestV2 {
	body := " {\n\"expected_revision\":1,\"reason\":\"Retained \\u0063orrection\",\"source_ref\":\"review-1\",\"name\":\"Asha\"} "
	return CertificateCommandRequestV2{Version: 2, ActorID: "11111111-1111-4111-8111-111111111111", Channel: CertificateFamily, OperationID: "22222222-2222-4222-8222-222222222222", BatchID: "33333333-3333-4333-8333-333333333333", FamilyID: "44444444-4444-4444-8444-444444444444", Kind: "correct_name", ChannelGeneration: 1, RequestSHA256: DigestBytes([]byte(body)), RequestBody: body}
}

func TestCertificateCommandPreservesOriginalBodyAndTarget(t *testing.T) {
	v := certificateCommandFixture()
	raw, err := Canonical(v, 32<<10)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeCertificateCommandRequestV2(raw)
	if err != nil || got != v || got.RequestBody != v.RequestBody {
		t.Fatal("original body changed", got, err)
	}
	digest, err := v.EnvelopeSHA256()
	if err != nil || digest != DigestBytes(raw) {
		t.Fatal("whole envelope digest", err)
	}
	changed := v
	changed.FamilyID = "55555555-5555-4555-8555-555555555555"
	other, err := changed.EnvelopeSHA256()
	if err != nil || other == digest || changed.RequestSHA256 != v.RequestSHA256 {
		t.Fatal("path target not independently bound", err)
	}
	for _, bad := range []string{strings.Replace(string(raw), `"version":2`, `"version":2,"version":2`, 1), strings.Replace(string(raw), `"version":2`, `"version":2,"extra":true`, 1), string(raw) + " {}", "null"} {
		if value, err := DecodeCertificateCommandRequestV2([]byte(bad)); err == nil || value != (CertificateCommandRequestV2{}) {
			t.Fatal("noncanonical outer accepted", err)
		}
	}
}

func TestCertificateCommandClosedChannelsAndBounds(t *testing.T) {
	base := certificateCommandFixture()
	for _, mutate := range []func(*CertificateCommandRequestV2){
		func(v *CertificateCommandRequestV2) { v.Version = 1 },
		func(v *CertificateCommandRequestV2) { v.Channel = AttendanceManage },
		func(v *CertificateCommandRequestV2) { v.Kind = "evaluate" },
		func(v *CertificateCommandRequestV2) { v.FamilyID = "" },
		func(v *CertificateCommandRequestV2) { v.ChannelGeneration = 0 },
		func(v *CertificateCommandRequestV2) { v.ChannelGeneration = MaxCommandGeneration + 1 },
		func(v *CertificateCommandRequestV2) { v.RequestBody += " " },
		func(v *CertificateCommandRequestV2) { v.BatchID = "" },
	} {
		bad := base
		mutate(&bad)
		if bad.Validate() == nil {
			t.Fatal("unsupported command accepted", bad)
		}
		if base.Validate() != nil {
			t.Fatal("positive changed")
		}
	}
	for _, kind := range []string{"revoke", "reissue", "correct_name"} {
		v := base
		v.Kind = kind
		if v.Validate() != nil {
			t.Fatal(kind)
		}
	}
	v := base
	v.Channel, v.Kind, v.FamilyID = CertificateFinalize, "finalize", ""
	v.RequestBody = strings.Repeat(" ", (16<<10)-2) + "{}"
	v.RequestSHA256 = DigestBytes([]byte(v.RequestBody))
	if _, err := v.EnvelopeSHA256(); err != nil {
		t.Fatal("exact raw boundary", err)
	}
	v.RequestBody += " "
	v.RequestSHA256 = DigestBytes([]byte(v.RequestBody))
	if v.Validate() == nil {
		t.Fatal("one over raw boundary")
	}
}
