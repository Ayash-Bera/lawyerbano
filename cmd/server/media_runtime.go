package main

import (
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
)

func newServerMediaRuntime(c config.Media, live *db.LiveStore) (*api.MediaOptions, error) {
	if live == nil {
		if c.Playback {
			return nil, media.ErrUnavailable
		}
		return nil, nil
	}
	store := db.NewMediaStore(live, db.MediaOptions{Environment: c.Environment, StreamAccountID: c.StreamAccountID, DiscoveryPlanning: c.DiscoveryPlanning})
	options := &api.MediaOptions{Repository: db.NewMediaRepository(store, db.MediaReadOptions{Available: true})}
	if !c.Playback {
		return options, nil
	}
	stream, err := media.NewStream(media.StreamConfig{AccountID: c.StreamAccountID, Environment: c.Environment, SourceOrigin: c.Signing.CustomerOrigin, APIToken: c.ReadToken}, nil, time.Now)
	if err != nil {
		return nil, err
	}
	publications := db.NewMediaPublications(store, stream)
	options.Repository = db.NewReleasedMediaRepository(store, publications)
	reads := db.NewMediaPlaybackReadStore(store, publications, db.MediaReadOptions{Available: true})
	repository, err := media.NewCurrentPlaybackRepository(media.CurrentPlaybackConfig{Available: true, Environment: c.Environment, StreamAccountID: c.StreamAccountID}, reads, time.Now)
	if err != nil {
		return nil, err
	}
	signer, err := media.NewStreamPlaybackSigner(c.Signing, time.Now)
	if err != nil {
		return nil, err
	}
	options.Playback, err = media.NewPlaybackService(media.PlaybackConfig{Available: true, CustomerOrigin: c.Signing.CustomerOrigin}, repository, signer, time.Now)
	if err != nil {
		return nil, err
	}
	options.CustomerOrigin, options.PlaybackAvailable, options.ChangesAvailable = c.Signing.CustomerOrigin, true, true
	return options, nil
}
