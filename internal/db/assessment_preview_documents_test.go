package db_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
)

type previewDocumentResult struct {
	State    string                `json:"state"`
	Invoices []assessments.Invoice `json:"invoices"`
}

type previewDocumentRun struct {
	name, delivery string
	result         previewDocumentResult
}

type previewDocumentControl struct {
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	closed  bool
	active  *previewDocumentRun
	runs    map[string]*previewDocumentRun
	timeout time.Duration
	process func(context.Context, string, string) ([]assessments.Invoice, error)
}

func newPreviewDocumentControl(parent context.Context, timeout time.Duration, process func(context.Context, string, string) ([]assessments.Invoice, error)) *previewDocumentControl {
	ctx, cancel := context.WithCancel(parent)
	return &previewDocumentControl{ctx: ctx, cancel: cancel, timeout: timeout, process: process, runs: map[string]*previewDocumentRun{}}
}

func (c *previewDocumentControl) close() {
	c.mu.Lock()
	c.closed = true
	c.cancel()
	c.mu.Unlock()
	c.wg.Wait()
}

func (c *previewDocumentControl) serve(w http.ResponseWriter, r *http.Request, name string) {
	var input struct {
		Delivery string `json:"delivery"`
	}
	if r.Method == http.MethodPost && (json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input) != nil || (input.Delivery != "sent" && input.Delivery != "failed")) {
		http.Error(w, "Delivery mode required", 422)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		http.Error(w, "Document control stopped", 503)
		return
	}
	status := http.StatusOK
	var run *previewDocumentRun
	switch r.Method {
	case http.MethodPost:
		run = c.active
		if run != nil && (run.name != name || run.delivery != input.Delivery) {
			http.Error(w, "Document control busy", 409)
			return
		}
		if run == nil {
			run = &previewDocumentRun{name: name, delivery: input.Delivery, result: previewDocumentResult{State: "pending", Invoices: []assessments.Invoice{}}}
			c.active, c.runs[name] = run, run
			c.wg.Add(1)
			go c.execute(run)
		}
		status = http.StatusAccepted
	case http.MethodGet:
		run = c.runs[name]
		if run == nil {
			http.NotFound(w, r)
			return
		}
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(run.result)
}

func (c *previewDocumentControl) execute(run *previewDocumentRun) {
	defer c.wg.Done()
	ctx, cancel := context.WithTimeout(c.ctx, c.timeout)
	defer cancel()
	invoices, err := c.process(ctx, run.name, run.delivery)
	c.mu.Lock()
	defer c.mu.Unlock()
	run.result.State = "failed"
	if err == nil && ctx.Err() == nil {
		run.result.State, run.result.Invoices = "complete", invoices
	}
	c.active = nil
}
