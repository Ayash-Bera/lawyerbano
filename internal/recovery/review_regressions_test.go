package recovery

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"testing"
	"time"
)

func TestRecoveryReviewControlOriginalIdentity(t *testing.T) {
	for _, change := range []string{"target", "time", "reason", "phase"} {
		t.Run(change, func(t *testing.T) {
			o, v, s, e := controlFixture(t)
			ctx := context.Background()
			head, err := o.Advance(ctx, e, e.StartedAt)
			if err != nil {
				t.Fatal(err)
			}
			e.Generation = 2
			e.Previous = head.Digest
			e.Mode = CheckpointActive
			e.CheckpointID = "59ac9a15-0c98-437c-8bd1-31a104341db2"
			e.CheckpointDigest = DigestBytes([]byte("snapshot"))
			switch change {
			case "target":
				e.Target = "another-target"
			case "time":
				e.StartedAt = e.StartedAt.Add(time.Minute)
				e.Deadline = e.Deadline.Add(time.Minute)
			case "reason":
				e.Reason = "different-intent"
			case "phase":
				e.Mode = Maintenance
			}
			before := s.creates
			if _, err = o.Advance(ctx, e, e.StartedAt); err == nil {
				t.Error("successor changed original operation")
			}
			if s.creates != before {
				t.Error("invalid successor was written")
			}
			e.Operator = o.operator
			e.KeyID = o.keyID
			p, _ := Canonical(e, MaxControlBytes)
			b, _ := Canonical(signedControl{e, ed25519.Sign(o.key, append([]byte("recovery-control/v1\x00"), p...))}, MaxControlBytes)
			s.data[controlEventKey(2)] = b
			s.data[controlHeadKey] = b
			if _, err = v.Current(ctx); err == nil {
				t.Error("signed invalid retained transition accepted")
			}
		})
	}
	o, v, _, e := controlFixture(t)
	ctx := context.Background()
	head, err := o.Advance(ctx, e, e.StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	e.Generation = 2
	e.Previous = head.Digest
	e.Mode = CheckpointActive
	e.CheckpointID = "59ac9a15-0c98-437c-8bd1-31a104341db2"
	e.CheckpointDigest = DigestBytes([]byte("snapshot"))
	if _, err = o.Advance(ctx, e, e.StartedAt); err != nil {
		t.Fatal("legitimate original transition", err)
	}
	if _, err = v.Current(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryReviewLegacyBoundary(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sequences []int64
		valid     bool
	}{{"interleaved", []int64{2, 0, 1}, false}, {"decreasing", []int64{2, 1}, false}, {"duplicate", []int64{1, 1}, false}, {"baseline_suffix", []int64{0, 0, 1, 2}, true}} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, m := snapshotFixture(t)
			ctx := context.Background()
			d, err := c.WriteChunk(ctx, m, 0, []byte("original cut"))
			if err != nil {
				t.Fatal(err)
			}
			m.Chunks = []ChunkDescriptor{d}
			for i, seq := range tc.sequences {
				m.Members = append(m.Members, Membership{Domain: Security, OperationID: fmt.Sprintf("59ac9a15-0c98-437c-8bd1-%012d", i+1), Kind: "profile", SourceEpoch: 1, Sequence: seq, Legacy: seq == 0, IntentDigest: DigestBytes([]byte("intent")), AppliedDigest: DigestBytes([]byte("receipt"))})
			}
			if (m.validate() == nil) != tc.valid {
				t.Error("manifest causal boundary")
			}
			if _, err = c.Publish(ctx, m); (err == nil) != tc.valid {
				t.Error("publish causal boundary", err)
			}
		})
	}
}

func TestRecoveryReviewProbeInlineAndOmittedGroups(t *testing.T) {
	schema, row := probeRow(t, []byte{1})
	row[3].Text = "probe_descriptor"
	row[4].Text = "selected_delivery"
	row[5].Text = "2"
	row[6].Text = "2"
	table := TableImage{Schema: schema, Rows: [][]Cell{row}}
	if table.Validate() != nil {
		t.Fatal("inline fixture must satisfy legacy row codec")
	}
	if ValidateProbeGroups([]TableImage{table}) == nil {
		t.Error("incomplete inline descriptor group accepted")
	}
	row[3].Text = "probe_header"
	row[4].Text = "header"
	row[5].Text = "1"
	row[6].Text = "1"
	if ValidateProbeGroups([]TableImage{{Schema: schema, Rows: [][]Cell{row}}}) == nil {
		t.Error("whole descriptor groups omitted after header")
	}
}
