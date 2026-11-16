package scheduling_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
)

func instant(value string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		panic(err)
	}
	return t
}

func TestOccupancy(t *testing.T) {
	for _, tt := range []struct {
		name, start, end, wantStart string
		invalid                     bool
	}{
		{"one minute", "2026-11-17T10:00:00Z", "2026-11-17T10:01:00Z", "2026-11-17T09:30:00Z", false},
		{"eight hours", "2026-11-17T10:00:00Z", "2026-11-17T18:00:00Z", "2026-11-17T09:30:00Z", false},
		{"previous year", "2027-01-01T00:15:00Z", "2027-01-01T01:00:00Z", "2026-12-31T23:45:00Z", false},
		{"zero start", "0001-01-01T00:00:00Z", "2026-11-17T11:00:00Z", "", true},
		{"zero end", "2026-11-17T10:00:00Z", "0001-01-01T00:00:00Z", "", true},
		{"empty", "2026-11-17T10:00:00Z", "2026-11-17T10:00:00Z", "", true},
		{"reversed", "2026-11-17T11:00:00Z", "2026-11-17T10:00:00Z", "", true},
		{"over eight hours", "2026-11-17T10:00:00Z", "2026-11-17T18:01:00Z", "", true},
		{"start seconds", "2026-11-17T10:00:01Z", "2026-11-17T11:00:00Z", "", true},
		{"end fraction", "2026-11-17T10:00:00Z", "2026-11-17T11:00:00.000000001Z", "", true},
		{"non UTC start", "2026-11-17T15:30:00+05:30", "2026-11-17T11:00:00Z", "", true},
		{"non UTC end", "2026-11-17T10:00:00Z", "2026-11-17T16:30:00+05:30", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			start, end, err := scheduling.Occupancy(scheduling.Proposal{StartsAt: instant(tt.start), EndsAt: instant(tt.end)})
			if tt.invalid {
				if err != live.ErrValidation || !start.IsZero() || !end.IsZero() {
					t.Fatalf("invalid occupancy = %v, %v, %v", start, end, err)
				}
				return
			}
			if err != nil || !start.Equal(instant(tt.wantStart)) || !end.Equal(instant(tt.end)) {
				t.Fatalf("occupancy = %v, %v, %v", start, end, err)
			}
		})
	}
}

func TestOverlapsHalfOpen(t *testing.T) {
	for _, tt := range []struct {
		name                       string
		aStart, aEnd, bStart, bEnd int
		want                       bool
	}{
		{"adjacent", 0, 60, 60, 120, false},
		{"gap", 0, 60, 61, 120, false},
		{"one minute overlap", 0, 60, 59, 120, true},
		{"contained", 0, 60, 10, 20, true},
		{"equal", 0, 60, 0, 60, true},
		{"empty", 0, 60, 20, 20, false},
		{"reversed", 0, 60, 30, 20, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := instant("2026-11-17T10:00:00Z")
			a, b := base.Add(time.Duration(tt.aStart)*time.Minute), base.Add(time.Duration(tt.aEnd)*time.Minute)
			c, d := base.Add(time.Duration(tt.bStart)*time.Minute), base.Add(time.Duration(tt.bEnd)*time.Minute)
			if got := scheduling.Overlaps(a, b, c, d); got != tt.want {
				t.Errorf("overlap = %v, want %v", got, tt.want)
			}
			if got := scheduling.Overlaps(c, d, a, b); got != tt.want {
				t.Errorf("reverse overlap = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPreparationCanConflictWithTeaching(t *testing.T) {
	aStart, aEnd, err := scheduling.Occupancy(scheduling.Proposal{
		StartsAt: instant("2026-11-17T10:00:00Z"), EndsAt: instant("2026-11-17T11:00:00Z"),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		start string
		want  bool
	}{
		{"2026-11-17T11:00:00Z", true},
		{"2026-11-17T11:29:00Z", true},
		{"2026-11-17T11:30:00Z", false},
	} {
		bStart, bEnd, err := scheduling.Occupancy(scheduling.Proposal{StartsAt: instant(tt.start), EndsAt: instant("2026-11-17T12:00:00Z")})
		if err != nil {
			t.Fatal(err)
		}
		if got := scheduling.Overlaps(aStart, aEnd, bStart, bEnd); got != tt.want {
			t.Errorf("next class at %s overlap = %v, want %v", tt.start, got, tt.want)
		}
	}
}

func TestEvaluateCapacity(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	for _, tt := range []struct {
		name            string
		purchased       *int
		students, staff int
		want            string
	}{
		{"unknown capacity", nil, 50, 2, "unknown"},
		{"staff included", intPointer(51), 50, 2, "insufficient"},
		{"exact capacity", intPointer(52), 50, 2, "ready"},
		{"above initial sizing", intPointer(300), 200, 5, "ready"},
		{"zero empty", intPointer(0), 0, 0, "ready"},
		{"zero occupied", intPointer(0), 0, 1, "insufficient"},
		{"negative capacity", intPointer(-1), 0, 0, "unknown"},
		{"negative students", intPointer(100), -1, 2, "unknown"},
		{"negative staff", intPointer(100), 50, -1, "unknown"},
		{"maximum exactly", intPointer(maxInt), maxInt - 1, 1, "ready"},
		{"sum overflows", intPointer(maxInt), maxInt, 1, "insufficient"},
		{"both maximum", intPointer(maxInt), maxInt, maxInt, "insufficient"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := scheduling.EvaluateCapacity(tt.purchased, tt.students, tt.staff)
			if got.Status != tt.want {
				t.Fatalf("status = %q, want %q", got.Status, tt.want)
			}
			if tt.purchased != nil && (got.Purchased == nil || *got.Purchased != *tt.purchased) {
				t.Error("purchased capacity changed")
			}
			if tt.students >= 0 && (got.EntitledStudents == nil || *got.EntitledStudents != tt.students) {
				t.Error("student count changed")
			}
			if got.StaffConnections != tt.staff {
				t.Error("staff count changed")
			}
		})
	}
}

func intPointer(v int) *int { return &v }

const (
	operationID  = "2f15174f-7700-4ae2-9bd6-a3962b744481"
	classID      = "9e86e441-d6b6-4340-8e0a-4f09f35f2d20"
	batchID      = "a720510b-ea32-4363-a914-062f7171ea4d"
	hostID       = "b7759c12-d208-4652-b049-fc499c701a11"
	instructorID = "6db985d7-b158-4bbc-bc97-dd31a2e6a8e0"
	substituteID = "5a7d81c4-0c8c-468c-9f50-ff2731126e82"
)

func validChange(kind string) scheduling.Change {
	c := scheduling.Change{
		OperationID: operationID, Kind: kind, ClassID: classID, ExpectedRevision: 7, Reason: "Schedule approved",
		Proposal: scheduling.Proposal{
			Title: "Evidence", StartsAt: instant("2026-11-17T10:00:00Z"), EndsAt: instant("2026-11-17T11:00:00Z"),
			HostAccountID: hostID, InstructorID: instructorID,
		},
	}
	switch kind {
	case "create":
		c.ClassID, c.ExpectedRevision, c.BatchID = "", 0, batchID
	case "cancel", "reconcile":
		c.Proposal = scheduling.Proposal{}
	case "substitute":
		c.Proposal = scheduling.Proposal{SubstituteID: stringPointer(substituteID)}
		c.EffectiveFrom, c.EffectiveUntil = instant("2026-11-17T09:30:00Z"), instant("2026-11-17T11:00:00Z")
	}
	return c
}

func stringPointer(v string) *string { return &v }

func TestValidateChangeKinds(t *testing.T) {
	for _, kind := range []string{"create", "reschedule", "cancel", "replace", "substitute", "reconcile"} {
		t.Run(kind, func(t *testing.T) {
			c := validChange(kind)
			if err := scheduling.ValidateChange(c); err != nil {
				t.Fatal(err)
			}
			c.Reason = ""
			if err := scheduling.ValidateChange(c); err != live.ErrValidation {
				t.Fatalf("missing reason = %v", err)
			}
			c = validChange(kind)
			c.ExpectedRevision++
			if kind != "create" {
				c.ExpectedRevision = 0
			}
			if err := scheduling.ValidateChange(c); err != live.ErrValidation {
				t.Fatalf("wrong revision = %v", err)
			}
		})
	}
}

func TestValidateChangeFields(t *testing.T) {
	for _, tt := range []struct {
		name  string
		edit  func(*scheduling.Change)
		valid bool
	}{
		{"minimum text", func(c *scheduling.Change) { c.Proposal.Title, c.Reason = "界", "abc" }, true},
		{"Unicode limits", func(c *scheduling.Change) {
			c.Proposal.Title, c.Reason = strings.Repeat("界", 200), strings.Repeat("界", 500)
		}, true},
		{"substitute supplied", func(c *scheduling.Change) { c.Proposal.SubstituteID = stringPointer(substituteID) }, true},
		{"unknown kind", func(c *scheduling.Change) { c.Kind = "update" }, false},
		{"create class already set", func(c *scheduling.Change) { c.ClassID = classID }, false},
		{"missing batch", func(c *scheduling.Change) { c.BatchID = "" }, false},
		{"title empty", func(c *scheduling.Change) { c.Proposal.Title = "" }, false},
		{"title whitespace", func(c *scheduling.Change) { c.Proposal.Title = "\t \u2003" }, false},
		{"title over limit", func(c *scheduling.Change) { c.Proposal.Title = strings.Repeat("界", 201) }, false},
		{"title NUL", func(c *scheduling.Change) { c.Proposal.Title = "a\x00b" }, false},
		{"title invalid UTF8", func(c *scheduling.Change) { c.Proposal.Title = "a\xffb" }, false},
		{"reason short", func(c *scheduling.Change) { c.Reason = "ab" }, false},
		{"reason over limit", func(c *scheduling.Change) { c.Reason = strings.Repeat("界", 501) }, false},
		{"reason whitespace", func(c *scheduling.Change) { c.Reason = "\u2003\u2003\u2003" }, false},
		{"reason NUL", func(c *scheduling.Change) { c.Reason = "a\x00b" }, false},
		{"reason invalid UTF8", func(c *scheduling.Change) { c.Reason = "a\xffb" }, false},
		{"same instructor and substitute", func(c *scheduling.Change) { c.Proposal.SubstituteID = stringPointer(instructorID) }, false},
		{"proposal missing", func(c *scheduling.Change) { c.Proposal = scheduling.Proposal{} }, false},
		{"zero start", func(c *scheduling.Change) { c.Proposal.StartsAt = time.Time{} }, false},
		{"start subminute", func(c *scheduling.Change) { c.Proposal.StartsAt = c.Proposal.StartsAt.Add(time.Second) }, false},
		{"end subminute", func(c *scheduling.Change) { c.Proposal.EndsAt = c.Proposal.EndsAt.Add(time.Nanosecond) }, false},
		{"duration over limit", func(c *scheduling.Change) { c.Proposal.EndsAt = c.Proposal.StartsAt.Add(8*time.Hour + time.Minute) }, false},
		{"unencodable date", func(c *scheduling.Change) {
			c.Proposal.StartsAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			c.Proposal.EndsAt = c.Proposal.StartsAt.Add(time.Hour)
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := validChange("create")
			tt.edit(&c)
			err := scheduling.ValidateChange(c)
			if (tt.valid && err != nil) || (!tt.valid && err != live.ErrValidation) {
				t.Fatalf("validation = %v, valid = %v", err, tt.valid)
			}
		})
	}
	for _, kind := range []string{"reschedule", "replace"} {
		c := validChange(kind)
		c.Proposal = scheduling.Proposal{}
		if err := scheduling.ValidateChange(c); err != live.ErrValidation {
			t.Errorf("%s missing proposal = %v", kind, err)
		}
	}
}

func TestValidateChangeCanonicalIDs(t *testing.T) {
	for _, field := range []struct {
		name string
		set  func(*scheduling.Change, string)
	}{
		{"operation", func(c *scheduling.Change, v string) { c.OperationID = v }},
		{"class", func(c *scheduling.Change, v string) { c.ClassID = v }},
		{"batch", func(c *scheduling.Change, v string) { c.BatchID = v }},
		{"host", func(c *scheduling.Change, v string) { c.Proposal.HostAccountID = v }},
		{"instructor", func(c *scheduling.Change, v string) { c.Proposal.InstructorID = v }},
		{"substitute", func(c *scheduling.Change, v string) { c.Proposal.SubstituteID = stringPointer(v) }},
	} {
		t.Run(field.name, func(t *testing.T) {
			for _, value := range []string{"", "invalid", "00000000-0000-0000-0000-000000000000", strings.ToUpper(operationID), strings.ReplaceAll(operationID, "-", ""), "{" + operationID + "}", "urn:uuid:" + operationID, " " + operationID} {
				c := validChange("reschedule")
				field.set(&c, value)
				want := error(live.ErrValidation)
				if field.name == "batch" && value == "" {
					want = nil
				}
				if err := scheduling.ValidateChange(c); err != want {
					t.Errorf("ID %q validation = %v, want %v", value, err, want)
				}
			}
		})
	}
}

func TestValidateSubstituteWindow(t *testing.T) {
	for _, tt := range []struct {
		name  string
		edit  func(*scheduling.Change)
		valid bool
	}{
		{"clear", func(c *scheduling.Change) { c.Proposal.SubstituteID = nil }, true},
		{"subminute interval", func(c *scheduling.Change) { c.EffectiveFrom = c.EffectiveFrom.Add(time.Second) }, true},
		{"zero from", func(c *scheduling.Change) { c.EffectiveFrom = time.Time{} }, false},
		{"zero until", func(c *scheduling.Change) { c.EffectiveUntil = time.Time{} }, false},
		{"empty", func(c *scheduling.Change) { c.EffectiveUntil = c.EffectiveFrom }, false},
		{"reversed", func(c *scheduling.Change) { c.EffectiveUntil = c.EffectiveFrom.Add(-time.Minute) }, false},
		{"empty substitute", func(c *scheduling.Change) { c.Proposal.SubstituteID = stringPointer("") }, false},
		{"malformed substitute", func(c *scheduling.Change) { c.Proposal.SubstituteID = stringPointer("bad") }, false},
		{"same as supplied primary", func(c *scheduling.Change) { c.Proposal.InstructorID = substituteID }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := validChange("substitute")
			tt.edit(&c)
			err := scheduling.ValidateChange(c)
			if (tt.valid && err != nil) || (!tt.valid && err != live.ErrValidation) {
				t.Fatalf("validation = %v, valid = %v", err, tt.valid)
			}
		})
	}
}

func TestValidateChangeCanonicalShape(t *testing.T) {
	for _, kind := range []string{"cancel", "reconcile", "substitute"} {
		for _, field := range []struct {
			name string
			set  func(*scheduling.Proposal)
		}{
			{"title", func(p *scheduling.Proposal) { p.Title = "Evidence" }},
			{"start", func(p *scheduling.Proposal) { p.StartsAt = instant("2026-11-17T10:00:00Z") }},
			{"end", func(p *scheduling.Proposal) { p.EndsAt = instant("2026-11-17T11:00:00Z") }},
			{"host", func(p *scheduling.Proposal) { p.HostAccountID = hostID }},
			{"instructor", func(p *scheduling.Proposal) { p.InstructorID = instructorID }},
			{"substitute", func(p *scheduling.Proposal) { p.SubstituteID = stringPointer(substituteID) }},
		} {
			if kind == "substitute" && field.name == "substitute" {
				continue
			}
			t.Run(kind+" unused "+field.name, func(t *testing.T) {
				c := validChange(kind)
				field.set(&c.Proposal)
				if err := scheduling.ValidateChange(c); err != live.ErrValidation {
					t.Fatalf("unused field = %v", err)
				}
			})
		}
	}
	for _, kind := range []string{"create", "reschedule", "replace", "cancel", "reconcile"} {
		for _, field := range []string{"from", "until"} {
			t.Run(kind+" unused effective "+field, func(t *testing.T) {
				c := validChange(kind)
				if field == "from" {
					c.EffectiveFrom = instant("2026-11-17T09:30:00Z")
				} else {
					c.EffectiveUntil = instant("2026-11-17T11:00:00Z")
				}
				if err := scheduling.ValidateChange(c); err != live.ErrValidation {
					t.Fatalf("unused interval = %v", err)
				}
			})
		}
	}
}

func TestValidateChangeRejectsOversizedPayload(t *testing.T) {
	for _, title := range []string{strings.Repeat("x", 16<<10), strings.Repeat("<", 3000), strings.Repeat("x", 1<<20)} {
		c := validChange("create")
		c.Proposal.Title = title
		if err := scheduling.ValidateChange(c); err != live.ErrValidation {
			t.Fatalf("oversized payload = %v", err)
		}
	}
}

func validHostChange() scheduling.HostChange {
	return scheduling.HostChange{AccountID: instructorID, ProviderUserID: "provider-owner", Label: "Teaching host", Enabled: true, Reason: "Host approved"}
}

func TestValidateHostChange(t *testing.T) {
	for _, tt := range []struct {
		name  string
		edit  func(*scheduling.HostChange)
		valid bool
	}{
		{"create", func(c *scheduling.HostChange) {}, true},
		{"update disabled", func(c *scheduling.HostChange) { c.ExpectedRevision = 3; c.Enabled = false }, true},
		{"text boundaries", func(c *scheduling.HostChange) {
			c.ProviderUserID = strings.Repeat("a", 256)
			c.Label = strings.Repeat("界", 120)
			c.Reason = strings.Repeat("界", 500)
		}, true},
		{"minimum label", func(c *scheduling.HostChange) { c.Label = "界" }, true},
		{"account missing", func(c *scheduling.HostChange) { c.AccountID = "" }, false},
		{"account zero", func(c *scheduling.HostChange) { c.AccountID = "00000000-0000-0000-0000-000000000000" }, false},
		{"account uppercase", func(c *scheduling.HostChange) { c.AccountID = strings.ToUpper(instructorID) }, false},
		{"provider missing", func(c *scheduling.HostChange) { c.ProviderUserID = "" }, false},
		{"provider over limit", func(c *scheduling.HostChange) { c.ProviderUserID = strings.Repeat("a", 257) }, false},
		{"provider interior whitespace", func(c *scheduling.HostChange) { c.ProviderUserID = "owner\tname" }, false},
		{"provider Unicode whitespace", func(c *scheduling.HostChange) { c.ProviderUserID = "owner\u2003name" }, false},
		{"provider NUL", func(c *scheduling.HostChange) { c.ProviderUserID = "owner\x00name" }, false},
		{"provider invalid UTF8", func(c *scheduling.HostChange) { c.ProviderUserID = "owner\xffname" }, false},
		{"label empty", func(c *scheduling.HostChange) { c.Label = "" }, false},
		{"label whitespace", func(c *scheduling.HostChange) { c.Label = "\u2003" }, false},
		{"label over limit", func(c *scheduling.HostChange) { c.Label = strings.Repeat("界", 121) }, false},
		{"label NUL", func(c *scheduling.HostChange) { c.Label = "host\x00" }, false},
		{"label invalid UTF8", func(c *scheduling.HostChange) { c.Label = "host\xff" }, false},
		{"reason missing", func(c *scheduling.HostChange) { c.Reason = "" }, false},
		{"reason short", func(c *scheduling.HostChange) { c.Reason = "ab" }, false},
		{"reason over limit", func(c *scheduling.HostChange) { c.Reason = strings.Repeat("界", 501) }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := validHostChange()
			tt.edit(&c)
			err := scheduling.ValidateHostChange(c)
			if (tt.valid && err != nil) || (!tt.valid && err != live.ErrValidation) {
				t.Fatalf("validation = %v, valid = %v", err, tt.valid)
			}
		})
	}
}
