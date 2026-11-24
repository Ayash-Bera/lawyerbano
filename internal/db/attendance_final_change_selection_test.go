package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
)

func attendanceSelectionFixture() attendance.FinalChangeSelection {
	digest := live.AttendanceDigest([]byte("typed original fixture"))
	journal := attendance.JournalRef{OperationID: uuid.NewString(), IntentSHA256: digest, ReceiptSHA256: digest, SourceEpoch: 1}
	ref := attendance.FinalAttendanceRef{EvaluationID: uuid.NewString(), Revision: 1, EvaluationSHA256: digest, BatchID: uuid.NewString(), LogicalClassID: uuid.NewString(), ClassID: uuid.NewString(), EnrollmentID: uuid.NewString(), StudentID: uuid.NewString(), ClassRevision: 1, Status: attendance.Present, TeachingMS: 7200000, AttendedMS: 3240000, RequiredMS: 3240000, PolicyVersion: attendance.PolicyVersion, SourceManifestSHA256: digest, Journal: journal}
	change := attendance.ConfirmedFinalChange{Event: attendance.FinalChangeEvent{Version: 1, ID: uuid.NewString(), EvaluationID: ref.EvaluationID, BatchID: ref.BatchID, LogicalClassID: ref.LogicalClassID, EnrollmentID: ref.EnrollmentID, StudentID: ref.StudentID, Revision: ref.Revision, SourceManifestSHA256: digest}, Journal: journal}
	return attendance.FinalChangeSelection{Change: change, Historical: ref, HistoricalFinal: true, Current: ref, CurrentFinal: true, Head: attendance.HeadFence{EnrollmentID: ref.EnrollmentID, EvaluationID: ref.EvaluationID, EvaluationSHA256: digest, Revision: ref.Revision}}
}

func TestAttendanceFinalChangeCurrentRetainsOriginalHeadAndDeadline(t *testing.T) {
	want := attendanceSelectionFixture()
	deadline := time.Now().Add(time.Minute)
	if err := attendanceFinalChangeCurrent(context.Background(), deadline, want, want); err != nil {
		t.Fatal("exact original", err)
	}
	changed := want
	changed.Head.ReviewRevision++
	changed.Head.PendingReview = true
	if err := changed.Validate(); err != nil {
		t.Fatal("legitimate later review fixture", err)
	}
	if err := attendanceFinalChangeCurrent(context.Background(), deadline, want, changed); !errors.Is(err, attendance.ErrConflict) {
		t.Fatal("later review changed frozen selection", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := attendanceFinalChangeCurrent(ctx, deadline, want, want); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled return", err)
	}
	if err := attendanceFinalChangeCurrent(context.Background(), time.Now().Add(-time.Second), want, want); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("original deadline renewed", err)
	}
	if err := attendanceFinalChangeCurrent(context.Background(), deadline, want, want); err != nil {
		t.Fatal("restored original", err)
	}
}

func TestAttendanceFinalChangeSelectionMissingStoreReturnsZero(t *testing.T) {
	for _, store := range []*AttendanceStore{nil, {}} {
		got, check, err := store.PrepareFinalChangeSelection(context.Background(), uuid.NewString())
		if !errors.Is(err, attendance.ErrUnavailable) || got != (attendance.FinalChangeSelection{}) || check != nil {
			t.Fatal("missing proof dependency produced selection", got, err)
		}
	}
}
