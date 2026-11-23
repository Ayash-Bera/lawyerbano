package attendance

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

const WorkKind = "attendance_page"

type WorkRepository interface {
	DeliveryDeadline(context.Context, jobs.Message) (time.Time, error)
	ProcessPage(context.Context, jobs.Message, live.AttendanceReportReader) error
}

type Worker struct {
	Repository WorkRepository
	Reports    live.AttendanceReportReader
}

func (w Worker) HandleWork(ctx context.Context, msg jobs.Message) error {
	if ctx == nil || w.Repository == nil || msg.Kind != WorkKind || msg.ID < 1 || msg.ReadCount < 1 || msg.ReadCount > MaxPageDeliveries || !validID(msg.OperationKey) {
		return jobs.ErrInvalidContract
	}
	deadline, err := w.Repository.DeliveryDeadline(ctx, msg)
	if err != nil {
		return err
	}
	if deadline.IsZero() || !deadline.After(time.Now()) || deadline.After(time.Now().Add(DeliveryTimeout)) {
		return ErrUnavailable
	}
	bounded, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	return w.Repository.ProcessPage(bounded, msg, w.Reports)
}
