package teaching

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestTeachingQuery(t *testing.T) {
	id := uuid.NewString()
	for _, tc := range []struct {
		q     Query
		valid bool
	}{
		{Query{Limit: 1}, true}, {Query{Limit: 50, After: id}, true},
		{Query{}, false}, {Query{Limit: -1}, false}, {Query{Limit: 51}, false},
		{Query{Limit: 20, After: uuid.Nil.String()}, false}, {Query{Limit: 20, After: strings.ToUpper(id)}, false},
		{Query{Limit: 20, After: "bad"}, false},
	} {
		if got := tc.q.Validate() == nil; got != tc.valid {
			t.Fatalf("%+v valid=%v", tc.q, got)
		}
	}
}
