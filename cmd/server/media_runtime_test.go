package main

import (
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
)

func TestServerMediaPlanningDoesNotReleasePlayback(t *testing.T) {
	c := config.Media{DiscoveryPlanning: true, Environment: "test", StreamAccountID: "test-account"}
	options, err := newServerMediaRuntime(c, db.NewLiveStore(nil, nil, nil, nil, db.LiveOptions{}))
	if err != nil || options == nil || options.Playback != nil || options.PlaybackAvailable || options.ChangesAvailable || options.CustomerOrigin != "" {
		t.Fatal("discovery approval released playback", err)
	}
	c.Playback = true
	if _, err := newServerMediaRuntime(c, nil); err == nil {
		t.Fatal("missing live dependency accepted")
	}
	if _, err := newServerMediaRuntime(c, db.NewLiveStore(nil, nil, nil, nil, db.LiveOptions{})); err == nil {
		t.Fatal("incomplete signing configuration accepted")
	}
}
