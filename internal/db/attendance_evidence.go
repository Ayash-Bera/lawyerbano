package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

func attendanceFinanceRef(o financialOperation) attendance.JournalRef {
	return attendance.JournalRef{OperationID: o.ID, IntentSHA256: hex.EncodeToString(hashBytes(o.Intent)), ReceiptSHA256: hex.EncodeToString(hashBytes(financeReceipt(o))), SourceEpoch: o.Epoch}
}

func (s *AttendanceStore) historicalEnrollmentsAt(ctx context.Context, tx pgx.Tx, batch, student string) ([]attendance.EnrollmentRef, error) {
	rows, err := tx.Query(ctx, `SELECT student_id,order_id,payment_id,purchase_confirmed_at FROM app.purchase_enrollments
 WHERE batch_id=$1 AND ($2='' OR student_id::text=$2) ORDER BY order_id`, batch, student)
	if err != nil {
		return nil, err
	}
	list := []attendance.EnrollmentRef{}
	for rows.Next() {
		e := attendance.EnrollmentRef{BatchID: batch}
		if err = rows.Scan(&e.StudentID, &e.OrderID, &e.CaptureID, &e.PurchasedAt); err != nil {
			rows.Close()
			return nil, err
		}
		e.EnrollmentID = e.OrderID
		list = append(list, e)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	ledger, err := attendanceCapturedRosterAt(ctx, tx, batch, student)
	if err != nil {
		return nil, err
	}
	if len(ledger) != len(list) {
		return nil, live.ErrRecovery
	}
	for i := range list {
		e := &list[i]
		original, inventoried := ledger[e.OrderID]
		if !inventoried || original.StudentID != e.StudentID || original.CaptureID != e.CaptureID || !original.PurchasedAt.Equal(e.PurchasedAt) {
			return nil, live.ErrRecovery
		}
		o, err := loadOrder(ctx, tx, e.OrderID, false)
		if err != nil {
			return nil, err
		}
		if o.Order.Quote.StudentID != e.StudentID || o.Order.Quote.BatchID != batch || o.Snapshot.MerchantContext == "" {
			return nil, live.ErrRecovery
		}
		e.Merchant = o.Snapshot.MerchantContext
		created, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", e.OrderID))
		if err != nil {
			return nil, err
		}
		if err = learningOriginalPurchase(created, o); err != nil {
			return nil, err
		}
		e.Order = attendanceFinanceRef(created)
		operations, err := tx.Query(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE order_id=$1 AND kind='payment_observe' ORDER BY created_at,id", e.OrderID)
		if err != nil {
			return nil, err
		}
		found := false
		for operations.Next() {
			op, err := scanFinancial(operations)
			if err != nil {
				operations.Close()
				return nil, err
			}
			if _, err = learningReceiptRequest(op, o); err != nil {
				operations.Close()
				return nil, err
			}
			var result financialResult
			var data struct {
				Transition   *payments.Transition   `json:"transition"`
				SnapshotHash string                 `json:"snapshot_hash"`
				Quote        checkout.QuoteSnapshot `json:"quote"`
			}
			if json.Unmarshal(op.Result, &result) != nil {
				operations.Close()
				return nil, live.ErrRecovery
			}
			if result.Error != "" {
				continue
			}
			if json.Unmarshal(result.Data, &data) != nil || data.Transition == nil || data.SnapshotHash != o.SnapshotHash || hex.EncodeToString(hashBytes(scheduleJSON(data.Quote))) != o.SnapshotHash {
				operations.Close()
				return nil, live.ErrRecovery
			}
			f := data.Transition.Financial
			if f.Captured && f.CapturedPaymentID == e.CaptureID && f.PurchaseConfirmedAt.Equal(e.PurchasedAt) {
				if !found {
					e.Capture = attendanceFinanceRef(op)
				}
				found = true
			}
		}
		err = operations.Err()
		operations.Close()
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, live.ErrRecovery
		}
	}
	return list, nil
}

func attendanceCapturedRosterAt(ctx context.Context, tx pgx.Tx, batch, student string) (map[string]attendance.EnrollmentRef, error) {
	rows, err := tx.Query(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE kind='payment_observe' ORDER BY id LIMIT 501")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]attendance.EnrollmentRef{}
	count := 0
	for rows.Next() {
		op, err := scanFinancial(rows)
		if err != nil {
			return nil, err
		}
		count++
		var result financialResult
		if count > 500 || op.State != "confirmed" || json.Unmarshal(op.Result, &result) != nil {
			return nil, live.ErrRecovery
		}
		if result.Error != "" {
			continue
		}
		var data struct {
			Transition   *payments.Transition   `json:"transition"`
			SnapshotHash string                 `json:"snapshot_hash"`
			Quote        checkout.QuoteSnapshot `json:"quote"`
		}
		if json.Unmarshal(result.Data, &data) != nil || data.Transition == nil || data.SnapshotHash != hex.EncodeToString(hashBytes(scheduleJSON(data.Quote))) {
			return nil, live.ErrRecovery
		}
		q, f := data.Quote.Quote, data.Transition.Financial
		if !f.Captured || batch != "" && q.BatchID != batch || student != "" && q.StudentID != student {
			continue
		}
		e := attendance.EnrollmentRef{EnrollmentID: op.OrderID, OrderID: op.OrderID, BatchID: q.BatchID, StudentID: q.StudentID, CaptureID: f.CapturedPaymentID, PurchasedAt: f.PurchaseConfirmedAt}
		if !canonicalID(e.OrderID) || !canonicalID(e.StudentID) || !canonicalID(e.BatchID) || e.CaptureID == "" || e.PurchasedAt.IsZero() {
			return nil, live.ErrRecovery
		}
		if old, found := out[e.OrderID]; found && (old.StudentID != e.StudentID || old.BatchID != e.BatchID || old.CaptureID != e.CaptureID || !old.PurchasedAt.Equal(e.PurchasedAt)) {
			return nil, live.ErrRecovery
		}
		out[e.OrderID] = e
	}
	return out, rows.Err()
}

func (s *AttendanceStore) historicalBindingsAt(ctx context.Context, tx pgx.Tx, c attendance.ClassSourceRef, enrollments []attendance.EnrollmentRef) ([]attendance.ParticipantBindingRef, error) {
	rows, err := tx.Query(ctx, `SELECT binding_id,target_id,result_id,registrant_id FROM app.live_registration_bindings
 WHERE class_id=$1 AND revision=$2 AND provider_account_id=$3 AND meeting_id=$4 ORDER BY registrant_id`, c.ClassID, c.ClassRevision, c.Occurrence.AccountID, c.Occurrence.MeetingID)
	if err != nil {
		return nil, err
	}
	type original struct{ binding, target, result, registrant string }
	originals := []original{}
	for rows.Next() {
		var o original
		if err = rows.Scan(&o.binding, &o.target, &o.result, &o.registrant); err != nil {
			rows.Close()
			return nil, err
		}
		originals = append(originals, o)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	result := []attendance.ParticipantBindingRef{}
	for _, o := range originals {
		var request string
		if err = tx.QueryRow(ctx, "SELECT request_id FROM app.live_registration_results WHERE operation_id=$1", o.result).Scan(&request); err != nil {
			return nil, err
		}
		r, err := registrationAt(ctx, tx, request)
		if err != nil {
			return nil, err
		}
		if r.Request.BindingID != o.binding || r.Request.TargetID != o.target || r.Request.Work.ClassID != c.ClassID || r.Request.Work.ClassRevision != c.ClassRevision || r.Request.Work.ProviderAccountID != c.Occurrence.AccountID || r.Request.Work.MeetingID != c.Occurrence.MeetingID {
			return nil, live.ErrRecovery
		}
		head, err := registrationHead(ctx, tx, o.binding)
		if err != nil {
			return nil, err
		}
		if err = registrationHistory(ctx, tx, head.Request, ""); err != nil {
			return nil, err
		}
		observation, err := attendanceRegistrationApprovalAt(ctx, tx, r.Request, o.result)
		if err != nil {
			return nil, err
		}
		if observation.Result.RegistrantID != o.registrant {
			return nil, live.ErrRecovery
		}
		requestRef, err := attendanceJournal(r.Operation)
		if err != nil {
			return nil, err
		}
		resultRef, err := attendanceJournalAt(ctx, tx, o.result)
		if err != nil {
			return nil, err
		}
		for _, e := range enrollments {
			if e.StudentID == o.target {
				result = append(result, attendance.ParticipantBindingRef{EnrollmentID: e.EnrollmentID, StudentID: e.StudentID, ClassID: c.ClassID, ClassRevision: c.ClassRevision, Occurrence: c.Occurrence, RegistrantID: o.registrant, Request: requestRef, Result: resultRef})
			}
		}
	}
	return result, nil
}

func attendanceRegistrationApprovalAt(ctx context.Context, tx pgx.Tx, request registrationRequest, resultID string) (registrationObservation, error) {
	var out registrationObservation
	op, authority, err := scheduleOperation(ctx, tx, resultID, "registration_result", "registration", request.Work.OperationID, nil)
	if err != nil {
		return out, err
	}
	var in liveIntent
	if authority != request.Work.Authority || json.Unmarshal(op.Intent, &in) != nil || json.Unmarshal(in.Request, &out) != nil || !bytes.Equal(in.Request, scheduleJSON(out)) || out.RequestID != request.Work.OperationID || resultID != accessKey("registration-result", out.RequestID, out) || scheduleApplied(op, out) != nil {
		return out, live.ErrRecovery
	}
	if _, err = attendanceJournal(op); err != nil {
		return out, err
	}
	var raw []byte
	var original string
	if err = tx.QueryRow(ctx, "SELECT request_id,body FROM app.live_registration_results WHERE operation_id=$1", resultID).Scan(&original, &raw); err != nil {
		return out, err
	}
	if original != out.RequestID || !bytes.Equal(raw, scheduleJSON(out)) || out.Result.Outcome != "approved" || out.Result.Status != "approved" {
		return out, live.ErrRecovery
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return out, err
	}
	if err = validateRegistrationResult(request.Work, out.Result, now); err != nil {
		return out, live.ErrRecovery
	}
	return out, nil
}

func (s *AttendanceStore) classChainAt(ctx context.Context, tx pgx.Tx, classID string) (scheduling.ClassAccess, string, []string, error) {
	c, err := s.access.scheduleClass(ctx, tx, classID, false)
	if err != nil {
		return c, "", nil, err
	}
	root, chain := c.Class.ID, []string{}
	seen := map[string]bool{root: true}
	previous := c
	for previous.Class.ReplacesID != nil {
		id := *previous.Class.ReplacesID
		if seen[id] {
			return c, "", nil, live.ErrRecovery
		}
		seen[id] = true
		parent, err := s.access.scheduleClass(ctx, tx, id, false)
		if err != nil {
			return c, "", nil, err
		}
		if parent.Class.BatchID != c.Class.BatchID || parent.Class.ReplacementID == nil || *parent.Class.ReplacementID != previous.Class.ID || parent.Class.State != scheduling.Replaced {
			return c, "", nil, live.ErrRecovery
		}
		chain = append(chain, previous.Class.ID)
		root = id
		previous = parent
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return c, root, chain, nil
}

func (s *AttendanceStore) sourceAt(ctx context.Context, tx pgx.Tx, classID string, epoch int64) (attendance.SourceManifestV1, error) {
	source := attendance.SourceManifestV1{Version: 1, Policy: attendance.PolicyVersion, Normalizer: attendance.NormalizerVersion, SourceEpoch: epoch, Teaching: []attendance.TeachingSource{}, Events: []attendance.EventSource{}}
	c, root, replacements, err := s.classChainAt(ctx, tx, classID)
	if err != nil {
		return source, err
	}
	if c.Class.ReplacementID != nil || c.Class.OperationStatus != "confirmed" {
		return source, attendance.ErrIncomplete
	}
	r, err := scheduleRequestAt(ctx, tx, c.RequestOperationID)
	if err != nil {
		return source, err
	}
	op, result, err := scheduleResultHead(ctx, tx, r)
	if err != nil {
		return source, err
	}
	if result == nil || op.State != "confirmed" || scheduleApplied(op, result) != nil {
		return source, attendance.ErrIncomplete
	}
	source.Class = attendance.ClassSourceRef{BatchID: c.Class.BatchID, CourseID: c.Class.CourseID, LogicalClassID: root, ClassID: classID, ClassRevision: c.Class.Revision, ReplacementClassIDs: replacements}
	source.Class.Schedule, err = attendanceJournal(r.Operation)
	if err != nil {
		return source, err
	}
	source.Class.ScheduleResult, err = attendanceJournal(op)
	if err != nil {
		return source, err
	}
	if c.Class.State == scheduling.Canceled && result.Result.Outcome == "canceled" {
		source.Class.Disposition = attendance.DispositionCanceled
		source.Class.Cancellation = &source.Class.ScheduleResult
	} else {
		data, err := s.access.liveActivityDataAt(ctx, tx, "")
		if err != nil {
			return source, err
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return source, err
		}
		state, err := liveSessionProjection(data.Events, c, now)
		if err != nil {
			return source, err
		}
		if state.OccurrenceID != "" {
			binding, err := liveOccurrenceBinding(data.Events, c, state.OccurrenceID)
			if err != nil {
				return source, err
			}
			original, err := s.access.liveEventSchedule(ctx, tx, binding)
			if err != nil {
				return source, err
			}
			originalOp, originalResult, err := scheduleResultHead(ctx, tx, original)
			if err != nil || originalResult == nil {
				return source, live.ErrRecovery
			}
			source.Class.ClassRevision = binding.ClassRevision
			source.Class.Schedule, err = attendanceJournal(original.Operation)
			if err != nil {
				return source, err
			}
			source.Class.ScheduleResult, err = attendanceJournal(originalOp)
			if err != nil {
				return source, err
			}
			source.Class.Occurrence = live.AttendanceOccurrence{AccountID: binding.Event.AccountID, OwnerID: binding.Event.OwnerID, MeetingID: binding.Event.MeetingID, OccurrenceID: binding.Event.OccurrenceID}
			source.Class.Disposition = attendance.DispositionHeld
			for _, event := range data.Events {
				if event.ClassID != classID || event.Event.OccurrenceID != state.OccurrenceID {
					continue
				}
				chain, frozen, err := s.access.liveEventChainAt(ctx, tx, event.Event)
				if err != nil || frozen == nil {
					return source, live.ErrRecovery
				}
				ref, err := attendanceJournalAt(ctx, tx, chain.ID)
				if err != nil {
					return source, err
				}
				var rawHash []byte
				if err = tx.QueryRow(ctx, "SELECT body_hash FROM app.live_webhook_receipts WHERE id=$1", event.Event.ReceiptID).Scan(&rawHash); err != nil {
					return source, err
				}
				source.Events = append(source.Events, attendance.EventSource{Event: event.Event, RawSHA256: hex.EncodeToString(rawHash), Journal: ref})
			}
			for _, b := range data.Teaching {
				if b.Boundary.ClassID == classID && b.OccurrenceID == state.OccurrenceID {
					ref, err := attendanceJournalAt(ctx, tx, b.Boundary.ID)
					if err != nil {
						return source, err
					}
					source.Teaching = append(source.Teaching, attendance.TeachingSource{ID: b.Boundary.ID, PreviousID: b.PreviousID, Action: b.Boundary.Action, Timestamp: b.Boundary.OccurredAt.UTC().Format(time.RFC3339Nano), Journal: ref})
				}
			}
		}
	}
	source.Enrollments, err = s.historicalEnrollmentsAt(ctx, tx, c.Class.BatchID, "")
	if err != nil {
		return source, err
	}
	source.Bindings, err = s.historicalBindingsAt(ctx, tx, source.Class, source.Enrollments)
	if err != nil {
		return source, err
	}
	sort.Slice(source.Events, func(i, j int) bool {
		return source.Events[i].Journal.OperationID < source.Events[j].Journal.OperationID
	})
	sort.Slice(source.Teaching, func(i, j int) bool { return source.Teaching[i].ID < source.Teaching[j].ID })
	return source, nil
}

func sameAttendanceSource(a, b attendance.SourceManifestV1) bool {
	a.Scan, b.Scan = attendance.ReportScan{}, attendance.ReportScan{}
	a.Corrections, b.Corrections = nil, nil
	return bytes.Equal(scheduleJSON(a), scheduleJSON(b))
}
