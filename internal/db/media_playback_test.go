package db

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/google/uuid"
)

func TestMediaPlaybackRepositoryNoPublicationAuthority(t *testing.T) {
	session := identity.Session{ID: uuid.NewString()}
	session.Account.ID = uuid.NewString()
	r := NewMediaRepository(nil, MediaReadOptions{Available: true})
	request := media.PlaybackRequest{PartID: uuid.NewString(), ExpectedRevision: 1, ExpectedGeneration: 1}
	id := uuid.NewString()
	if work, err := r.AuthorizePlayback(context.Background(), session, id, request); !errors.Is(err, media.ErrUnavailable) || !reflect.DeepEqual(work, media.PlaybackWork{}) {
		t.Fatal("metadata availability manufactured publication authority", err)
	}
	work := media.PlaybackWork{RecordingID: id, PartID: request.PartID, SessionID: session.ID, Revision: 1, Generation: 1}
	if got, err := r.ConfirmPlayback(context.Background(), session, work); !errors.Is(err, media.ErrUnavailable) || !reflect.DeepEqual(got, media.PlaybackWork{}) {
		t.Fatal("caller playback work became a confirmed grant", err)
	}
}

func TestDisposableMediaMetadataCannotGrantDelivery(t *testing.T) {
	f, work, r := mediaMetadataFixture(t)
	id := work.Transfer.RecordingID
	request := media.PlaybackRequest{PartID: work.Transfer.PartID, ExpectedRevision: 1, ExpectedGeneration: 1}
	if got, err := r.AuthorizePlayback(f.ctx, f.session, id, request); !errors.Is(err, media.ErrUnavailable) || !reflect.DeepEqual(got, media.PlaybackWork{}) {
		t.Fatal("confirmed original inventory authorized playback", err)
	}
	claimed := media.PlaybackWork{RecordingID: id, PartID: request.PartID, SessionID: f.session.ID, Revision: 1, Generation: 1}
	if got, err := r.ConfirmPlayback(f.ctx, f.session, claimed); !errors.Is(err, media.ErrUnavailable) || !reflect.DeepEqual(got, media.PlaybackWork{}) {
		t.Fatal("caller supplied playback work acquired publication authority", err)
	}
	visible := true
	if op, err := r.Change(f.ctx, f.session, id, uuid.NewString(), media.ChangeRequest{Action: "visibility", ExpectedRevision: 1, Reason: "Synthetic publication refusal", Visible: &visible}); !errors.Is(err, media.ErrUnavailable) || op.OperationID != "" {
		t.Fatal("metadata implementation wrote a visibility receipt", err)
	}
	var actual bool
	if err := f.owner.QueryRow(f.ctx, "SELECT visible FROM app.media_recordings WHERE id=$1", id).Scan(&actual); err != nil || actual {
		t.Fatal("unavailable mutation changed visibility", err)
	}
}
