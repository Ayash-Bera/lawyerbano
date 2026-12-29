package db

import (
	"bytes"
	"context"
	"errors"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

type certificateCountedKey struct{}
type certificateCountedCommand struct {
	command      recovery.CertificateCommandRequestV2
	cut          *certificateEnrollmentCut
	terminalRoot *certificateOperation
}
type certificateCountedReservation struct {
	RootID                                                               string
	Epoch                                                                int64
	ActorID, Channel                                                     string
	Generation                                                           int64
	GraphHash                                                            []byte
	TotalOperations, TotalReceipts, ReservedOperations, ReservedReceipts int
	State                                                                string
}
type certificateCountedCharge struct {
	OperationID, RootID, NodeID, Kind, Component string
	IntentHash                                   []byte
	ReceiptSlots                                 int
}
type certificateCountedChannel struct {
	ActorID, Channel string
	Generation       int64
	RootID, State    string
}
type certificateCountedHistory struct {
	Reservations []certificateCountedReservation
	Charges      []certificateCountedCharge
	Channels     []certificateCountedChannel
}

func (s *CertificateStore) ChangeCommand(ctx context.Context, session identity.Session, request certificates.CommandRequest) (certificates.Receipt, error) {
	if request.Validate() != nil {
		return certificates.Receipt{}, certificates.ErrValidation
	}
	if s == nil || !s.counted {
		return certificates.Receipt{}, certificates.ErrUnavailable
	}
	c := request.Change
	channel := recovery.CertificateFamily
	if c.Kind == "finalize" {
		channel = recovery.CertificateFinalize
	}
	command := recovery.CertificateCommandRequestV2{Version: 2, ActorID: session.Account.ID, Channel: channel, OperationID: c.Key, BatchID: c.BatchID, FamilyID: c.FamilyID, Kind: c.Kind, ChannelGeneration: request.Generation, RequestSHA256: certificateHash([]byte(request.Body)), RequestBody: request.Body}
	if _, err := certificateCommandBindingFor(command, session.Account.ID, c); err != nil {
		return certificates.Receipt{}, certificates.ErrValidation
	}
	counted := &certificateCountedCommand{command: command}
	// Replays retain the admitted roster even if another purchase arrived later.
	old, err := withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateOperation, error) {
		return scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", c.Key))
	})
	if err == nil {
		in, e := decodeCertificateCommandIntent(old)
		if e != nil || in.Command == nil || !bytes.Equal(certificateJSON(in.Command), certificateJSON(command)) {
			return certificates.Receipt{}, certificates.ErrConflict
		}
		if old.State != "confirmed" {
			counted.cut, err = s.prepareCertificateEnrollmentCut(ctx, session.Account.ID, c)
			if err != nil {
				return certificates.Receipt{}, err
			}
			for _, member := range in.CapacityGraph.Enrollments {
				found := false
				for _, origin := range counted.cut.origins {
					if origin.Enrollment == member {
						found = true
						break
					}
				}
				if !found {
					return certificates.Receipt{}, certificates.ErrRecovery
				}
			}
		}
	} else if errors.Is(err, pgx.ErrNoRows) {
		counted.cut, err = s.prepareCertificateEnrollmentCut(ctx, session.Account.ID, c)
		if err != nil {
			return certificates.Receipt{}, err
		}
	} else {
		return certificates.Receipt{}, err
	}
	return s.Change(context.WithValue(ctx, certificateCountedKey{}, counted), session, c)
}

func (s *CertificateStore) CommandHead(ctx context.Context, session identity.Session, channel string) (certificates.CommandHead, error) {
	out := certificates.CommandHead{Channel: channel, Generation: 1, State: "initial"}
	if channel != string(recovery.CertificateFinalize) && channel != string(recovery.CertificateFamily) {
		return out, certificates.ErrValidation
	}
	if s == nil || !s.counted {
		return out, certificates.ErrUnavailable
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return out, err
	}
	err = withCertificateTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lockProof(ctx, tx, p, session.Account.ID); err != nil {
			return err
		}
		if _, err := s.actor(ctx, tx, session, true); err != nil {
			return err
		}
		for _, head := range p.History.Counted.Channels {
			if head.ActorID == session.Account.ID && head.Channel == channel {
				out.Generation, out.State, out.OperationID = head.Generation, head.State, head.RootID
				if head.State == "fenced" {
					out.Generation++
				}
			}
		}
		if out.Generation > certificates.MaxCommandGeneration {
			return certificates.ErrExhausted
		}
		return s.checkProof(ctx, tx, p)
	})
	return out, err
}

// The barrier policy belongs to the caller, including a held restore transaction.
func certificateCountedHistoryAt(ctx context.Context, tx pgx.Tx) (certificateCountedHistory, error) {
	h := certificateCountedHistory{Reservations: []certificateCountedReservation{}, Charges: []certificateCountedCharge{}, Channels: []certificateCountedChannel{}}
	rows, err := tx.Query(ctx, `SELECT root_operation_id,source_epoch,actor_id,channel,generation,graph_hash,total_operations,total_receipts,reserved_operations,reserved_receipts,state FROM app.certificate_capacity_reservations ORDER BY root_operation_id LIMIT 501`)
	if err != nil {
		return h, err
	}
	for rows.Next() {
		var r certificateCountedReservation
		if err = rows.Scan(&r.RootID, &r.Epoch, &r.ActorID, &r.Channel, &r.Generation, &r.GraphHash, &r.TotalOperations, &r.TotalReceipts, &r.ReservedOperations, &r.ReservedReceipts, &r.State); err != nil {
			rows.Close()
			return h, err
		}
		h.Reservations = append(h.Reservations, r)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return h, err
	}
	rows, err = tx.Query(ctx, `SELECT operation_id,root_operation_id,node_id,kind,component,intent_hash,receipt_slots FROM app.certificate_capacity_charges ORDER BY operation_id LIMIT 501`)
	if err != nil {
		return h, err
	}
	for rows.Next() {
		var r certificateCountedCharge
		if err = rows.Scan(&r.OperationID, &r.RootID, &r.NodeID, &r.Kind, &r.Component, &r.IntentHash, &r.ReceiptSlots); err != nil {
			rows.Close()
			return h, err
		}
		h.Charges = append(h.Charges, r)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return h, err
	}
	rows, err = tx.Query(ctx, `SELECT actor_id,channel,generation,root_operation_id,state FROM app.certificate_command_channels ORDER BY actor_id,channel LIMIT 501`)
	if err != nil {
		return h, err
	}
	for rows.Next() {
		var r certificateCountedChannel
		if err = rows.Scan(&r.ActorID, &r.Channel, &r.Generation, &r.RootID, &r.State); err != nil {
			rows.Close()
			return h, err
		}
		h.Channels = append(h.Channels, r)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return h, err
	}
	if len(h.Reservations) > 500 || len(h.Charges) > 500 || len(h.Channels) > 500 {
		return h, certificates.ErrRecovery
	}
	return h, nil
}

func validateCertificateCountedHistory(h certificateHistory) error {
	if h.Counted == nil || h.Epoch < 1 || len(h.Operations) > 500 {
		return certificates.ErrRecovery
	}
	originals := map[string]certificateOperation{}
	intents := map[string]certificateIntent{}
	roots := map[string]certificateCapacityGraph{}
	typed := 0
	for _, o := range h.Operations {
		if _, ok := originals[o.ID]; ok {
			return certificates.ErrRecovery
		}
		var in certificateIntent
		if certificateDecode(o.Intent, &in) != nil {
			return certificates.ErrRecovery
		}
		if in.Command == nil && in.CapacityGraph == nil && in.CapacityV2 == nil {
			if err := certificateLegacyHistory(certificateHistory{Operations: []certificateOperation{o}}); err != nil {
				return err
			}
			if err := certificateCountedLegacyOriginal(o, in); err != nil {
				return err
			}
			originals[o.ID], intents[o.ID] = o, in
			continue
		}
		in, err := decodeCertificateCommandIntent(o)
		if err != nil {
			return err
		}
		typed++
		originals[o.ID], intents[o.ID] = o, in
		if in.CapacityGraph != nil {
			roots[o.ID] = *in.CapacityGraph
		}
	}
	if len(h.Counted.Charges) != typed || len(h.Counted.Reservations) != len(roots) {
		return certificates.ErrRecovery
	}
	obligations := map[string]string{}
	for root, g := range roots {
		for _, id := range certificateCountedGraphIDs(g) {
			if _, exists := obligations[id]; exists {
				return certificates.ErrRecovery
			}
			obligations[id] = root
			if in, exists := intents[id]; exists && id != root && (in.CapacityV2 == nil || in.CapacityV2.RootID != root) {
				return certificates.ErrRecovery
			}
		}
	}
	charges := map[string]int{}
	charged := map[string]bool{}
	for _, c := range h.Counted.Charges {
		o, ok := originals[c.OperationID]
		if !ok || charged[c.OperationID] || c.NodeID != o.ID || c.Kind != o.Kind || !bytes.Equal(c.IntentHash, hashBytes(o.Intent)) || c.ReceiptSlots != 2 {
			return certificates.ErrRecovery
		}
		g, ok := roots[c.RootID]
		if !ok {
			return certificates.ErrRecovery
		}
		in := intents[o.ID]
		if o.ID == c.RootID {
			if in.CapacityGraph == nil || c.Component != "domain" {
				return certificates.ErrRecovery
			}
		} else {
			if in.CapacityV2 == nil || in.CapacityV2.RootID != c.RootID || in.CapacityV2.Component != c.Component {
				return certificates.ErrRecovery
			}
			if c.Component == "domain" {
				if _, err := certificateCapacityDomainOriginal(h, o); err != nil {
					return err
				}
			} else if err := validateCertificateTerminalOriginal(h, o); err != nil {
				return err
			}
		}
		expected := false
		for _, node := range g.Nodes {
			if node.OriginalID == o.ID && node.Kind == o.Kind && node.Component == c.Component {
				expected = true
			}
		}
		if c.Component == "arrival_fence" && o.Kind == "command_fence" && o.ID == certificateTaskID(c.RootID, "operation", "command_fence") {
			expected = true
		}
		if !expected {
			return certificates.ErrRecovery
		}
		charged[o.ID] = true
		charges[c.RootID]++
	}
	reserved := 0
	reservations := map[string]certificateCountedReservation{}
	byChannel := map[string][]certificateCountedReservation{}
	for _, r := range h.Counted.Reservations {
		g, ok := roots[r.RootID]
		if !ok || r.Epoch != h.Epoch || r.ActorID != g.ActorID || r.Channel != g.Channel || r.Generation != int64(g.ChannelGeneration) || !bytes.Equal(r.GraphHash, hashBytes(certificateJSON(g))) || r.TotalOperations != g.TotalOperations || r.TotalReceipts != g.TotalReceipts || r.ReservedReceipts != r.ReservedOperations*2 {
			return certificates.ErrRecovery
		}
		if _, ok := reservations[r.RootID]; ok {
			return certificates.ErrRecovery
		}
		close := originals[certificateTaskID(r.RootID, "operation", "command_close")]
		fence := originals[certificateTaskID(r.RootID, "operation", "command_fence")]
		remaining := g.TotalOperations - charges[r.RootID]
		switch r.State {
		case "open":
			if close.State == "confirmed" || fence.ID != "" {
				return certificates.ErrRecovery
			}
		case "closed":
			if close.State != "confirmed" || fence.State == "confirmed" {
				return certificates.ErrRecovery
			}
			remaining = 1
			if fence.ID != "" {
				remaining = 0
			}
		case "fenced":
			if close.State != "confirmed" || fence.State != "confirmed" {
				return certificates.ErrRecovery
			}
			remaining = 0
		default:
			return certificates.ErrRecovery
		}
		if r.ReservedOperations != remaining || remaining < 0 {
			return certificates.ErrRecovery
		}
		reserved += remaining
		reservations[r.RootID] = r
		key := r.ActorID + ":" + r.Channel
		byChannel[key] = append(byChannel[key], r)
	}
	if len(originals)+reserved > 500 || 2*len(originals)+reserved*2 > 1000 || len(byChannel) != len(h.Counted.Channels) {
		return certificates.ErrRecovery
	}
	seen := map[string]bool{}
	for _, head := range h.Counted.Channels {
		key := head.ActorID + ":" + head.Channel
		rs := byChannel[key]
		if seen[key] || len(rs) == 0 {
			return certificates.ErrRecovery
		}
		seen[key] = true
		sort.Slice(rs, func(i, j int) bool { return rs[i].Generation < rs[j].Generation })
		for n, r := range rs {
			if r.Generation != int64(n+1) || n < len(rs)-1 && r.State != "fenced" {
				return certificates.ErrRecovery
			}
		}
		r := rs[len(rs)-1]
		if head.Generation != r.Generation || head.RootID != r.RootID || head.State != r.State {
			return certificates.ErrRecovery
		}
	}
	return nil
}

func certificateCountedLegacyOriginal(o certificateOperation, in certificateIntent) error {
	if validateCommandCertificateOriginal(o) != nil {
		return certificates.ErrRecovery
	}
	if o.State != "prepared" {
		var result certificateResult
		if certificateDecode(o.Result, &result) != nil || !bytes.Equal(result.Data, in.Candidate) {
			return certificates.ErrRecovery
		}
	}
	return nil
}

func (s *CertificateStore) countedRootForTaskAt(ctx context.Context, tx pgx.Tx, id string) (certificateOperation, error) {
	task, err := loadCertificateTask(ctx, tx, id)
	if err != nil {
		return certificateOperation{}, err
	}
	source, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", task.Source))
	if err != nil {
		return source, err
	}
	in, err := decodeCertificateCommandIntent(source)
	if err != nil || source.State != "confirmed" {
		return source, certificates.ErrRecovery
	}
	if in.CapacityGraph != nil {
		return source, nil
	}
	if in.CapacityV2 == nil {
		return source, certificates.ErrRecovery
	}
	return scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", in.CapacityV2.RootID))
}

func (s *CertificateStore) prepareCountedIntentAt(ctx context.Context, tx pgx.Tx, h certificateHistory, in *certificateIntent) error {
	command, _ := ctx.Value(certificateCountedKey{}).(*certificateCountedCommand)
	if command != nil && command.command.OperationID == in.ID {
		if command.cut == nil || command.command.ActorID != in.ActorID {
			return certificates.ErrRecovery
		}
		if err := command.cut.checkAt(ctx, tx); err != nil {
			return err
		}
		var change certificates.Change
		if certificateDecode(in.Request, &change) != nil {
			return certificates.ErrRecovery
		}
		members := make([]certificates.Enrollment, 0, len(command.cut.origins))
		finalization := change.Key
		if change.Kind == "finalize" {
			for _, origin := range command.cut.origins {
				members = append(members, origin.Enrollment)
			}
		} else {
			var correction certificateCorrection
			if certificateDecode(in.Candidate, &correction) != nil {
				return certificates.ErrRecovery
			}
			finalization = correction.FinalizationID
			for _, origin := range command.cut.origins {
				if certificateTaskID(origin.Enrollment.ID, "family", certificates.CertificateType) == change.FamilyID {
					members = append(members, origin.Enrollment)
				}
			}
		}
		g, err := buildCertificateCapacityGraph(certificateCapacityInput{Change: change, ActorID: in.ActorID, SourceEpoch: in.Epoch, ChannelGeneration: uint64(command.command.ChannelGeneration), Enrollments: members, FinalizationID: finalization})
		if err != nil {
			return err
		}
		next := int64(1)
		for _, head := range h.Counted.Channels {
			if head.ActorID == in.ActorID && head.Channel == g.Channel {
				if head.State != "fenced" {
					return certificates.ErrConflict
				}
				next = head.Generation + 1
			}
		}
		if next != command.command.ChannelGeneration {
			return certificates.ErrConflict
		}
		if err := certificateCountedGraphAvailable(h, g); err != nil {
			return err
		}
		used := len(h.Operations)
		for _, r := range h.Counted.Reservations {
			used += r.ReservedOperations
		}
		if used+g.TotalOperations > 500 {
			return certificates.ErrExhausted
		}
		in.Command = &command.command
		in.CapacityGraph = &g
		return nil
	}
	var root certificateOperation
	var err error
	if command != nil && command.terminalRoot != nil {
		root = *command.terminalRoot
	} else {
		root, err = s.countedRootForTaskAt(ctx, tx, in.TaskID)
		if err != nil {
			return err
		}
	}
	g, err := certificateCountedRootGraph(root)
	if err != nil {
		return err
	}
	component := "domain"
	if in.Kind == "command_close" {
		component = "domain_completion"
	}
	if in.Kind == "command_fence" {
		component = "arrival_fence"
	}
	in.CapacityV2 = &certificateCommandCapacityReference{Version: 2, RootID: root.ID, RootIntentSHA256: certificateHash(root.Intent), RootReceiptSHA256: certificateHash(certificateReceipt(root)), Component: component, NodeID: in.ID}
	in.AdmittedAt, in.AdmissionUntil = root.AdmittedAt, root.AdmissionUntil
	if component != "domain" { // Terminal bookkeeping has its own bounded attempt after domain admission ends.
		in.AdmittedAt = in.CreatedAt
		in.AdmissionUntil = in.CreatedAt.Add(certificates.AdmissionLifetime)
	}
	o := certificateOperation{ID: in.ID, Kind: in.Kind, ActorID: in.ActorID, BatchID: in.BatchID, TaskID: in.TaskID, Epoch: in.Epoch, Hash: hashBytes(in.Request), Intent: certificateJSON(in), State: "prepared", CreatedAt: in.CreatedAt, AdmittedAt: in.AdmittedAt, AdmissionUntil: in.AdmissionUntil, PreparedUntil: in.PreparedUntil}
	extended := h
	extended.Operations = append(append([]certificateOperation{}, h.Operations...), o)
	if component == "domain" {
		_, err = certificateCapacityDomainOriginal(extended, o)
	} else {
		err = validateCertificateTerminalOriginal(extended, o)
	}
	if err != nil {
		return err
	}
	for _, r := range h.Counted.Reservations {
		if r.RootID == g.RootOperationID && r.ReservedOperations > 0 && (component == "arrival_fence" && r.State == "closed" || component != "arrival_fence" && r.State == "open") {
			return nil
		}
	}
	return certificates.ErrRecovery
}

func certificateCountedGraphIDs(g certificateCapacityGraph) []string {
	ids := make([]string, 0, len(g.Nodes)+1)
	for _, node := range g.Nodes {
		ids = append(ids, node.OriginalID)
	}
	return append(ids, certificateTaskID(g.RootOperationID, "operation", "command_fence"))
}

func certificateCountedGraphAvailable(h certificateHistory, g certificateCapacityGraph) error {
	used := map[string]bool{}
	for _, o := range h.Operations {
		used[o.ID] = true
		var in certificateIntent
		if certificateDecode(o.Intent, &in) != nil {
			return certificates.ErrRecovery
		}
		if in.CapacityGraph != nil {
			for _, id := range certificateCountedGraphIDs(*in.CapacityGraph) {
				used[id] = true
			}
		}
	}
	for _, id := range certificateCountedGraphIDs(g) {
		if used[id] {
			return certificates.ErrConflict
		}
		used[id] = true
	}
	return nil
}

func (s *CertificateStore) chargeCountedAt(ctx context.Context, tx pgx.Tx, h certificateHistory, o certificateOperation, in certificateIntent) error {
	root, component := o.ID, "domain"
	if in.CapacityGraph != nil {
		g := in.CapacityGraph
		if _, err := tx.Exec(ctx, `INSERT INTO app.certificate_capacity_reservations(root_operation_id,source_epoch,actor_id,channel,generation,graph_hash,total_operations,total_receipts,reserved_operations,reserved_receipts,state) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$7,$8,'open')`, o.ID, o.Epoch, o.ActorID, g.Channel, g.ChannelGeneration, hashBytes(certificateJSON(g)), g.TotalOperations, g.TotalReceipts); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.certificate_command_channels(actor_id,channel,generation,root_operation_id,state) VALUES($1,$2,$3,$4,'open') ON CONFLICT(actor_id,channel) DO UPDATE SET generation=EXCLUDED.generation,root_operation_id=EXCLUDED.root_operation_id,state='open' WHERE app.certificate_command_channels.state='fenced' AND app.certificate_command_channels.generation=EXCLUDED.generation-1`, o.ActorID, g.Channel, g.ChannelGeneration, o.ID); err != nil {
			return err
		}
	} else if in.CapacityV2 != nil {
		root, component = in.CapacityV2.RootID, in.CapacityV2.Component
	} else {
		return certificates.ErrRecovery
	}
	if _, err := tx.Exec(ctx, `INSERT INTO app.certificate_capacity_charges(operation_id,root_operation_id,node_id,kind,component,intent_hash,receipt_slots) VALUES($1,$2,$1,$3,$4,$5,2)`, o.ID, root, o.Kind, component, hashBytes(o.Intent)); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE app.certificate_capacity_reservations SET reserved_operations=reserved_operations-1,reserved_receipts=reserved_receipts-2 WHERE root_operation_id=$1 AND reserved_operations>0`, root)
	if err == nil && tag.RowsAffected() != 1 {
		return certificates.ErrRecovery
	}
	return err
}

var _ certificates.CommandRepository = (*CertificateStore)(nil)
