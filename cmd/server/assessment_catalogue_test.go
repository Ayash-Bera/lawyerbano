package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/jackc/pgx/v5"
)

func TestAssessmentServerProcess(t *testing.T) {
	if os.Getenv("TEST_ASSESSMENT_SERVER_PROCESS") == "1" {
		main()
	}
}

func TestAssessmentServerProviderFreeCatalogue(t *testing.T) {
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	for _, raw := range []string{ownerURL, runtimeURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/lawyerbano_test" {
			t.Fatal("requires owned disposable database")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	if err := db.Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { owner.Close(context.Background()) })
	execSQL := func(t *testing.T, query string) {
		t.Helper()
		if _, err := owner.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	var held bool
	if err := owner.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&held); err != nil || !held {
		t.Fatal("fixture must start held", held, err)
	}
	proxiedURL, disconnect := assessmentDatabaseProxy(t, runtimeURL)
	address, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strings.Split(address.Addr().String(), ":")[1]
	address.Close()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAssessmentServerProcess$", "-test.count=1")
	command.Dir = t.TempDir()
	command.Env = []string{"TEST_ASSESSMENT_SERVER_PROCESS=1", "APP_ENV=test", "PORT=" + port,
		"DATABASE_URL=" + proxiedURL, "MIGRATION_DATABASE_URL=" + ownerURL,
		"ALLOWED_ORIGINS=http://localhost:3000", "RATE_LIMIT_HMAC_KEY=" + strings.Repeat("01", 32)}
	var logs bytes.Buffer
	command.Stdout, command.Stderr = &logs, &logs
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	t.Cleanup(func() {
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("server exit: %v: %s", err, logs.String())
			}
		case <-time.After(10 * time.Second):
			_ = command.Process.Kill()
			<-done
			t.Error("server did not shut down")
		}
	})
	client := &http.Client{Timeout: 20 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	base := "http://127.0.0.1:" + port
	ready := false
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		response, err := client.Get(base + "/health/ready")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == 200 {
				ready = true
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		t.Fatal("real server did not become ready")
	}
	request := func(t *testing.T, method, path string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", "http://localhost:3000")
		req.Header.Set("Content-Type", "application/json")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(method, path, err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status {
			t.Fatalf("%s %s: status=%d body=%s error=%v", method, path, response.StatusCode, body, err)
		}
		if response.Header.Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
			t.Fatal("CORS changed")
		}
		if strings.Contains(path, "assessment-") && (response.Header.Get("Cache-Control") != "private, no-store" || response.Header.Get("X-Content-Type-Options") != "nosniff" || response.Header.Get("Referrer-Policy") != "no-referrer") {
			t.Fatal("assessment security headers changed")
		}
		return body
	}
	empty := func(t *testing.T) {
		t.Helper()
		body := request(t, "GET", "/v1/assessment-offers", 200)
		var result struct {
			Data struct {
				Offers json.RawMessage `json:"offers"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &result) != nil || string(result.Data.Offers) != "[]" {
			t.Fatal("not an empty offer array", string(body))
		}
	}
	empty(t)
	t.Run("held and private routes unchanged", func(t *testing.T) {
		id := "00000000-0000-4000-8000-000000000001"
		for _, path := range []string{"/v1/assessment-offers/" + id, "/v1/assessment-offers/" + id + "/choices", "/v1/assessment-attempts/" + id, "/v1/assessment-orders/" + id, "/v1/me/assessment-entitlements", "/v1/me/assessment-certificates", "/v1/assessment-certificates/" + id + "/download", "/v1/assessment-certificates/" + id + "/verification"} {
			request(t, "GET", path, 503)
		}
		for _, path := range []string{"/v1/assessment-attempts", "/v1/assessment-attempts/" + id + "/submit", "/v1/assessment-attempts/" + id + "/bind", "/v1/assessment-orders", "/v1/assessment-orders/" + id + "/verify", "/v1/assessment-orders/" + id + "/reconcile", "/v1/assessment-offers/" + id + "/certificate", "/v1/staff/assessment-drafts", "/v1/staff/assessment-publications", "/v1/staff/assessment-orders/" + id + "/revoke"} {
			request(t, "POST", path, 503)
		}
		request(t, "PUT", "/v1/assessment-attempts/"+id+"/answers", 503)
		var capabilities struct {
			Data map[string]bool `json:"data"`
		}
		if json.Unmarshal(request(t, "GET", "/v1/capabilities", 200), &capabilities) != nil {
			t.Fatal("capabilities response")
		}
		for _, capability := range []string{"authentication", "purchases", "checkout", "certificates"} {
			if capabilities.Data[capability] {
				t.Fatal("unexpected activation", capability)
			}
		}
		if err := owner.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&held); err != nil || !held {
			t.Fatal("recovery hold changed", held, err)
		}
	})
	tables := []string{"assessment_banks", "assessment_offers", "assessment_choices", "assessment_publications", "assessment_attempts", "assessment_orders", "assessment_order_items", "assessment_certificates", "assessment_revocations", "financial_operations"}
	for _, table := range tables {
		t.Run("missing SELECT "+table, func(t *testing.T) {
			execSQL(t, "REVOKE SELECT ON app."+table+" FROM lawyerbano_runtime")
			defer execSQL(t, "GRANT SELECT ON app."+table+" TO lawyerbano_runtime")
			request(t, "GET", "/v1/assessment-offers", 503)
		})
		t.Run("hidden RLS "+table, func(t *testing.T) {
			policy := "assessment_backend"
			if table == "financial_operations" {
				policy = "financial_backend"
			}
			execSQL(t, "ALTER POLICY "+policy+" ON app."+table+" USING(false)")
			defer execSQL(t, "ALTER POLICY "+policy+" ON app."+table+" USING(true)")
			request(t, "GET", "/v1/assessment-offers", 503)
		})
	}
	empty(t)
	t.Run("retained intent and unpublished state", func(t *testing.T) {
		execSQL(t, `INSERT INTO app.financial_operations(id,kind,epoch,request_hash,intent_body)
 VALUES('00000000-0000-4000-8000-000000000001','assessment_draft',1,decode(repeat('00',32),'hex'),convert_to('{}','UTF8'))`)
		defer execSQL(t, "TRUNCATE app.financial_operations CASCADE")
		request(t, "GET", "/v1/assessment-offers", 503)
		execSQL(t, `INSERT INTO app.assessment_banks(id,subject_id,version,body,operation_id)
 VALUES('00000000-0000-4000-8000-000000000002','00000000-0000-4000-8000-000000000003',1,'{}','00000000-0000-4000-8000-000000000001')`)
		request(t, "GET", "/v1/assessment-offers", 503)
		execSQL(t, `INSERT INTO app.assessment_publications(kind,resource_id,published,approval_ref,operation_id)
 VALUES('offer','00000000-0000-4000-8000-000000000004',true,'NONPRODUCTION invalid publication fixture','00000000-0000-4000-8000-000000000001')`)
		request(t, "GET", "/v1/assessment-offers", 503)
		execSQL(t, "CREATE POLICY catalogue_hidden ON app.assessment_publications AS RESTRICTIVE FOR SELECT TO lawyerbano_runtime USING(false)")
		defer execSQL(t, "DROP POLICY catalogue_hidden ON app.assessment_publications")
		request(t, "GET", "/v1/assessment-offers", 503)
	})
	empty(t)
	t.Run("rate limiter remains required", func(t *testing.T) {
		execSQL(t, "REVOKE INSERT ON app.rate_windows FROM lawyerbano_runtime")
		defer execSQL(t, "GRANT INSERT ON app.rate_windows TO lawyerbano_runtime")
		request(t, "GET", "/v1/assessment-offers", 503)
	})
	empty(t)
	t.Run("database unavailable", func(t *testing.T) { disconnect(); request(t, "GET", "/v1/assessment-offers", 503) })
}

func assessmentDatabaseProxy(t *testing.T, raw string) (string, func()) {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	target := u.Host
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u.Host = listener.Addr().String()
	var mu sync.Mutex
	var sockets []net.Conn
	var stopped bool
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.DialTimeout("tcp", target, 2*time.Second)
			if err != nil {
				client.Close()
				continue
			}
			mu.Lock()
			if stopped {
				mu.Unlock()
				client.Close()
				upstream.Close()
				return
			}
			sockets = append(sockets, client, upstream)
			mu.Unlock()
			workers.Add(2)
			go func() {
				defer workers.Done()
				defer client.Close()
				defer upstream.Close()
				_, _ = io.Copy(upstream, client)
			}()
			go func() {
				defer workers.Done()
				defer client.Close()
				defer upstream.Close()
				_, _ = io.Copy(client, upstream)
			}()
		}
	}()
	stop := func() {
		mu.Lock()
		stopped = true
		listener.Close()
		for _, conn := range sockets {
			conn.Close()
		}
		mu.Unlock()
		workers.Wait()
	}
	t.Cleanup(stop)
	return u.String(), stop
}
