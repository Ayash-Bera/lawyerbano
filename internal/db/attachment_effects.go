package db

import (
	"context"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/jackc/pgx/v5"
)

func (s *AttachmentStore) workChange(ctx context.Context, work attachments.Work, apply func(context.Context, pgx.Tx, attachments.Work) error) error {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.ErrUnavailable
	}
	proof, err := s.workProof(ctx, work.Message.OperationKey)
	if err != nil {
		return err
	}
	return withAttachmentAuthorityErr(ctx, s.pool, &proof, true, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.workCurrentAt(ctx, tx, work, proof); err != nil {
			return err
		}
		current, err := readAttachmentWork(ctx, tx, work)
		if err != nil {
			return err
		}
		if err := apply(ctx, tx, current); err != nil {
			return err
		}
		// A fresh completion must retain the transfer window that authorized its start.
		requireTransfer := current.Phase != "scan" && current.State != "complete"
		if err := s.workAuthorityForTransferAt(ctx, tx, work.Message.OperationKey, proof, requireTransfer); err != nil {
			return err
		}
		return checkAttachmentWorkDelivery(ctx, tx, work)
	})
}

func (s *AttachmentStore) MarkCall(ctx context.Context, work attachments.Work) error {
	return s.workChange(ctx, work, func(ctx context.Context, tx pgx.Tx, w attachments.Work) error {
		if w.State != "running" || (w.Phase != "initiate" && w.Phase != "complete") {
			return attachments.ErrConflict
		}
		_, err := tx.Exec(ctx, "UPDATE app.attachment_work SET state='uncertain',reason='provider_call_in_progress' WHERE id=$1", w.Message.OperationKey)
		return err
	})
}

func (s *AttachmentStore) FinishInitiation(ctx context.Context, work attachments.Work, multipart string) error {
	if multipart == "" || len(multipart) > 1024 || strings.ContainsAny(multipart, "\r\n\x00") {
		return attachments.ErrValidation
	}
	return s.workChange(ctx, work, func(ctx context.Context, tx pgx.Tx, w attachments.Work) error {
		if w.Phase != "initiate" {
			return attachments.ErrConflict
		}
		if w.State == "complete" {
			if w.Upload.MultipartID != multipart {
				return attachments.ErrConflict
			}
			return finishAttachmentWork(ctx, tx, w)
		}
		if w.State != "uncertain" || w.Upload.State != "initiated" || w.Upload.Revision != w.ExpectedRevision || w.Upload.MultipartID != "" {
			return attachments.ErrConflict
		}
		tag, err := tx.Exec(ctx, "UPDATE app.attachment_uploads SET state='uploading',multipart_id=$2,revision=revision+1 WHERE id=$1 AND revision=$3", w.Upload.ID, multipart, w.ExpectedRevision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return attachments.ErrConflict
		}
		if _, err = tx.Exec(ctx, "UPDATE app.attachment_work SET state='complete',reason='' WHERE id=$1", w.Message.OperationKey); err != nil {
			return err
		}
		return finishAttachmentWork(ctx, tx, w)
	})
}

func finishAttachmentWork(ctx context.Context, tx pgx.Tx, w attachments.Work) error {
	var completed bool
	if err := tx.QueryRow(ctx, "SELECT app.finish_attachment_delivery($1,$2,$3,$4)", w.Message.ID, w.Message.ReadCount, w.Message.OperationKey, w.LeaseGeneration).Scan(&completed); err != nil {
		return err
	}
	if !completed {
		return attachments.ErrLeaseLost
	}
	return nil
}

func (s *AttachmentStore) FinishWork(ctx context.Context, w attachments.Work) error {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.ErrUnavailable
	}
	if w.State == "held" && w.Completed {
		proof, err := s.workProof(ctx, w.Message.OperationKey)
		if err != nil {
			return err
		}
		return withAttachmentAuthorityErr(ctx, s.pool, &proof, true, func(ctx context.Context, tx pgx.Tx) error {
			return s.terminalWorkCurrentAt(ctx, tx, w, proof)
		})
	}
	return s.workChange(ctx, w, func(ctx context.Context, tx pgx.Tx, current attachments.Work) error {
		if current.State != "complete" {
			return attachments.ErrConflict
		}
		return finishAttachmentWork(ctx, tx, current)
	})
}

var _ attachments.Repository = (*AttachmentStore)(nil)
