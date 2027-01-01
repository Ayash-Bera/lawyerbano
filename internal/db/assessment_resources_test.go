package db_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func newCommercialFixture(t *testing.T) assessmentFixture {
	t.Helper()
	base, files, receipt, _ := newDownloadFixture(t)
	f := seedAssessmentCheckoutFixture(t, base, 120, true)
	f.api.SetResourceStore(files)
	digest := sha256.Sum256([]byte("The deed is recorded.\n"))
	resources := []assessments.ResourceInclusion{}
	for i, kind := range []string{"legal_bundle", "dictionary", "bare_acts"} {
		resource := assessments.Resource{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION original resource", Kind: kind, ReceiptID: receipt, Filename: "notes.txt", MediaType: "text/plain", Bytes: 22, SHA256: hex.EncodeToString(digest[:]), Nonproduction: true}
		if err := f.api.RegisterResource(f.ctx, f.session, uuid.NewString(), resource); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("student author", err)
		}
		key := uuid.NewString()
		if err := f.api.RegisterResource(f.ctx, f.staff, key, resource); err != nil {
			t.Fatal("register", err)
		}
		if err := f.api.RegisterResource(f.ctx, f.staff, key, resource); err != nil {
			t.Fatal("register replay", err)
		}
		amount := int64(3333)
		if i == 0 {
			amount++
		}
		resources = append(resources, assessments.ResourceInclusion{Resource: resource, AmountPaise: amount})
	}
	f.choice = assessments.Choice{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION resource choice", Kind: "single", Currency: "INR", TotalPaise: 39900, Terms: "Original disposable assets and synthetic allocations", Nonproduction: true, Items: []assessments.Item{{OfferID: f.offers[0].ID, Title: f.offers[0].Title, AmountPaise: 29900}}, Commercial: &assessments.Commercial{Version: 1, Tier: "resources", Resources: resources}}
	if err := f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Choice: &f.choice}); err != nil {
		t.Fatal("commercial draft", err)
	}
	if err := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: f.choice.ID, Published: true, ApprovalRef: "nonproduction synthetic allocation"}); err != nil {
		t.Fatal("commercial publication", err)
	}
	return f
}

func TestAssessmentCommercialResourceAuthority(t *testing.T) {
	f := newCommercialFixture(t)
	order, err := f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	resource := f.choice.Commercial.Resources[0]
	if _, err = f.api.GrantResource(f.ctx, f.session, order.ID, resource.ID, uuid.NewString()); !errors.Is(err, assessments.ErrAccess) {
		t.Fatal("unpaid grant", err)
	}
	order, _ = f.capture(t, order)
	list, err := f.api.Resources(f.ctx, f.session, order.ID)
	if err != nil || len(list) != 3 || list[0].State != "active" {
		t.Fatal("paid resources", list, err)
	}
	foreign := f.actor(t, "student")
	if _, err = f.api.Resources(f.ctx, foreign, order.ID); !errors.Is(err, assessments.ErrNotFound) {
		t.Fatal("foreign resources", err)
	}
	if _, err = f.api.GrantResource(f.ctx, f.session, order.ID, uuid.NewString(), uuid.NewString()); !errors.Is(err, assessments.ErrNotFound) {
		t.Fatal("unowned item", err)
	}
	key := uuid.NewString()
	grant, err := f.api.GrantResource(f.ctx, f.session, order.ID, resource.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.api.GrantResource(f.ctx, f.session, order.ID, resource.ID, key)
	if err != nil || grant != again {
		t.Fatal("grant replay", again, err)
	}
	if _, err = f.api.GrantResource(f.ctx, f.session, order.ID, f.choice.Commercial.Resources[1].ID, key); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("grant rebind", err)
	}
	if _, err = f.api.RedeemResource(f.ctx, foreign, key); !errors.Is(err, assessments.ErrNotFound) {
		t.Fatal("foreign redemption", err)
	}
	var wg sync.WaitGroup
	outcomes := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			source, e := f.api.RedeemResource(f.ctx, f.session, key)
			if e == nil {
				e = f.api.RevalidateResource(f.ctx, f.session, key, source)
			}
			outcomes <- e
		}()
	}
	wg.Wait()
	close(outcomes)
	success, conflict := 0, 0
	for e := range outcomes {
		if e == nil {
			success++
		} else if errors.Is(e, assessments.ErrConflict) {
			conflict++
		} else {
			t.Fatal(e)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal("concurrent oneuse", success, conflict)
	}
	if _, err = f.api.GrantResource(f.ctx, f.session, order.ID, resource.ID, key); !errors.Is(err, assessments.ErrConflict) {
		t.Fatal("consumed retry", err)
	}
	grant, err = f.api.GrantResource(f.ctx, f.session, order.ID, resource.ID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if err = f.api.Revoke(f.ctx, f.staff, order.ID, uuid.NewString(), assessments.Revocation{Reason: "Local refund access test"}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.api.RedeemResource(f.ctx, f.session, grant.ID); !errors.Is(err, assessments.ErrAccess) {
		t.Fatal("revoked redemption", err)
	}
	list, err = f.api.Resources(f.ctx, f.session, order.ID)
	if err != nil || list[0].State != "revoked" {
		t.Fatal("revoked resource state", list, err)
	}
}

func TestAssessmentCommercialResourceSnapshot(t *testing.T) {
	f := newCommercialFixture(t)
	changed := f.choice
	changed.ID = uuid.NewString()
	c := *f.choice.Commercial
	c.Resources = append([]assessments.ResourceInclusion(nil), c.Resources...)
	changed.Commercial = &c
	c.Resources[0].Version++
	if err := f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Choice: &changed}); !errors.Is(err, assessments.ErrValidation) {
		t.Fatal("invented asset version", err)
	}
	order, _ := f.paid(t)
	grant, err := f.api.GrantResource(f.ctx, f.session, order.ID, f.choice.Commercial.Resources[0].ID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	blocked := uuid.NewString()
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_scan_attempts(id,work_id,upload_id,lease_generation,receipt_id,sha256,byte_length,state,evidence,finished_at) SELECT $2,a.work_id,a.upload_id,2,a.receipt_id,a.sha256,a.byte_length,'blocked',a.evidence,a.finished_at FROM app.attachment_scan_attempts a JOIN app.attachment_scan_heads h ON h.scan_id=a.id WHERE h.receipt_id=$1`, f.choice.Commercial.Resources[0].ReceiptID, blocked); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `UPDATE app.attachment_scan_heads SET state='blocked',scan_id=$2 WHERE receipt_id=$1`, f.choice.Commercial.Resources[0].ReceiptID, blocked); err != nil {
		t.Fatal(err)
	}
	if _, err = f.api.RedeemResource(f.ctx, f.session, grant.ID); !errors.Is(err, assessments.ErrUnavailable) {
		t.Fatal("scan withdrawal", err)
	}
}
