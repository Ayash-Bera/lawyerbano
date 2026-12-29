package recovery

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"time"
)

type ControlMode string

const (
	Maintenance      ControlMode = "maintenance"
	CheckpointActive ControlMode = "checkpoint_active_held"
	controlHeadKey               = "current/head.json"
)

func controlEventKey(g int64) string { return fmt.Sprintf("events/%020d.json", g) }

type Head struct {
	Generation int64  `json:"generation"`
	Digest     string `json:"digest"`
}
type ControlEvent struct {
	Version          int         `json:"version"`
	Binding          Binding     `json:"binding"`
	Generation       int64       `json:"generation"`
	Previous         string      `json:"previous"`
	OperationID      string      `json:"operation_id"`
	Target           string      `json:"target"`
	Mode             ControlMode `json:"mode"`
	CheckpointID     string      `json:"checkpoint_id"`
	CheckpointDigest string      `json:"checkpoint_digest"`
	Reason           string      `json:"reason"`
	Scopes           []Domain    `json:"scopes"`
	Operator         string      `json:"operator"`
	KeyID            string      `json:"key_id"`
	StartedAt        time.Time   `json:"started_at"`
	Deadline         time.Time   `json:"deadline"`
}

func (e ControlEvent) validate() error {
	if (e.Version != 1 && e.Version != 2) || e.Binding.Validate() != nil || e.Generation < 1 || e.Generation > MaxControlEvents || !validID(e.OperationID) || !journalName.MatchString(e.Target) || !journalName.MatchString(e.Reason) || !journalName.MatchString(e.Operator) || !journalName.MatchString(e.KeyID) || e.StartedAt.IsZero() || e.Deadline.Sub(e.StartedAt) != OperationBudget {
		return ErrHeld
	}
	if (e.Generation == 1 && e.Previous != "") || (e.Generation > 1 && !validDigest(e.Previous)) {
		return ErrHeld
	}
	if e.Mode != Maintenance && e.Mode != CheckpointActive {
		return ErrHeld
	}
	if (e.CheckpointID == "") != (e.CheckpointDigest == "") || (e.CheckpointID != "" && (!validID(e.CheckpointID) || !validDigest(e.CheckpointDigest))) || (e.Mode == CheckpointActive && e.CheckpointID == "") {
		return ErrHeld
	}
	want := []Domain{Security, Finance, Live}
	if e.Version == 2 {
		want = append(want, Certificate)
	}
	if !slices.Equal(e.Scopes, want) {
		return ErrHeld
	}
	return nil
}

type signedControl struct {
	Event     ControlEvent `json:"event"`
	Signature []byte       `json:"signature"`
}
type VerifiedControl struct {
	Head  Head
	Event ControlEvent
}

type ControlVerifier struct {
	reader  ObjectReader
	binding Binding
	keys    map[string]ed25519.PublicKey
	minimum Head
}

func NewControlVerifier(r ObjectReader, b Binding, keys map[string]ed25519.PublicKey, minimum Head) (*ControlVerifier, error) {
	if r == nil || b.Validate() != nil || len(keys) == 0 || len(keys) > 8 || minimum.Generation < 0 || minimum.Generation > MaxControlEvents || (minimum.Generation > 0 && !validDigest(minimum.Digest)) || (minimum.Generation == 0 && minimum.Digest != "") {
		return nil, ErrHeld
	}
	copyKeys := map[string]ed25519.PublicKey{}
	for id, k := range keys {
		if !journalName.MatchString(id) || len(k) != ed25519.PublicKeySize {
			return nil, ErrHeld
		}
		copyKeys[id] = bytes.Clone(k)
	}
	return &ControlVerifier{reader: r, binding: b, keys: copyKeys, minimum: minimum}, nil
}
func (v *ControlVerifier) verify(b []byte) (signedControl, error) {
	var s signedControl
	if v == nil || DecodeCanonical(b, &s, MaxControlBytes) != nil || s.Event.validate() != nil || s.Event.Binding != v.binding {
		return s, ErrHeld
	}
	k := v.keys[s.Event.KeyID]
	payload, err := Canonical(s.Event, MaxControlBytes)
	if err != nil || len(k) != ed25519.PublicKeySize || !ed25519.Verify(k, append([]byte("recovery-control/v1\x00"), payload...), s.Signature) {
		return s, ErrHeld
	}
	return s, nil
}
func validControlProgress(history []ControlEvent, next ControlEvent) error {
	var original *ControlEvent
	for i := range history {
		if history[i].OperationID == next.OperationID {
			original = &history[i]
			break
		}
	}
	if original == nil {
		if next.Mode != Maintenance {
			return ErrHeld
		}
		return nil
	}
	last := history[len(history)-1]
	if last.OperationID != next.OperationID || last.Mode != Maintenance || next.Mode != CheckpointActive ||
		next.Binding != original.Binding || next.Target != original.Target || next.Version != original.Version || next.Reason != original.Reason || next.Operator != original.Operator || next.KeyID != original.KeyID ||
		!next.StartedAt.Equal(original.StartedAt) || !next.Deadline.Equal(original.Deadline) || !slices.Equal(next.Scopes, original.Scopes) ||
		(original.CheckpointID != "" && (next.CheckpointID != original.CheckpointID || next.CheckpointDigest != original.CheckpointDigest)) {
		return ErrHeld
	}
	return nil
}

func (v *ControlVerifier) retainedHistory(ctx context.Context, head, pending []byte) ([]ControlEvent, error) {
	generation := int64(0)
	if len(head) > 0 {
		s, err := v.verify(head)
		if err != nil {
			return nil, err
		}
		generation = s.Event.Generation
	}
	items, err := v.reader.List(ctx, "events/", MaxControlEvents)
	if err != nil || (len(items) != int(generation) && (len(pending) == 0 || len(items) != int(generation)+1)) {
		return nil, errors.Join(ErrHeld, err)
	}
	prev := ""
	history := []ControlEvent{}
	for i, item := range items {
		g := int64(i + 1)
		if item.Key != controlEventKey(g) || item.Bytes < 1 || item.Bytes > MaxControlBytes {
			return nil, ErrHeld
		}
		b, _, e := v.reader.Get(ctx, item.Key, MaxControlBytes)
		if e != nil || int64(len(b)) != item.Bytes {
			return nil, errors.Join(ErrHeld, e)
		}
		if g == generation+1 {
			if !bytes.Equal(b, pending) {
				return nil, ErrConflict
			}
			continue
		}
		entry, e := v.verify(b)
		if e != nil || entry.Event.Generation != g || entry.Event.Previous != prev || validControlProgress(history, entry.Event) != nil {
			return nil, ErrHeld
		}
		history = append(history, entry.Event)
		prev = DigestBytes(b)
		if g == v.minimum.Generation && prev != v.minimum.Digest {
			return nil, ErrHeld
		}
		if g == generation && !bytes.Equal(b, head) {
			return nil, ErrHeld
		}
	}
	if generation < v.minimum.Generation {
		return nil, ErrHeld
	}
	return history, nil
}
func (v *ControlVerifier) Current(parent context.Context) (VerifiedControl, error) {
	var out VerifiedControl
	if v == nil {
		return out, ErrHeld
	}
	ctx, cancel := context.WithTimeout(parent, ObjectBudget)
	defer cancel()
	head, _, err := v.reader.Get(ctx, controlHeadKey, MaxControlBytes)
	if err != nil {
		return out, errors.Join(ErrHeld, err)
	}
	history, err := v.retainedHistory(ctx, head, nil)
	if err != nil || len(history) == 0 {
		return out, errors.Join(ErrHeld, err)
	}
	// A concurrent advance cannot authorize the older view.
	again, _, err := v.reader.Get(ctx, controlHeadKey, MaxControlBytes)
	if err != nil || !bytes.Equal(head, again) {
		return out, ErrHeld
	}
	event := history[len(history)-1]
	return VerifiedControl{Head: Head{event.Generation, DigestBytes(head)}, Event: event}, nil
}

type ControlOperator struct {
	verifier        *ControlVerifier
	writer          ControlWriter
	keyID, operator string
	key             ed25519.PrivateKey
}

// Retained authenticates a historical hold through the current retained control chain.
func (v *ControlVerifier) Retained(ctx context.Context, head Head) (ControlEvent, error) {
	if v == nil || head.Generation < 1 || head.Generation > MaxControlEvents || !validDigest(head.Digest) {
		return ControlEvent{}, ErrHeld
	}
	current, err := v.Current(ctx)
	if err != nil || current.Head.Generation < head.Generation {
		return ControlEvent{}, ErrHeld
	}
	b, _, err := v.reader.Get(ctx, controlEventKey(head.Generation), MaxControlBytes)
	if err != nil || DigestBytes(b) != head.Digest {
		return ControlEvent{}, ErrHeld
	}
	signed, err := v.verify(b)
	if err != nil || signed.Event.Generation != head.Generation {
		return ControlEvent{}, ErrHeld
	}
	again, err := v.Current(ctx)
	if err != nil || again.Head != current.Head {
		return ControlEvent{}, ErrHeld
	}
	return signed.Event, nil
}

func NewControlOperator(v *ControlVerifier, w ControlWriter, keyID string, key ed25519.PrivateKey, operator string) (*ControlOperator, error) {
	if v == nil || w == nil || !journalName.MatchString(operator) || len(key) != ed25519.PrivateKeySize || !bytes.Equal(key.Public().(ed25519.PublicKey), v.keys[keyID]) {
		return nil, ErrHeld
	}
	return &ControlOperator{v, w, keyID, operator, bytes.Clone(key)}, nil
}
func (o *ControlOperator) Advance(parent context.Context, e ControlEvent, now time.Time) (Head, error) {
	if o == nil {
		return Head{}, ErrHeld
	}
	e.Operator = o.operator
	e.KeyID = o.keyID
	if e.validate() != nil || e.Binding != o.verifier.binding || now.Before(e.StartedAt) || !now.Before(e.Deadline) {
		return Head{}, ErrHeld
	}
	ctx, cancel := context.WithTimeout(parent, e.Deadline.Sub(now))
	defer cancel()
	payload, err := Canonical(e, MaxControlBytes)
	if err != nil {
		return Head{}, err
	}
	want, err := Canonical(signedControl{e, ed25519.Sign(o.key, append([]byte("recovery-control/v1\x00"), payload...))}, MaxControlBytes)
	if err != nil {
		return Head{}, err
	}
	head := Head{e.Generation, DigestBytes(want)}
	current, etag, readErr := o.verifier.reader.Get(ctx, controlHeadKey, MaxControlBytes)
	if readErr == nil {
		s, err := o.verifier.verify(current)
		if err != nil {
			return Head{}, err
		}
		if s.Event.Generation == e.Generation {
			if !bytes.Equal(current, want) {
				return Head{}, ErrConflict
			}
			verified, err := o.verifier.Current(ctx)
			return verified.Head, err
		}
		if s.Event.Generation != e.Generation-1 || DigestBytes(current) != e.Previous {
			return Head{}, ErrConflict
		}
		if s.Event.Generation < o.verifier.minimum.Generation {
			return Head{}, ErrHeld
		}
	} else if !errors.Is(readErr, ErrObjectMissing) || e.Generation != 1 || o.verifier.minimum.Generation != 0 {
		return Head{}, errors.Join(ErrHeld, readErr)
	}
	history, err := o.verifier.retainedHistory(ctx, current, want)
	if err != nil || validControlProgress(history, e) != nil {
		return Head{}, errors.Join(ErrHeld, err)
	}
	key := controlEventKey(e.Generation)
	old, _, oldErr := o.verifier.reader.Get(ctx, key, MaxControlBytes)
	if oldErr == nil {
		if !bytes.Equal(old, want) {
			return Head{}, ErrConflict
		}
	} else {
		if !errors.Is(oldErr, ErrObjectMissing) {
			return Head{}, oldErr
		}
		if err = createVerified(ctx, o.verifier.reader, o.writer, key, want, MaxControlBytes); err != nil {
			return Head{}, err
		}
	}
	writeCtx, stop := context.WithTimeout(ctx, ObjectBudget)
	writeErr := o.writer.CompareAndSwap(writeCtx, controlHeadKey, etag, want)
	stop()
	if err = fullReadback(ctx, o.verifier.reader, controlHeadKey, want, MaxControlBytes); err != nil {
		return Head{}, errors.Join(err, writeErr)
	}
	verified, err := o.verifier.Current(ctx)
	if err != nil || verified.Head != head {
		return Head{}, errors.Join(ErrHeld, err)
	}
	return head, nil
}
