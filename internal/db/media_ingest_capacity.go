package db

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type liveCapacityReservation struct {
	Version                          int
	ID, Domain, OwnerID, OperationID string
	Epoch                            int64
	Operations, Receipts             int
}

type liveCapacityKey struct{}
type liveCapacityUse struct{ ID, Domain, OwnerID string }
type liveCapacityState struct {
	reservations map[string]liveCapacityReservation
	used         map[string]int
	usable       map[string]bool
	remaining    int
}

func withLiveCapacityReservation(ctx context.Context, reservationID, domain, ownerID string) context.Context {
	return context.WithValue(ctx, liveCapacityKey{}, liveCapacityUse{reservationID, domain, ownerID})
}

func validLiveCapacity(r liveCapacityReservation) bool {
	return r.Version == 1 && canonicalID(r.ID) && canonicalID(r.OwnerID) && canonicalID(r.OperationID) && r.Epoch > 0 && (r.Domain == "media_ingest" || r.Domain == "attendance") && r.Operations > 0 && r.Operations < 500 && r.Receipts == 2*r.Operations
}

func liveCapacityKind(domain, kind string) bool {
	switch domain {
	case "media_ingest":
		switch kind {
		case "media_plan", "media_task_plan", "media_dispatch", "media_result", "media_readback":
			return true
		}
	case "attendance":
		switch kind {
		case "attendance_episode", "attendance_restart", "attendance_page", "attendance_seal", "attendance_publish", "attendance_correction":
			return true
		}
	}
	return false
}

func liveCapacityStateAt(ctx context.Context, tx pgx.Tx, history liveHistory, admitting string) (liveCapacityState, error) {
	state := liveCapacityState{reservations: map[string]liveCapacityReservation{}, used: map[string]int{}, usable: map[string]bool{}}
	admissions := map[string]string{}
	operations := make(map[string]liveOperation, len(history.Operations))
	for _, op := range history.Operations {
		operations[op.ID] = op
	}
	rows, err := tx.Query(ctx, "SELECT id,domain,owner_id,operation_id,recovery_epoch,operations,receipts,body,body_sha256 FROM app.live_capacity_reservations ORDER BY id LIMIT 501")
	if err != nil {
		return state, err
	}
	for rows.Next() {
		var r liveCapacityReservation
		var body, hash []byte
		if err = rows.Scan(&r.ID, &r.Domain, &r.OwnerID, &r.OperationID, &r.Epoch, &r.Operations, &r.Receipts, &body, &hash); err != nil {
			rows.Close()
			return state, err
		}
		r.Version = 1
		op, exists := operations[r.OperationID]
		var intent liveIntent
		kind := "media_source_capacity"
		if r.Domain == "attendance" {
			kind = "attendance_capacity"
		}
		if !validLiveCapacity(r) || r.Epoch != history.Epoch || !bytes.Equal(body, scheduleJSON(r)) || !bytes.Equal(hash, hashBytes(body)) || !exists || json.Unmarshal(op.Intent, &intent) != nil ||
			op.Kind != kind || op.ResourceID != r.OwnerID || op.Epoch != r.Epoch || !bytes.Equal(intent.Request, body) || len(state.reservations) >= 500 {
			rows.Close()
			return state, live.ErrRecovery
		}
		state.reservations[r.ID] = r
		admissions[r.OperationID] = r.ID
		if op.State == "confirmed" {
			var result liveResult
			if json.Unmarshal(op.Result, &result) != nil || result.Error == "" && !bytes.Equal(result.Data, body) {
				rows.Close()
				return state, live.ErrRecovery
			}
			state.usable[r.ID] = result.Error == ""
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return state, err
	}
	rows, err = tx.Query(ctx, "SELECT operation_id,reservation_id FROM app.live_capacity_charges ORDER BY operation_id LIMIT 501")
	if err != nil {
		return state, err
	}
	charged := map[string]string{}
	for rows.Next() {
		var id, reservation string
		if err = rows.Scan(&id, &reservation); err != nil {
			rows.Close()
			return state, err
		}
		op, exists := operations[id]
		r, known := state.reservations[reservation]
		var intent liveIntent
		if !exists || !known || op.Epoch != r.Epoch || !liveCapacityKind(r.Domain, op.Kind) || json.Unmarshal(op.Intent, &intent) != nil || intent.CapacityReservation != reservation || len(charged) >= 500 {
			rows.Close()
			return state, live.ErrRecovery
		}
		charged[id] = reservation
		state.used[reservation]++
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return state, err
	}
	for _, op := range history.Operations {
		var intent liveIntent
		if json.Unmarshal(op.Intent, &intent) != nil || intent.CapacityReservation != charged[op.ID] {
			return state, live.ErrRecovery
		}
		if op.Kind == "media_source_capacity" || op.Kind == "attendance_capacity" {
			if admissions[op.ID] == "" && (op.ID != admitting || op.State != "prepared") {
				return state, live.ErrRecovery
			}
		}
	}
	for id, r := range state.reservations {
		remaining := r.Operations - state.used[id]
		if remaining < 0 {
			return state, live.ErrRecovery
		}
		state.remaining += remaining
	}
	if len(history.Operations)+state.remaining > 500 || 2*(len(history.Operations)+state.remaining) > 1000 {
		return state, live.ErrRecovery
	}
	return state, nil
}

func liveCapacityAdmissionAt(ctx context.Context, tx pgx.Tx, c liveCommand, history liveHistory) (string, error) {
	state, err := liveCapacityStateAt(ctx, tx, history, "")
	if err != nil {
		return "", err
	}
	use, marked := ctx.Value(liveCapacityKey{}).(liveCapacityUse)
	if !marked {
		if len(history.Operations)+state.remaining >= 500 {
			return "", live.ErrRecovery
		}
		return "", nil
	}
	r, exists := state.reservations[use.ID]
	if !exists || !state.usable[r.ID] || r.Domain != use.Domain || r.OwnerID != use.OwnerID || !liveCapacityKind(r.Domain, c.Kind) || state.used[r.ID] >= r.Operations {
		return "", live.ErrRecovery
	}
	return r.ID, nil
}

func liveReserveCapacityAt(ctx context.Context, tx pgx.Tx, r liveCapacityReservation) error {
	if !validLiveCapacity(r) {
		return live.ErrValidation
	}
	history, err := liveHistoryAt(ctx, tx)
	if err != nil {
		return err
	}
	state, err := liveCapacityStateAt(ctx, tx, history, r.OperationID)
	if err != nil {
		return err
	}
	if old, ok := state.reservations[r.ID]; ok {
		if old != r {
			return live.ErrConflict
		}
		return nil
	}
	if len(history.Operations)+state.remaining+r.Operations > 500 || 2*len(history.Operations)+2*state.remaining+r.Receipts > 1000 {
		return live.ErrRecovery
	}
	var op *liveOperation
	for i := range history.Operations {
		if history.Operations[i].ID == r.OperationID {
			op = &history.Operations[i]
		}
	}
	var intent liveIntent
	kind := "media_source_capacity"
	if r.Domain == "attendance" {
		kind = "attendance_capacity"
	}
	if op == nil || op.State != "prepared" || op.Kind != kind || op.ResourceID != r.OwnerID || op.Epoch != r.Epoch || json.Unmarshal(op.Intent, &intent) != nil || !bytes.Equal(intent.Request, scheduleJSON(r)) {
		return live.ErrRecovery
	}
	body := scheduleJSON(r)
	_, err = tx.Exec(ctx, `INSERT INTO app.live_capacity_reservations(id,domain,owner_id,operation_id,recovery_epoch,operations,receipts,body,body_sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, r.ID, r.Domain, r.OwnerID, r.OperationID, r.Epoch, r.Operations, r.Receipts, body, hashBytes(body))
	return err
}
