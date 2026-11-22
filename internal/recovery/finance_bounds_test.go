package recovery

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestRecoveryFinancialJournalBounds(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			objects := &memoryObjects{objects: map[string][]byte{}}
			journal := testJournal(t, objects)
			journal.prefix = "finance/v1/"
			e := Evidence{OperationID: "a85d9161-56ac-48e4-9928-9092d31dcf9a", Kind: "report_result", Stage: stage}
			e.Body = []byte(`{"epoch":1,"data":"` + strings.Repeat("x", (128<<10)-len(`{"epoch":1,"data":""}`)) + `"}`)
			if len(e.Body) != 128<<10 || journal.Record(context.Background(), e) != nil {
				t.Fatal("exact evidence bound refused")
			}
			key := *objects.last.Key
			sealed := objects.objects[key]
			if len(sealed) > 256<<10 || bytes.Contains(sealed, []byte("report_result")) {
				t.Fatal("stored encryption or size bound")
			}
			if err := journal.Verify(context.Background(), 1, []Evidence{e}); err != nil {
				t.Fatal("exact original readback", err)
			}
			objects.objects[key] = append(bytes.Clone(sealed), bytes.Repeat([]byte(" "), (256<<10)-len(sealed))...)
			if err := journal.Verify(context.Background(), 1, []Evidence{e}); err != nil {
				t.Fatal("exact stored byte bound", err)
			}
			objects.objects[key] = append(objects.objects[key], ' ')
			if err := journal.Verify(context.Background(), 1, []Evidence{e}); !errors.Is(err, ErrHeld) {
				t.Fatal("oversize stored object accepted", err)
			}
			e.Body = append(e.Body, ' ')
			if err := journal.Record(context.Background(), e); !errors.Is(err, ErrConflict) {
				t.Fatal("oversize body accepted", err)
			}
		})
	}
}
