package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

func submissionSnapshotFixture(t *testing.T, session identity.Session, revision uint64, checked time.Time, code string) []recovery.Evidence {
	t.Helper()
	id := fmt.Sprintf("10000000-0000-4000-8000-%012d", revision)
	if code != "" {
		id = fmt.Sprintf("20000000-0000-4000-8000-%012d", revision)
	}
	encode := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	request := encode(map[string]any{"Issuer": session.Key.Issuer, "Subject": session.Key.Subject, "Revision": revision, "State": identity.SecurityState{Exists: true, PasswordReset: session.PasswordResetBaseline}, "checked_at": checked})
	digest := sha256.Sum256(append([]byte("security_snapshot|||"), request...))
	intent := encode(map[string]any{"operation_id": id, "kind": "security_snapshot", "epoch": 1, "request_sha256": fmt.Sprintf("%x", digest), "request": json.RawMessage(request)})
	var result any = operationResult{AccountID: session.Account.ID, Revision: revision}
	if code != "" {
		result = map[string]any{"error": code}
	}
	applied := encode(map[string]any{"epoch": 1, "intent_sha256": fmt.Sprintf("%x", sha256.Sum256(intent)), "result": result})
	return []recovery.Evidence{{OperationID: id, Kind: "security_snapshot", Stage: "intent", Body: intent}, {OperationID: id, Kind: "security_snapshot", Stage: "applied", Body: applied}}
}

func TestSubmissionLatestSuccessfulSnapshot(t *testing.T) {
	session := identity.Session{Key: identity.Key{Issuer: "issuer", Subject: "subject"}, PasswordResetBaseline: "reset"}
	session.Account.ID = "10000000-0000-4000-8000-000000000099"
	checked := time.Now().UTC().Truncate(time.Microsecond)
	base := submissionSnapshotFixture(t, session, 2, checked, "")
	for _, tc := range []struct {
		name     string
		extra    []recovery.Evidence
		revision uint64
		want     bool
	}{
		{"current", nil, 2, true},
		{"failed_same_revision", submissionSnapshotFixture(t, session, 2, checked, "session_stale"), 2, true},
		{"failed_higher_revision", submissionSnapshotFixture(t, session, 3, checked, "not_found"), 2, true},
		{"unexpected_failure", submissionSnapshotFixture(t, session, 3, checked, "forbidden"), 2, false},
		{"new_success_rejects_old", submissionSnapshotFixture(t, session, 3, checked, ""), 2, false},
		{"restored_current", submissionSnapshotFixture(t, session, 3, checked, ""), 3, true},
		{"duplicate_success", base, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := securityHistory{Epoch: 1, Records: append(append([]recovery.Evidence{}, base...), tc.extra...)}
			if got := submissionSecurityReceipt(proof, session, tc.revision, checked); got != tc.want {
				t.Fatalf("snapshot accepted=%v want=%v", got, tc.want)
			}
		})
	}
	for _, field := range []string{"session_account", "session_subject", "reset", "checked", "epoch", "intent", "receipt", "truncated"} {
		t.Run(field, func(t *testing.T) {
			proof := securityHistory{Epoch: 1, Records: append([]recovery.Evidence{}, base...)}
			current, at := session, checked
			switch field {
			case "session_account":
				current.Account.ID = "other"
			case "session_subject":
				current.Key.Subject = "other"
			case "reset":
				current.PasswordResetBaseline = "other"
			case "checked":
				at = at.Add(time.Microsecond)
			case "epoch":
				proof.Epoch++
			case "intent":
				proof.Records[0].Body = []byte(`{}`)
			case "receipt":
				proof.Records[1].OperationID = "other"
			case "truncated":
				proof.Records = proof.Records[:1]
			}
			if submissionSecurityReceipt(proof, current, 2, at) {
				t.Fatal("changed provenance accepted")
			}
		})
	}
}

func TestSubmissionAuthorityRetainsOriginalMinimum(t *testing.T) {
	for _, bound := range []string{"session", "security", "scope"} {
		t.Run(bound, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			now := time.Now()
			v := &submissionAuthorityInterval{session: now.Add(time.Second), security: now.Add(time.Second), initialized: true, cancel: cancel}
			end := now.Add(60 * time.Millisecond)
			target := &v.session
			if bound == "security" {
				target = &v.security
			}
			if bound == "scope" {
				target = &v.scope
			}
			submissionShorten(target, now, now, end)
			v.arm()
			defer v.timer.Stop()
			if err := v.current(ctx); err != nil {
				t.Fatal("current authority refused", err)
			}
			t.Log("reached current authority and armed wait")
			submissionShorten(target, now, now, now.Add(time.Hour))
			v.arm()
			if !target.Equal(end) || !submissionTransferUntil(v).Equal(end) {
				t.Fatal("replacement extended original authority")
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
				t.Fatal("wait survived original authority")
			}
			if v.current(context.Background()) == nil {
				t.Fatal("expired original authority accepted")
			}
			restored := &submissionAuthorityInterval{session: time.Now().Add(time.Second), security: time.Now().Add(time.Second), initialized: true}
			if err := restored.current(context.Background()); err != nil {
				t.Fatal("new current authority refused", err)
			}
			if v.current(context.Background()) == nil {
				t.Fatal("new authority revived original interval")
			}
			t.Log("expired original refused; fresh interval restored")
		})
	}
}

func TestSubmissionAcquisitionUsesOriginalSessionLifetime(t *testing.T) {
	now := time.Now()
	s := identity.Session{AccessExpiresAt: now.Add(time.Second), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(50 * time.Millisecond)}
	ctx, cancel := submissionRequestContext(context.Background(), s)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.Equal(s.IdleExpiresAt) {
		t.Fatal("acquisition lost minimum original lifetime")
	}
	<-ctx.Done()
	t.Log("acquisition context expired at original idle boundary")
}
