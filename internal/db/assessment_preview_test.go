package db_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
)

func TestAssessmentPreview(t *testing.T) {
	addr := os.Getenv("TEST_ASSESSMENT_PREVIEW_ADDR")
	if addr == "" {
		t.Skip("explicit disposable preview not requested")
	}
	host, _, e := net.SplitHostPort(addr)
	if e != nil || host != "127.0.0.1" {
		t.Fatal("preview requires loopback")
	}
	origin := os.Getenv("TEST_ASSESSMENT_PREVIEW_ORIGIN")
	if !strings.HasPrefix(origin, "http://127.0.0.1:") && !strings.HasPrefix(origin, "http://localhost:") {
		t.Fatal("preview frontend must be loopback")
	}
	if os.Getenv("TEST_ASSESSMENT_PREVIEW_WORKBOOK_FILE") != "" && os.Getenv("TEST_ASSESSMENT_PREVIEW_WORKBOOK") != "1" {
		t.Fatal("private workbook input requires workbook preview mode")
	}
	var f assessmentFixture
	commercial := os.Getenv("TEST_ASSESSMENT_PREVIEW_COMMERCIAL") == "1"
	if commercial && (os.Getenv("TEST_ASSESSMENT_PREVIEW_WORKBOOK_FILE") != "" || os.Getenv("TEST_ASSESSMENT_PREVIEW_WORKBOOK") == "1" || os.Getenv("TEST_ASSESSMENT_PREVIEW_CASHFREE") == "1" || os.Getenv("TEST_ASSESSMENT_PREVIEW_PAID") == "1") {
		t.Fatal("commercial preview requires only its original fixture mode")
	}
	if commercial {
		f = newCommercialFixture(t)
	} else {
		f = newAssessmentFixture(t)
	}
	limiter := db.NewStore(f.pool, []byte("nonproduction-preview-rate-key-91"))
	handler := api.New(api.Options{Origins: []string{origin}, Ready: f.pool.Ping, Assessments: &api.AssessmentOptions{Repository: f.api, RateLimiter: limiter}})
	stop := make(chan struct{})
	if os.Getenv("TEST_ASSESSMENT_PREVIEW_PAID") == "1" {
		handler = assessmentPaidPreview(t, f, origin, addr, stop)
	}
	if os.Getenv("TEST_ASSESSMENT_PREVIEW_CASHFREE") == "1" {
		handler = assessmentCashfreePreview(t, f, origin, addr, stop)
	}
	if os.Getenv("TEST_ASSESSMENT_PREVIEW_WORKBOOK") == "1" {
		var content *quizQAContent
		if path := os.Getenv("TEST_ASSESSMENT_PREVIEW_WORKBOOK_FILE"); path != "" {
			if os.Getenv("APP_ENV") != "test" {
				t.Fatal("private workbook preview requires APP_ENV=test")
			}
			loaded, err := loadQuizQA(path, os.Getenv("TEST_ASSESSMENT_PREVIEW_WORKBOOK_SHA256"))
			if err != nil {
				t.Fatal(err)
			}
			content = &loaded
		}
		handler = assessmentCashfreePreviewContent(t, f, origin, addr, stop, true, content)
	}
	if commercial {
		c := documentrender.Config{RuntimePath: os.Getenv("DOCUMENTRENDER_TEST_RUNTIME"), SocketPath: os.Getenv("DOCUMENTRENDER_TEST_SOCKET"), ImageID: os.Getenv("DOCUMENTRENDER_TEST_IMAGE"), ManifestSHA256: os.Getenv("DOCUMENTRENDER_TEST_MANIFEST"), SessionID: os.Getenv("AO_SESSION_ID")}
		renderer, err := documentrender.New(c)
		if err != nil {
			t.Fatal("commercial preview requires explicit pinned local renderer", err)
		}
		handler = assessmentCommercialPreview(t, f, origin, addr, stop, renderer, c.ImageID, c.ManifestSHA256)
	}
	listener, e := net.Listen("tcp", addr)
	if e != nil {
		t.Fatal(e)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 60 * time.Second}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	fmt.Printf("NONPRODUCTION assessment preview http://%s offers %s %s\n", addr, f.offers[0].ID, f.offers[1].ID)
	fmt.Println("Real assessment routes and disposable Postgres. Fixture journal only, no production provider calls.")
	if os.Getenv("TEST_ASSESSMENT_PREVIEW_PAID") == "1" {
		fmt.Println("Paid preview enabled: local identity/payment fixtures only. Session navigation /__test/session/learner; metadata /__test/fixture. No live payment acceptance.")
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case e = <-done:
	case <-stop:
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		e = <-done
	}
	if e != nil && e != http.ErrServerClosed {
		t.Fatal(e)
	}
}
