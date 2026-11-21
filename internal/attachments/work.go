package attachments

import (
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"time"
)

type Work struct {
	Message             jobs.Message
	LeaseGeneration     int64
	LeaseUntil          time.Time
	OperationGeneration int64
	ExpectedRevision    uint64
	Budget              time.Duration
	Phase, State        string
	Upload              Upload
	Source              ObjectRef
	PreparedHash        string
	Completed           bool
	Parts               []Part
}

func (w Work) FreezePlan() FreezePlan {
	return FreezePlan{UploadID: w.Upload.ID, OperationID: w.Message.OperationKey, Generation: w.OperationGeneration, Source: w.Source, TargetKey: "frozen/" + w.Upload.ID + "/" + w.Message.OperationKey, SHA256: w.PreparedHash}
}
