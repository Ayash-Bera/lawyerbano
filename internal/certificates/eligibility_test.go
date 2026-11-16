package certificates

import "testing"

func TestCertificateThresholds(t *testing.T) {
	for _, tc := range []struct {
		n, p, required int
		want           Status
	}{
		{0, 0, 0, NotQualifying}, {1, 0, 1, NotQualifying}, {1, 1, 1, Qualifying},
		{2, 1, 1, Qualifying}, {3, 1, 2, NotQualifying}, {3, 2, 2, Qualifying},
		{10, 4, 5, NotQualifying}, {10, 5, 5, Qualifying}, {20, 9, 9, Qualifying},
	} {
		b := Batch{ID: "batch", StudentID: "student", Finalized: true, Purchase: Purchase{BatchID: "batch", StudentID: "student"}}
		for i := 0; i < tc.n; i++ {
			outcome := AttendanceAbsent
			if i < tc.p {
				outcome = AttendancePresent
			}
			b.Classes = append(b.Classes, Class{LogicalID: string(rune('a' + i)), State: Held, Attendance: outcome})
		}
		got := Evaluate(b)
		if got.Status != tc.want || got.Required != tc.required || got.Total != tc.n || got.Present != tc.p {
			t.Errorf("N=%d P=%d: got %+v", tc.n, tc.p, got)
		}
	}
}

func TestCertificateHistoricalPurchaseAndFinalization(t *testing.T) {
	base := Batch{ID: "batch", StudentID: "student", Finalized: true, Purchase: Purchase{BatchID: "batch", StudentID: "student"}, Classes: []Class{{LogicalID: "one", State: Held, Attendance: AttendancePresent}}}
	for _, tc := range []struct {
		name   string
		change func(*Batch)
		want   Status
		total  int
	}{
		{"historical purchase sufficient without current access or marks", nil, Qualifying, 1},
		{"not finalized", func(b *Batch) { b.Finalized = false }, Pending, 1},
		{"missing purchase", func(b *Batch) { b.Purchase = Purchase{} }, NotQualifying, 1},
		{"wrong purchaser", func(b *Batch) { b.Purchase.StudentID = "other" }, NotQualifying, 1},
		{"wrong batch purchase", func(b *Batch) { b.Purchase.BatchID = "other" }, NotQualifying, 1},
		{"pending attendance", func(b *Batch) { b.Classes = []Class{{LogicalID: "one", State: Held, Attendance: AttendancePending}} }, Pending, 1},
		{"scheduled class remains", func(b *Batch) { b.Classes = append(b.Classes, Class{LogicalID: "two", State: Scheduled}) }, Pending, 1},
		{"live class remains", func(b *Batch) { b.Classes = append(b.Classes, Class{LogicalID: "two", State: Live}) }, Pending, 1},
		{"unresolved class remains", func(b *Batch) { b.Classes = append(b.Classes, Class{LogicalID: "two", State: Unresolved}) }, Pending, 1},
		{"canceled excluded", func(b *Batch) { b.Classes = append(b.Classes, Class{LogicalID: "two", State: Canceled}) }, Qualifying, 1},
		{"replacement same logical class counts once", func(b *Batch) { b.Classes = append(b.Classes, b.Classes[0]) }, Qualifying, 1},
		{"canceled attempt then held replacement", func(b *Batch) { b.Classes = append([]Class{{LogicalID: "one", State: Canceled}}, b.Classes...) }, Qualifying, 1},
		{"conflicting duplicate outcome", func(b *Batch) {
			b.Classes = append(b.Classes, Class{LogicalID: "one", State: Held, Attendance: AttendanceAbsent})
		}, Pending, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := base
			b.Classes = append([]Class(nil), base.Classes...)
			if tc.change != nil {
				tc.change(&b)
			}
			got := Evaluate(b)
			if got.Status != tc.want || got.Total != tc.total {
				t.Fatalf("got %+v, want %s total=%d", got, tc.want, tc.total)
			}
		})
	}
}
