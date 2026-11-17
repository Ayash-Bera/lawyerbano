package live

import (
	"io"
	"time"
)

type RecordingIdentity struct {
	AccountID, OwnerID, MeetingID, OccurrenceID, FileID string
}

type RecordingFile struct {
	Source               RecordingIdentity
	Layout, Type, Status string
	StartsAt, EndsAt     time.Time
	Size                 int64
	ObservedAt           time.Time
}

type RecordingWindow struct{ From, Until time.Time }

type RecordingPage struct {
	Files         []RecordingFile
	NextPageToken string `json:"-"`
	Total         *int
	Terminal      bool
	ObservedAt    time.Time
}

// The reader owns refreshed authorization; its caller receives no download URL.
type RecordingReader struct {
	Body                  io.ReadCloser `json:"-"`
	Source                RecordingIdentity
	Offset, Length, Total int64
	Validator             string
	ObservedAt            time.Time
}
