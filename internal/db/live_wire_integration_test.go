package db_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"
)

const liveWireOrigin = "https://lawyerbano-replay.invalid"

func liveWireNow() time.Time { return time.Now().UTC() }

var _ api.LiveRepository = (*db.LiveRepository)(nil)

var liveWireCases = map[string]string{
	"hosts_populated_200": "liveHosts", "host_unchecked_200": "liveHost", "host_ready_200": "liveHost",
	"classes_staff_populated_200": "liveClasses", "admin_classes_readonly_200": "liveClasses", "class_staff_detail_200": "liveClass",
	"class_effects_closed_200": "liveClass", "classes_student_populated_200": "liveClasses", "class_instructor_detail_200": "liveClass",
	"host_create_201": "saveLiveHost", "host_update_200": "saveLiveHost", "host_readiness_200": "checkLiveHost",
	"class_create_confirmed_201": "createClass", "class_create_same_key_201": "createClass", "class_payload_conflict_409": "createClass",
	"class_reschedule_pending_202": "changeClass", "class_reschedule_recovered_200": "changeClass", "class_revision_conflict_409": "changeClass",
	"class_replace_confirmed_200": "changeClass", "class_substitute_confirmed_200": "changeClass", "class_cancel_confirmed_200": "changeClass", "class_reconcile_confirmed_200": "changeClass",
	"operation_pending_200": "liveOperation", "operation_confirmed_200": "liveOperation", "operation_rejected_200": "liveOperation",
	"permit_issue_student_201": "issueLivePermit", "permit_issue_host_201": "issueLivePermit", "permit_issue_substitute_201": "issueLivePermit",
	"permit_issue_pending_503": "issueLivePermit", "permit_issue_denied_403": "issueLivePermit", "permit_issue_consumed_409": "issueLivePermit", "permit_issue_expired_410": "issueLivePermit",
	"permit_get_pending_200": "livePermit", "permit_get_issued_200": "livePermit", "permit_get_consumed_200": "livePermit", "permit_get_expired_200": "livePermit", "permit_get_denied_200": "livePermit",
	"permit_redeem_student_200": "redeemLivePermit", "permit_redeem_host_200": "redeemLivePermit", "permit_redeem_substitute_200": "redeemLivePermit",
	"permit_redeem_replay_409": "redeemLivePermit", "permit_redeem_unready_503": "redeemLivePermit",
	"teaching_start_200": "changeTeaching", "teaching_pause_200": "changeTeaching", "teaching_resume_200": "changeTeaching", "teaching_end_200": "changeTeaching",
	"activity_populated_200": "liveActivity", "removal_request_200": "requestLiveRemoval", "removal_authorize_200": "authorizeLiveRemoval",
	"removal_evidence_200": "recordLiveRemoval", "removal_evidence_same_key_200": "recordLiveRemoval",
	"admin_class_write_403": "createClass", "student_start_403": "issueLivePermit", "instructor_staff_list_403": "liveClasses",
	"permit_foreign_owner_404": "livePermit", "permit_redeem_revoked_403": "redeemLivePermit", "csrf_denied_403": "createClass", "origin_denied_403": "createClass",
}

type liveWireRecord struct {
	ID                string              `json:"id"`
	Method            string              `json:"method"`
	Path              string              `json:"path"`
	Status            int                 `json:"status"`
	Body              string              `json:"body"`
	Headers           map[string]string   `json:"headers"`
	RequestBody       string              `json:"request_body"`
	RequestBodySHA256 string              `json:"request_body_sha256"`
	RequestHeaders    map[string]string   `json:"request_headers"`
	Actor             string              `json:"actor"`
	Consumer          financeWireConsumer `json:"consumer"`
	Expect            financeWireExpect   `json:"expect"`
}

type liveWireBundle struct {
	FormatVersion  int              `json:"format_version"`
	ProducerCommit string           `json:"producer_commit"`
	CaptureCommand string           `json:"capture_command"`
	Synthetic      bool             `json:"synthetic"`
	Cases          []liveWireRecord `json:"cases"`
}

func TestLiveWireRejectsIncompleteInventory(t *testing.T) {
	if len(liveWireCases) != 58 {
		t.Fatal("required inventory changed")
	}
	for _, cases := range [][]liveWireRecord{nil, {}, {{ID: "hosts_populated_200"}}, {{ID: "unknown_200"}}, {{ID: "hosts_populated_200"}, {ID: "hosts_populated_200"}}} {
		b := liveWireBundle{FormatVersion: 1, Synthetic: true, Cases: cases}
		path := filepath.Join(t.TempDir(), "capture.json")
		if err := b.write(path); err == nil {
			t.Error("incomplete capture accepted")
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("incomplete capture produced output")
		}
	}
}

func TestLiveWireCaptureRequiresCompleteRun(t *testing.T) {
	for _, mode := range []string{"neither_database", "only_runtime", "only_owner", "partial_selection", "partial_without_capture"} {
		t.Run(mode, func(t *testing.T) {
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "capture.json")
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			pattern := "^TestDisposableLiveWireCapture$"
			partial := mode == "partial_selection" || mode == "partial_without_capture"
			if partial {
				pattern += "/^unselected$"
			}
			command := exec.CommandContext(ctx, "fish", "--no-config", "-c", `exec "$argv[1]" -test.run "$argv[2]" -test.count=1`, "--", binary, pattern)
			for _, value := range os.Environ() {
				if !strings.HasPrefix(value, "TEST_DATABASE_URL=") && !strings.HasPrefix(value, "TEST_MIGRATION_DATABASE_URL=") && !strings.HasPrefix(value, "LIVE_WIRE_CAPTURE=") && !strings.HasPrefix(value, "LIVE_WIRE_CAPTURE_COMMAND=") {
					command.Env = append(command.Env, value)
				}
			}
			if mode != "partial_without_capture" {
				command.Env = append(command.Env, "LIVE_WIRE_CAPTURE="+path, "LIVE_WIRE_CAPTURE_COMMAND=synthetic incomplete subprocess")
			}
			if mode == "only_runtime" || partial {
				command.Env = append(command.Env, "TEST_DATABASE_URL=postgres://unused@127.0.0.1:1/lawyerbano_test?sslmode=disable")
			}
			if mode == "only_owner" || partial {
				command.Env = append(command.Env, "TEST_MIGRATION_DATABASE_URL=postgres://unused@127.0.0.1:1/lawyerbano_test?sslmode=disable")
			}
			out, err := command.CombinedOutput()
			if mode == "partial_without_capture" {
				if err != nil || ctx.Err() != nil || !bytes.Contains(out, []byte("PASS")) {
					t.Fatal("diagnostic selection incorrectly required a complete capture")
				}
			} else if err == nil || ctx.Err() != nil || !bytes.Contains(out, []byte("capture missing required case")) {
				t.Fatal("incomplete subprocess did not fail the completeness gate", mode)
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("incomplete subprocess produced output")
			}
		})
	}
}

func TestLiveWireRejectsWrongScenario(t *testing.T) {
	for _, tc := range []struct{ id, data string }{
		{"permit_get_pending_200", `{"status":"issued"}`},
		{"operation_rejected_200", `{"status":"confirmed"}`},
		{"host_ready_200", `{"status":"unchecked"}`},
		{"activity_populated_200", `{"boundaries":[],"participants":[{}],"incidents":[{}]}`},
		{"admin_classes_readonly_200", `{"classes":[{"allowed_actions":{"join":true}}]}`},
		{"permit_redeem_student_200", `{"role":"host","registration_status":"not_required","registrant_token":null,"zak":"synthetic"}`},
	} {
		t.Run(tc.id, func(t *testing.T) {
			request := uuid.NewString()
			c := liveWireRecord{ID: tc.id, Method: http.MethodGet, Path: "/v1/synthetic", Status: 200, Body: `{"request_id":"` + request + `","data":` + tc.data + `}`, Headers: map[string]string{"content-type": "application/json", "cache-control": "private, no-store", "x-request-id": request}, RequestHeaders: map[string]string{}, Actor: "synthetic-control", Consumer: financeWireConsumer{liveWireCases[tc.id], []any{}}, Expect: financeWireExpect{Kind: "success", Status: 200}}
			if c.Consumer.Method == "redeemLivePermit" {
				c.Method, c.RequestBody = http.MethodPost, "{}"
			}
			c.RequestBodySHA256 = liveWireDigest(c.RequestBody)
			if liveWireValidateRecord(c) == nil {
				t.Fatal("scenario label accepted contradictory evidence")
			}
		})
	}
}

func TestLiveWireCORSResponseContract(t *testing.T) {
	requestID := uuid.NewString()
	for _, tc := range []struct {
		name, id, code, cache, origin string
		valid                         bool
	}{
		{"early origin rejection", "origin_denied_403", "origin_forbidden", "no-store", "https://foreign.invalid", true},
		{"wrong origin code", "origin_denied_403", "forbidden", "no-store", "https://foreign.invalid", false},
		{"rewritten origin cache", "origin_denied_403", "origin_forbidden", "private, no-store", "https://foreign.invalid", false},
		{"missing origin cache", "origin_denied_403", "origin_forbidden", "", "https://foreign.invalid", false},
		{"allowed origin", "origin_denied_403", "origin_forbidden", "no-store", liveWireOrigin, false},
		{"missing origin", "origin_denied_403", "origin_forbidden", "no-store", "", false},
		{"other origin", "origin_denied_403", "origin_forbidden", "no-store", "https://other.invalid", false},
		{"private route control", "csrf_denied_403", "forbidden", "private, no-store", liveWireOrigin, true},
		{"private route borrowed exception", "csrf_denied_403", "origin_forbidden", "no-store", liveWireOrigin, false},
		{"private route missing private", "csrf_denied_403", "forbidden", "no-store", liveWireOrigin, false},
		{"private route wrong code", "csrf_denied_403", "origin_forbidden", "private, no-store", liveWireOrigin, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := liveWireRecord{ID: tc.id, Method: http.MethodPost, Path: "/v1/staff/batches/" + uuid.NewString() + "/classes", Status: 403,
				Body:        `{"request_id":"` + requestID + `","error":{"code":"` + tc.code + `","message":"Synthetic rejection"}}`,
				Headers:     map[string]string{"content-type": "application/json", "cache-control": tc.cache, "x-request-id": requestID},
				RequestBody: "{}", RequestBodySHA256: liveWireDigest("{}"), RequestHeaders: map[string]string{"content-type": "application/json"},
				Actor: "synthetic-control", Consumer: financeWireConsumer{"createClass", []any{}}, Expect: financeWireExpect{Kind: "error", Code: tc.code, Status: 403}}
			if tc.origin != "" {
				c.RequestHeaders["origin"] = tc.origin
			}
			if (liveWireValidateRecord(c) == nil) != tc.valid {
				t.Fatal("CORS response exception boundary changed")
			}
		})
	}
}

func TestLiveWirePrivateDestination(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(parent, "capture.json")
	if _, err := liveWireDestination(fresh); err != nil {
		t.Fatal("private fresh destination rejected", err)
	}
	if err := os.WriteFile(fresh, []byte("existing private evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	digest := liveWireDigest("existing private evidence")
	if _, err := liveWireDestination(fresh); err == nil {
		t.Fatal("existing destination accepted")
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"relative.json", "/var/tmp/capture.json", parent + "/../capture.json", filepath.Join(link, "capture.json")} {
		if _, err := liveWireDestination(path); err == nil {
			t.Fatal("unsafe destination accepted")
		}
	}
	public := filepath.Join(parent, "public")
	if err := os.Mkdir(public, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(public, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := liveWireDestination(filepath.Join(public, "capture.json")); err == nil {
		t.Fatal("nonprivate directory accepted")
	}
	raw, err := os.ReadFile(fresh)
	if err != nil || liveWireDigest(string(raw)) != digest {
		t.Fatal("existing evidence changed")
	}
}

func TestDisposableLiveWireCapture(t *testing.T) {
	b := liveWireBundle{FormatVersion: 1, Synthetic: true, Cases: []liveWireRecord{}}
	b.CaptureCommand = os.Getenv("LIVE_WIRE_CAPTURE_COMMAND")
	if os.Getenv("LIVE_WIRE_CAPTURE") != "" {
		b.ProducerCommit, _ = liveWireSource()
	}
	if os.Getenv("TEST_DATABASE_URL") == "" || os.Getenv("TEST_MIGRATION_DATABASE_URL") == "" {
		if os.Getenv("LIVE_WIRE_CAPTURE") == "" {
			t.Skip("disposable database required")
		}
	} else {
		t.Run("metadata_hosts", b.metadataHosts)
		t.Run("schedule_changes", b.scheduleChanges)
		t.Run("student_permit", b.studentPermit)
		t.Run("staff_permits", b.staffPermits)
		t.Run("pending_denied", b.pendingDenied)
		t.Run("expired_permit", b.expiredPermit)
		t.Run("revoked_redemption", b.revokedRedemption)
		t.Run("activity_removal", b.activityRemoval)
	}
	if t.Failed() {
		return
	}
	if path := os.Getenv("LIVE_WIRE_CAPTURE"); path != "" {
		if err := b.write(path); err != nil {
			t.Fatal(err)
		}
	}
}

func liveWireDigest(raw string) string {
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

func liveWireID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func liveWireSource() (string, error) {
	status, err := exec.Command("fish", "--no-config", "-c", "git status --porcelain=v1 --untracked-files=all").Output()
	if err != nil || len(status) != 0 {
		return "", errors.New("capture requires clean saved source")
	}
	head, err := exec.Command("fish", "--no-config", "-c", "git rev-parse HEAD").Output()
	value := strings.TrimSpace(string(head))
	if err != nil || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(value) {
		return "", errors.New("capture producer identity unavailable")
	}
	return value, nil
}

func (b *liveWireBundle) validate() error {
	seen := map[string]bool{}
	for _, c := range b.Cases {
		if _, ok := liveWireCases[c.ID]; !ok || seen[c.ID] {
			return errors.New("capture contains unknown or duplicate case")
		}
		seen[c.ID] = true
	}
	for id := range liveWireCases {
		if !seen[id] {
			return fmt.Errorf("capture missing required case: %s", id)
		}
	}
	for _, c := range b.Cases {
		if err := liveWireValidateRecord(c); err != nil {
			return fmt.Errorf("capture case %s: %w", c.ID, err)
		}
	}
	return b.validatePairs()
}

func liveWireValidateRecord(c liveWireRecord) error {
	invalid := errors.New("invalid raw capture record")
	want, ok := liveWireCases[c.ID]
	if !ok || c.Consumer.Method != want || len(c.ID) < 3 {
		return invalid
	}
	status, err := strconv.Atoi(c.ID[len(c.ID)-3:])
	if err != nil || c.Status != status {
		return invalid
	}
	method := http.MethodPost
	switch want {
	case "liveHosts", "liveHost", "liveClasses", "liveClass", "liveOperation", "livePermit", "liveActivity":
		method = http.MethodGet
	}
	u, err := url.Parse(c.Path)
	if err != nil || c.Method != method || !strings.HasPrefix(c.Path, "/v1/") || len(c.Path) > 4096 || u.IsAbs() || u.Host != "" || u.Fragment != "" || u.User != nil || u.RequestURI() != c.Path {
		return invalid
	}
	if len(c.RequestBody) > 16<<10 || !utf8.ValidString(c.RequestBody) || c.RequestBodySHA256 != liveWireDigest(c.RequestBody) {
		return invalid
	}
	if method == http.MethodGet {
		if c.RequestBody != "" {
			return invalid
		}
	} else {
		var object map[string]json.RawMessage
		if json.Unmarshal([]byte(c.RequestBody), &object) != nil || object == nil {
			return invalid
		}
	}
	for key, value := range c.RequestHeaders {
		if key != "content-type" && key != "x-csrf-token" && key != "idempotency-key" && key != "origin" || len(value) > 4096 || strings.ContainsAny(value, "\r\n\x00") {
			return invalid
		}
	}
	if c.RequestHeaders == nil || c.Headers == nil || len(c.Headers) != 3 || c.Headers["content-type"] != "application/json" || !liveWireID(c.Headers["x-request-id"]) {
		return invalid
	}
	cache := strings.ReplaceAll(c.Headers["cache-control"], " ", "")
	if c.ID == "origin_denied_403" {
		if c.Headers["cache-control"] != "no-store" || c.RequestHeaders["origin"] != "https://foreign.invalid" {
			return invalid
		}
	} else if !strings.Contains(","+cache+",", ",private,") || !strings.Contains(","+cache+",", ",no-store,") {
		return invalid
	}
	if len(c.Body) > 256<<10 || want == "redeemLivePermit" && len(c.Body) > 64<<10 || !utf8.ValidString(c.Body) || !json.Valid([]byte(c.Body)) {
		return invalid
	}
	var envelope struct {
		RequestID string          `json:"request_id"`
		Data      json.RawMessage `json:"data"`
		Error     *struct {
			Code    string            `json:"code"`
			Message string            `json:"message"`
			Fields  map[string]string `json:"fields"`
		} `json:"error"`
	}
	decoder := json.NewDecoder(strings.NewReader(c.Body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&envelope) != nil || envelope.RequestID != c.Headers["x-request-id"] {
		return invalid
	}
	if c.Expect.Kind == "success" {
		if c.Status >= 300 || envelope.Error != nil || len(envelope.Data) == 0 || string(envelope.Data) == "null" || c.Expect.Code != "" {
			return invalid
		}
	} else if c.Expect.Kind == "error" {
		if c.Status < 400 || envelope.Error == nil || len(envelope.Data) != 0 || !regexp.MustCompile(`^[a-z][a-z0-9_]{0,127}$`).MatchString(envelope.Error.Code) || c.Expect.Code != "" && c.Expect.Code != envelope.Error.Code {
			return invalid
		}
	} else {
		return invalid
	}
	if c.Expect.Status != 0 && c.Expect.Status != c.Status || strings.TrimSpace(c.Actor) == "" || len(c.Actor) > 256 || strings.ContainsFunc(c.Actor, func(r rune) bool { return r < 32 || r == 127 }) {
		return invalid
	}
	args, err := json.Marshal(c.Consumer.Args)
	if err != nil || c.Consumer.Args == nil || len(c.Consumer.Args) > 8 || len(args) > 32<<10 {
		return invalid
	}
	return liveWireScenario(c, envelope.Data)
}

func liveWireScenario(c liveWireRecord, raw json.RawMessage) error {
	invalid := errors.New("capture scenario evidence invalid")
	codes := map[string]string{
		"class_payload_conflict_409": "operation_conflict", "class_revision_conflict_409": "operation_conflict",
		"permit_issue_pending_503": "recovery_unavailable", "permit_issue_denied_403": "forbidden",
		"permit_issue_consumed_409": "permit_consumed", "permit_issue_expired_410": "permit_expired",
		"permit_redeem_replay_409": "permit_consumed", "permit_redeem_unready_503": "registration_pending",
		"admin_class_write_403": "forbidden", "student_start_403": "forbidden", "instructor_staff_list_403": "forbidden",
		"permit_foreign_owner_404": "not_found", "permit_redeem_revoked_403": "forbidden", "csrf_denied_403": "forbidden", "origin_denied_403": "origin_forbidden",
	}
	if c.Status >= 400 {
		if codes[c.ID] == "" || c.Expect.Code != codes[c.ID] {
			return invalid
		}
		return nil
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(raw, &data) != nil || data == nil {
		return invalid
	}
	text := func(key string) string { var s string; _ = json.Unmarshal(data[key], &s); return s }
	state := ""
	switch {
	case strings.HasPrefix(c.ID, "permit_get_"):
		state = strings.TrimSuffix(strings.TrimPrefix(c.ID, "permit_get_"), "_200")
	case strings.HasPrefix(c.ID, "permit_issue_"):
		state = "issued"
	case strings.HasPrefix(c.ID, "operation_"):
		state = strings.TrimSuffix(strings.TrimPrefix(c.ID, "operation_"), "_200")
	case c.ID == "host_ready_200":
		state = "ready"
	case c.ID == "host_unchecked_200":
		state = "unchecked"
	case c.Consumer.Method == "createClass" || c.Consumer.Method == "changeClass" || c.Consumer.Method == "changeTeaching" || c.Consumer.Method == "requestLiveRemoval" || c.Consumer.Method == "recordLiveRemoval" || c.Consumer.Method == "saveLiveHost" || c.Consumer.Method == "checkLiveHost":
		state = "confirmed"
	}
	if c.ID == "class_reschedule_pending_202" {
		state = "pending"
	}
	if state != "" && text("status") != state {
		return invalid
	}
	if c.Consumer.Method == "issueLivePermit" || c.Consumer.Method == "livePermit" {
		var p live.Permit
		if json.Unmarshal(raw, &p) != nil || !liveWireID(p.ID) || !liveWireID(p.ClassID) || p.ClassRevision == 0 || p.ExpiresAt.IsZero() {
			return invalid
		}
		purpose := "join"
		if c.ID == "permit_issue_host_201" || c.ID == "permit_issue_substitute_201" {
			purpose = "start"
		}
		if p.Purpose != purpose {
			return invalid
		}
	}
	if c.Consumer.Method == "redeemLivePermit" {
		var v live.JoinCredentials
		if json.Unmarshal(raw, &v) != nil || !liveWireID(v.ClassID) || v.ClassRevision == 0 || v.Signature == "" || v.ExpiresAt.IsZero() {
			return invalid
		}
		if c.ID == "permit_redeem_student_200" {
			if v.Role != "student" || v.RegistrationStatus != "approved" || v.ZAK != nil || v.RegistrantToken == nil || *v.RegistrantToken == "" {
				return invalid
			}
		} else if v.Role != "host" || v.RegistrationStatus != "not_required" || v.RegistrantToken != nil || v.ZAK == nil || *v.ZAK == "" {
			return invalid
		}
	}
	var arrays []string
	switch c.ID {
	case "activity_populated_200":
		arrays = []string{"boundaries", "participants", "incidents"}
	case "hosts_populated_200":
		arrays = []string{"hosts"}
	case "classes_staff_populated_200", "admin_classes_readonly_200", "classes_student_populated_200":
		arrays = []string{"classes"}
	}
	for _, key := range arrays {
		var rows []json.RawMessage
		if json.Unmarshal(data[key], &rows) != nil || len(rows) == 0 {
			return invalid
		}
	}
	closed := func(row json.RawMessage) bool {
		var value struct {
			Actions map[string]bool `json:"allowed_actions"`
		}
		if json.Unmarshal(row, &value) != nil || len(value.Actions) != 8 {
			return false
		}
		for _, name := range []string{"reschedule", "cancel", "replace", "substitute", "reconcile", "join", "start", "teach"} {
			v, ok := value.Actions[name]
			if !ok || v {
				return false
			}
		}
		return true
	}
	if c.ID == "class_effects_closed_200" && !closed(raw) {
		return invalid
	}
	if c.ID == "admin_classes_readonly_200" {
		var rows []json.RawMessage
		_ = json.Unmarshal(data["classes"], &rows)
		for _, row := range rows {
			if !closed(row) {
				return invalid
			}
		}
	}
	return nil
}

func liveWireJSONEqual(a, b []byte) bool {
	decode := func(raw []byte) (any, error) {
		var v any
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		err := d.Decode(&v)
		return v, err
	}
	x, e := decode(a)
	y, f := decode(b)
	return e == nil && f == nil && reflect.DeepEqual(x, y)
}

func (b *liveWireBundle) validatePairs() error {
	byID := map[string]liveWireRecord{}
	for _, c := range b.Cases {
		byID[c.ID] = c
	}
	for _, pair := range [][2]string{{"class_create_confirmed_201", "class_create_same_key_201"}, {"class_create_confirmed_201", "class_payload_conflict_409"}, {"class_reschedule_pending_202", "class_reschedule_recovered_200"}, {"removal_evidence_200", "removal_evidence_same_key_200"}, {"permit_redeem_student_200", "permit_redeem_replay_409"}} {
		a, ok := byID[pair[0]]
		c, found := byID[pair[1]]
		if !ok || !found {
			return errors.New("capture replay pair missing")
		}
		conflict := c.ID == "class_payload_conflict_409"
		args := func(v liveWireRecord) []byte {
			x := append([]any{}, v.Consumer.Args...)
			if conflict && len(x) > 2 {
				x[2] = nil
			}
			raw, _ := json.Marshal(x)
			return raw
		}
		if a.Actor != c.Actor || a.Method != c.Method || a.Path != c.Path || a.Consumer.Method != c.Consumer.Method || !reflect.DeepEqual(a.RequestHeaders, c.RequestHeaders) || !liveWireJSONEqual(args(a), args(c)) || liveWireJSONEqual([]byte(a.RequestBody), []byte(c.RequestBody)) == conflict {
			return errors.New("capture replay identity changed")
		}
		if a.Status < 400 && c.Status < 400 {
			var first, second struct {
				Data map[string]json.RawMessage `json:"data"`
			}
			if json.Unmarshal([]byte(a.Body), &first) != nil || json.Unmarshal([]byte(c.Body), &second) != nil {
				return errors.New("capture replay body invalid")
			}
			for _, key := range []string{"operation_id", "kind", "resource_kind", "resource_id"} {
				if len(first.Data[key]) != 0 && string(first.Data[key]) != "null" && !bytes.Equal(first.Data[key], second.Data[key]) {
					return errors.New("capture replay receipt changed")
				}
			}
		}
	}
	return nil
}

func liveWireDestination(path string) (string, error) {
	invalid := errors.New("capture requires a fresh canonical private /tmp destination")
	if !regexp.MustCompile(`^/tmp/[a-zA-Z0-9._/-]+$`).MatchString(path) || filepath.Clean(path) != path {
		return "", invalid
	}
	parent := filepath.Dir(path)
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return "", invalid
	}
	info, err := os.Stat(parent)
	if err != nil || !info.IsDir() || parent != "/tmp" && info.Mode().Perm()&0077 != 0 {
		return "", invalid
	}
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		return "", invalid
	}
	return parent, nil
}

func (b *liveWireBundle) write(path string) error {
	if err := b.validate(); err != nil {
		return err
	}
	if b.FormatVersion != 1 || !b.Synthetic || strings.TrimSpace(b.CaptureCommand) == "" || len(b.CaptureCommand) > 4096 || strings.ContainsRune(b.CaptureCommand, 0) || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(b.ProducerCommit) {
		return errors.New("capture provenance invalid")
	}
	head, err := liveWireSource()
	if err != nil {
		return err
	}
	if head != b.ProducerCommit {
		return errors.New("capture producer changed during run")
	}
	parent, err := liveWireDestination(path)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(b)
	if err != nil || len(payload)+1 > 8<<20 {
		return errors.New("capture bundle exceeds its byte budget")
	}
	file, err := os.CreateTemp(parent, ".live-wire-*")
	if err != nil {
		return errors.New("capture private temporary file unavailable")
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(append(payload, '\n'))
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return errors.New("capture temporary write failed")
	}
	// The kernel rejects an intervening destination without exposing a partial file.
	if err = unix.Renameat2(unix.AT_FDCWD, file.Name(), unix.AT_FDCWD, path, unix.RENAME_NOREPLACE); err != nil {
		return errors.New("capture atomic publication failed")
	}
	return nil
}

func (b *liveWireBundle) capture(t *testing.T, router http.Handler, session identity.Session, actor, id, path, key string, body any, consumer financeWireConsumer, code string, overrides map[string]string) json.RawMessage {
	t.Helper()
	if consumer.Args == nil {
		consumer.Args = []any{}
	}
	status, err := strconv.Atoi(id[len(id)-3:])
	if err != nil {
		t.Fatal("invalid capture case identity")
	}
	method := http.MethodGet
	var payload []byte
	if body != nil {
		method = http.MethodPost
		payload, err = json.Marshal(body)
		if err != nil {
			t.Fatal("capture request encoding failed")
		}
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(payload))
	r.AddCookie(&http.Cookie{Name: "lb_session", Value: "wire-local-" + session.ID})
	r.Header.Set("Accept", "application/json")
	r.Header.Set("Origin", liveWireOrigin)
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", session.CSRFToken)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	for k, v := range overrides {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("capture %s status %d, expected %d", id, w.Code, status)
	}
	c := liveWireRecord{ID: id, Method: method, Path: path, Status: w.Code, Body: w.Body.String(), Headers: map[string]string{}, RequestBody: string(payload), RequestBodySHA256: liveWireDigest(string(payload)), RequestHeaders: map[string]string{}, Actor: actor, Consumer: consumer, Expect: financeWireExpect{Kind: "success", Status: status}}
	for _, name := range []string{"content-type", "cache-control", "x-request-id"} {
		c.Headers[name] = w.Header().Get(name)
	}
	for _, name := range []string{"content-type", "x-csrf-token", "idempotency-key", "origin"} {
		if value, ok := r.Header[http.CanonicalHeaderKey(name)]; ok {
			if len(value) != 1 {
				t.Fatal("capture request contains duplicate transport metadata")
			}
			c.RequestHeaders[name] = value[0]
		}
	}
	if code != "" {
		c.Expect.Kind, c.Expect.Code = "error", code
	}
	if err = liveWireValidateRecord(c); err != nil {
		t.Fatal("invalid producer response for case", id)
	}
	for _, prior := range b.Cases {
		if prior.ID == id {
			t.Fatal("duplicate capture case", id)
		}
	}
	b.Cases = append(b.Cases, c)
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(w.Body.Bytes(), &envelope) != nil {
		t.Fatal("capture response decoding failed")
	}
	return envelope.Data
}

type liveWireZoom struct {
	mu          sync.Mutex
	users       map[string]string
	meetings    map[string]map[string]any
	registrants map[string]map[string]map[string]any
	calls       []string
	next        int64
	beforeRead  func(string)
}

func TestLiveWireLocalProviderFixture(t *testing.T) {
	p, c := newLiveWireZoom(t)
	c.users["wire-owner"] = "owner@example.test"
	c.users["wire-instructor"] = "instructor@example.test"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	host, err := p.ReadHost(ctx, "wire-owner")
	if err != nil || !host.Active || !host.Licensed || host.CloudRecording == nil || !*host.CloudRecording || host.ParticipantNotice == nil || !*host.ParticipantNotice {
		t.Fatal("local provider host contract", err)
	}
	spec := live.MeetingSpec{OwnerID: "wire-owner", Topic: "Synthetic fixture control", Correlation: "wire-control", StartsAt: liveWireNow().Truncate(time.Minute).Add(time.Hour), DurationMinutes: 60, AlternativeHosts: []string{"wire-instructor"}}
	created, err := p.CreateMeeting(ctx, spec)
	if err != nil || created.ID == "" {
		t.Fatal("local provider create contract", err)
	}
	got, err := p.ReadMeeting(ctx, created.ID)
	if err != nil || got.ID != created.ID || got.Correlation != spec.Correlation || got.OwnerID != spec.OwnerID {
		t.Fatal("local provider meeting readback", err)
	}
	r, err := p.CreateRegistrant(ctx, live.RegistrationSpec{MeetingID: created.ID, Email: "learner@example.test", FirstName: "Learner"})
	if err != nil || r.Status != "pending" || r.Token != "" {
		t.Fatal("local provider manual registration", err)
	}
	r, err = p.ReadRegistrant(ctx, created.ID, r.ID)
	if err != nil || r.Status != "pending" || r.Token != "" {
		t.Fatal("local provider pending readback", err)
	}
	if err = p.SetRegistrantStatus(ctx, created.ID, r.ID, r.Email, "approve"); err != nil {
		t.Fatal("local provider approval", err)
	}
	r, err = p.ReadRegistrant(ctx, created.ID, r.ID)
	if err != nil || r.Status != "approved" || r.Token != "wire-tk-"+r.ID {
		t.Fatal("local provider approved readback", err)
	}
	z, err := p.ReadZAK(ctx, "wire-instructor")
	if err != nil || z.UserID != "wire-instructor" || z.Value != "wire-zak-wire-instructor" {
		t.Fatal("local provider own-user credential", err)
	}
	if err = p.DeleteMeeting(ctx, created.ID); err != nil {
		t.Fatal("local provider cancellation", err)
	}
	_, err = p.ReadMeeting(ctx, created.ID)
	var provider *live.ProviderError
	if !errors.As(err, &provider) || provider.HTTPStatus != 404 {
		t.Fatal("local provider absence readback")
	}
}

func newLiveWireZoom(t *testing.T) (*live.Zoom, *liveWireZoom) {
	t.Helper()
	c := &liveWireZoom{users: map[string]string{}, meetings: map[string]map[string]any{}, registrants: map[string]map[string]map[string]any{}, next: 98765432000}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/oauth/token" {
			user, password, ok := r.BasicAuth()
			if !ok || user != "wire-client" || password != "wire-client-secret" || r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("grant_type") != "account_credentials" || r.PostForm.Get("account_id") != "synthetic-provider-account" {
				t.Error("local OAuth contract mismatch")
				w.WriteHeader(400)
				return
			}
			io.WriteString(w, `{"access_token":"wire-local-access","token_type":"bearer","expires_in":3600}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer wire-local-access" {
			t.Error("local provider authorization missing")
			w.WriteHeader(401)
			return
		}
		c.mu.Lock()
		hook := c.beforeRead
		c.mu.Unlock()
		if r.Method == http.MethodGet && hook != nil {
			hook(r.URL.Path)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.calls = append(c.calls, r.Method+" "+r.URL.Path)
		write := func(status int, v any) {
			w.WriteHeader(status)
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error("local provider response write failed")
			}
		}
		read := func() map[string]any {
			var v map[string]any
			decoder := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
			decoder.UseNumber()
			if decoder.Decode(&v) != nil || v == nil {
				t.Error("local provider request malformed")
			}
			return v
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) >= 3 && parts[0] == "v2" && parts[1] == "users" {
			user := parts[2]
			email, exists := c.users[user]
			if !exists {
				t.Error("unknown local provider user")
				w.WriteHeader(404)
				return
			}
			if len(parts) == 3 && r.Method == "GET" {
				write(200, map[string]any{"id": user, "account_id": "synthetic-provider-account", "email": email, "type": 2, "status": "active"})
				return
			}
			if len(parts) == 4 && r.Method == "GET" && parts[3] == "settings" {
				io.WriteString(w, `{"feature":{"meeting_capacity":100},"recording":{"cloud_recording":true,"auto_recording":"cloud","recording_notification_for_zoom_client":{"disclaimer_to_participants":"All participants","play_voice_prompt":"All participants","ask_host_to_confirm":true}}}`)
				return
			}
			if len(parts) == 4 && r.Method == "GET" && parts[3] == "token" && r.URL.Query().Get("type") == "zak" {
				write(200, map[string]any{"token": "wire-zak-" + user})
				return
			}
			if len(parts) == 4 && parts[3] == "meetings" {
				if r.Method == "POST" {
					v := read()
					c.next++
					id := strconv.FormatInt(c.next, 10)
					v["id"], v["uuid"], v["host_id"], v["status"], v["password"] = json.Number(id), "wire-occurrence-"+id, user, "waiting", "wire-password"
					c.meetings[id] = v
					write(201, v)
					return
				}
				if r.Method == "GET" && r.URL.Query().Get("type") == "scheduled" && r.URL.Query().Get("page_size") == "100" && r.URL.Query().Get("next_page_token") == "" {
					items := []any{}
					for _, m := range c.meetings {
						if m["host_id"] == user {
							items = append(items, m)
						}
					}
					write(200, map[string]any{"meetings": items, "next_page_token": "", "total_records": len(items)})
					return
				}
			}
		}
		if len(parts) >= 3 && parts[0] == "v2" && parts[1] == "meetings" {
			id := parts[2]
			meeting, exists := c.meetings[id]
			if !exists {
				write(404, map[string]any{"code": 3001})
				return
			}
			if len(parts) == 3 {
				switch r.Method {
				case "GET":
					write(200, meeting)
					return
				case "PATCH":
					for k, v := range read() {
						meeting[k] = v
					}
					w.WriteHeader(204)
					return
				case "DELETE":
					delete(c.meetings, id)
					w.WriteHeader(204)
					return
				}
			}
			if len(parts) >= 4 && parts[3] == "registrants" {
				if c.registrants[id] == nil {
					c.registrants[id] = map[string]map[string]any{}
				}
				rows := c.registrants[id]
				if len(parts) == 4 && r.Method == "POST" {
					v := read()
					if len(v) != 3 || v["first_name"] != "Learner" || v["last_name"] != "" {
						t.Error("manual registration label/body changed")
					}
					reg := "wire-reg-" + strconv.Itoa(len(rows)+1)
					v["id"], v["status"] = reg, "pending"
					rows[reg] = v
					write(201, map[string]any{"id": json.Number(id), "registrant_id": reg})
					return
				}
				if len(parts) == 4 && r.Method == "GET" && r.URL.Query().Get("page_size") == "100" && r.URL.Query().Get("next_page_token") == "" {
					items := []any{}
					for _, v := range rows {
						if v["status"] == r.URL.Query().Get("status") {
							items = append(items, v)
						}
					}
					write(200, map[string]any{"registrants": items, "next_page_token": "", "total_records": len(items)})
					return
				}
				if len(parts) == 5 && parts[4] == "status" && r.Method == "PUT" {
					v := read()
					selected, ok := v["registrants"].([]any)
					if !ok || len(selected) != 1 || v["action"] != "approve" {
						t.Error("unexpected local registrant mutation")
						w.WriteHeader(400)
						return
					}
					selectedRow, ok := selected[0].(map[string]any)
					reg, _ := selectedRow["id"].(string)
					row, exists := rows[reg]
					if !ok || !exists || selectedRow["email"] != row["email"] {
						t.Error("local approval identity changed")
						w.WriteHeader(400)
						return
					}
					row["status"], row["join_url"] = "approved", "https://zoom.us/j/"+id+"?tk=wire-tk-"+reg
					w.WriteHeader(204)
					return
				}
				if len(parts) == 5 && r.Method == "GET" {
					if row, ok := rows[parts[4]]; ok {
						write(200, row)
						return
					}
					write(404, map[string]any{"code": 3001})
					return
				}
			}
		}
		t.Error("unrecognized local provider method/path")
		w.WriteHeader(500)
	}))
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal("local provider address unavailable")
	}
	provider, err := live.NewZoom(live.ZoomConfig{AccountID: "synthetic-provider-account", ClientID: "wire-client", ClientSecret: "wire-client-secret"}, financeWireTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.User != nil || !(r.URL.Host == "zoom.us" && r.URL.Path == "/oauth/token" || r.URL.Host == "api.zoom.us" && strings.HasPrefix(r.URL.Path, "/v2/")) {
			return nil, errors.New("unexpected local provider destination")
		}
		clone := r.Clone(r.Context())
		u := *r.URL
		u.Host = target.Host
		clone.URL, clone.Host = &u, target.Host
		return server.Client().Transport.RoundTrip(clone)
	}))
	if err != nil {
		t.Fatal("local provider construction failed")
	}
	return provider, c
}

type liveWireFixture struct {
	registrationFixture
	repo                   *db.LiveRepository
	instructor, substitute identity.Session
	ownerHost              string
	provider               *live.Zoom
	control                *liveWireZoom
	join                   *live.JoinService
	inbox                  *db.LiveInbox
	verifier               *live.WebhookVerifier
}

func newLiveWireFixture(t *testing.T) liveWireFixture {
	t.Helper()
	f := newFinanceBaseFixture(t)
	sa, instructor, substitute := f.actor(t, "super_admin"), f.actor(t, "instructor"), f.actor(t, "instructor")
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal("fixture epoch unavailable")
	}
	start := time.Now().UTC().Truncate(time.Minute).Add(2 * time.Hour)
	change := func(c catalog.Change) string {
		t.Helper()
		c.OperationID, c.Reason = uuid.NewString(), "Synthetic capture catalogue"
		if c.CourseID != "" {
			v, e := f.accounts.CatalogueCourse(f.ctx, sa, c.CourseID, false)
			if e != nil {
				t.Fatal("fixture course revision")
			}
			c.ExpectedRevision = v.Revision
		}
		if c.BatchID != "" {
			v, e := f.accounts.CatalogueBatch(f.ctx, sa, c.BatchID)
			if e != nil {
				t.Fatal("fixture batch revision")
			}
			c.ExpectedRevision = v.Revision
		}
		o, e := f.accounts.CatalogueChange(f.ctx, sa, c)
		if e != nil {
			t.Fatal("fixture catalogue mutation", c.Kind, e)
		}
		return o.ResourceID
	}
	course := change(catalog.Change{Kind: "course_create", Course: catalog.StaffCourse{Slug: "wire-" + uuid.NewString(), Title: "Capture course", Summary: "Synthetic course", Description: "Synthetic current scope", ContentApprovalRef: "synthetic-approved"}})
	input := catalog.StaffBatch{Title: "Capture batch", StartsAt: start, SalesOpenAt: start.Add(-3 * time.Hour), SalesCloseAt: start.Add(-time.Hour), ScheduleDisclosure: "Synthetic timetable", ScheduleApprovalRef: "synthetic-approved"}
	batch := change(catalog.Change{Kind: "batch_create", CourseID: course, Batch: input})
	price := change(catalog.Change{Kind: "price_create", CourseID: course, BatchID: batch, Price: catalog.PriceVersion{TotalPaise: 11800, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "synthetic-approved"}})
	policy := change(catalog.Change{Kind: "policy_create", CourseID: course, Policy: catalog.PolicyVersion{Terms: "Synthetic capture terms", ApprovalRef: "synthetic-approved"}})
	end := start.Add(24 * time.Hour)
	for _, actor := range []identity.Session{instructor, substitute} {
		change(catalog.Change{Kind: "assignment_create", CourseID: course, Assignment: catalog.InstructorAssignment{AccountID: actor.Account.ID, Scope: models.Scope{Kind: "course", ID: course}, StartsAt: start.Add(-3 * time.Hour), ExpiresAt: &end}})
	}
	input.PriceVersionID, input.PolicyVersionID = &price, &policy
	change(catalog.Change{Kind: "batch_edit", CourseID: course, BatchID: batch, Batch: input})
	change(catalog.Change{Kind: "course_publication", CourseID: course, Published: true})
	change(catalog.Change{Kind: "batch_publication", CourseID: course, BatchID: batch, Published: true})
	f.request = checkout.QuoteRequest{BatchID: batch, PriceVersionID: price, PolicyVersionID: policy}
	j := &testEvidence{records: map[string]string{}}
	s := db.NewLiveStore(f.pool, f.accounts, f.store, j, db.LiveOptions{ProviderAccountID: "synthetic-provider-account"})
	provider, control := newLiveWireZoom(t)
	out := liveWireFixture{registrationFixture: registrationFixture{financeFixture: f, store: s, journal: j, sa: sa}, repo: db.NewLiveRepository(s), instructor: instructor, substitute: substitute, provider: provider, control: control}
	for i, actor := range []identity.Session{sa, instructor, substitute} {
		user := []string{"wire-owner", "wire-instructor", "wire-substitute"}[i]
		control.users[user] = user + "@example.test"
		host, key := uuid.NewString(), uuid.NewString()
		if _, err := s.ChangeHost(f.ctx, sa, key, host, scheduling.HostChange{AccountID: actor.Account.ID, ProviderUserID: user, Label: "Synthetic capture host", Enabled: true, Reason: "Synthetic operator approval"}); err != nil {
			t.Fatal("fixture host", err)
		}
		if err := scheduling.NewHostService(s, provider).Process(f.ctx, key); err != nil {
			t.Fatal("fixture host observation", err)
		}
		if _, err := s.SetHostReadiness(f.ctx, sa, uuid.NewString(), host, scheduling.HostReadiness{ExpectedRevision: 1, PurchasedCapacity: 80, StorageAvailable: true, ObservedAt: time.Now().UTC(), ApprovalReference: "synthetic-approved", Reason: "Synthetic operator readiness"}); err != nil {
			t.Fatal("fixture readiness", err)
		}
		if i == 0 {
			out.ownerHost = host
		}
	}
	class := uuid.NewString()
	sub := substitute.Account.ID
	proposal := scheduling.Proposal{Title: "Current capture class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: out.ownerHost, InstructorID: instructor.Account.ID, SubstituteID: &sub}
	if _, err := s.ScheduleChange(f.ctx, sa, scheduling.Change{OperationID: class, Kind: "create", BatchID: batch, Reason: "Synthetic capture schedule", Proposal: proposal}); err != nil {
		t.Fatal("fixture schedule", err)
	}
	if err := scheduling.NewService(s, provider, liveWireNow).Process(f.ctx, class); err != nil {
		t.Fatal("fixture schedule service", err)
	}
	quotes, err := db.NewDefaultQuoteRepository(f.store, s)
	if err != nil {
		t.Fatal(err)
	}
	out.quotes = quotes
	out.order = out.captured(t)
	out.class = class
	out.currentWindow(t, start)
	current, err := s.StaffClass(f.ctx, sa, class)
	if err != nil {
		t.Fatal("fixture current schedule", err)
	}
	control.mu.Lock()
	for _, m := range control.meetings {
		m["start_time"] = current.StartsAt.Format(time.RFC3339)
		m["duration"] = 60
	}
	control.mu.Unlock()
	signer, err := live.NewSDKSigner("wire-sdk-key", strings.Repeat("synthetic-signing-secret-", 3))
	if err != nil {
		t.Fatal("fixture signer", err)
	}
	out.join = live.NewJoinService(s, provider, signer, liveWireNow)
	cipher, err := identity.NewTokenCipher(bytes.Repeat([]byte{43}, 32))
	if err != nil {
		t.Fatal("fixture cipher", err)
	}
	out.inbox = db.NewLiveInbox(f.pool, cipher, "synthetic-provider-account")
	out.verifier, err = live.NewWebhookVerifier("wire-webhook-secret", "synthetic-provider-account")
	if err != nil {
		t.Fatal("fixture verifier", err)
	}
	return out
}

func (f liveWireFixture) router(t *testing.T, actor identity.Session, enabled bool) http.Handler {
	t.Helper()
	account := &api.IdentityOptions{Service: financeWireAuth{accounts: f.accounts, session: actor}, Accounts: f.accounts, FrontendOrigin: liveWireOrigin}
	account.SetReady(true)
	payment := &api.PaymentOptions{Enabled: true, Repository: f.financeFixture.store, Service: checkout.NewService(f.financeFixture.store, nil)}
	payment.SetReady(true)
	return api.New(api.Options{Origins: []string{liveWireOrigin}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Identity: account, Payments: payment,
		Scheduling: &api.SchedulingOptions{Enabled: enabled, Repository: f.repo}, Live: &api.LiveOptions{Enabled: enabled, Repository: f.repo, Credentials: f.join},
		LiveWebhooks: &api.LiveWebhookOptions{Enabled: true, Verifier: f.verifier, Repository: f.inbox}})
}

func liveWireValue[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var value T
	if json.Unmarshal(raw, &value) != nil {
		t.Fatal("captured data decode failed")
	}
	return value
}

func liveWireOperation(t *testing.T, raw json.RawMessage, key, kind, resource, status string) {
	t.Helper()
	op := liveWireValue[live.Operation](t, raw)
	if op.OperationID != key || op.Kind != kind || op.Status != status || op.ResourceID == nil || *op.ResourceID != resource {
		t.Fatal("captured operation association/state mismatch")
	}
}

func (b *liveWireBundle) metadataHosts(t *testing.T) {
	f := newLiveWireFixture(t)
	admin := f.actor(t, "admin")
	saRouter := f.router(t, f.sa, true)
	read := func(actor identity.Session, label, id, path, method string, args ...any) json.RawMessage {
		return b.capture(t, f.router(t, actor, true), actor, label, id, path, "", nil, financeWireConsumer{method, args}, "", nil)
	}
	hosts := liveWireValue[scheduling.HostPage](t, read(f.sa, "owner", "hosts_populated_200", "/v1/staff/live-hosts?limit=20", "liveHosts"))
	if len(hosts.Hosts) != 3 {
		t.Fatal("populated host inventory missing")
	}
	filters := map[string]string{"batch_id": f.request.BatchID, "from": liveWireNow().Add(-time.Hour).Format(time.RFC3339), "to": liveWireNow().Add(24 * time.Hour).Format(time.RFC3339)}
	query := "limit=20&batch_id=" + f.request.BatchID + "&from=" + url.QueryEscape(filters["from"]) + "&to=" + url.QueryEscape(filters["to"])
	for _, row := range []struct {
		actor                   identity.Session
		label, id, path, method string
		args                    []any
	}{
		{f.sa, "owner", "classes_staff_populated_200", "/v1/staff/classes?" + query, "liveClasses", []any{true, filters}},
		{admin, "admin", "admin_classes_readonly_200", "/v1/staff/classes?" + query, "liveClasses", []any{true, filters}},
		{f.session, "student", "classes_student_populated_200", "/v1/classes?limit=20&batch_id=" + f.request.BatchID, "liveClasses", []any{false, map[string]string{"batch_id": f.request.BatchID}}},
	} {
		page := liveWireValue[scheduling.ClassPage](t, read(row.actor, row.label, row.id, row.path, row.method, row.args...))
		if len(page.Classes) != 1 || page.Classes[0].ID != f.class {
			t.Fatal("scoped class inventory missing")
		}
		if row.label == "admin" && page.Classes[0].AllowedActions != (scheduling.Actions{}) {
			t.Fatal("admin received class actions")
		}
	}
	read(f.sa, "owner", "class_staff_detail_200", "/v1/staff/classes/"+f.class, "liveClass", f.class, true)
	read(f.instructor, "instructor", "class_instructor_detail_200", "/v1/classes/"+f.class, "liveClass", f.class, false)
	closed := b.capture(t, f.router(t, f.sa, false), f.sa, "owner", "class_effects_closed_200", "/v1/staff/classes/"+f.class, "", nil, financeWireConsumer{"liveClass", []any{f.class, true}}, "", nil)
	if liveWireValue[scheduling.Class](t, closed).AllowedActions != (scheduling.Actions{}) {
		t.Fatal("closed effects left an action enabled")
	}
	actor := f.actor(t, "instructor")
	key := uuid.NewString()
	user := "wire-extra"
	f.control.mu.Lock()
	f.control.users[user] = user + "@example.test"
	f.control.mu.Unlock()
	input := scheduling.HostChange{AccountID: actor.Account.ID, ProviderUserID: user, Label: "Capture host", Enabled: true, Reason: "Synthetic capture mapping"}
	raw := b.capture(t, saRouter, f.sa, "owner", "host_create_201", "/v1/staff/live-hosts", key, input, financeWireConsumer{"saveLiveHost", []any{f.sa.CSRFToken, input, key}}, "", nil)
	liveWireOperation(t, raw, key, "host_change", key, "confirmed")
	unchecked := liveWireValue[scheduling.HostAccount](t, read(f.sa, "owner", "host_unchecked_200", "/v1/staff/live-hosts/"+key, "liveHost", key))
	if unchecked.Status != "unchecked" {
		t.Fatal("unchecked host evidence invented")
	}
	input.ExpectedRevision = 1
	input.Label = "Capture host updated"
	update := uuid.NewString()
	raw = b.capture(t, saRouter, f.sa, "owner", "host_update_200", "/v1/staff/live-hosts/"+key, update, input, financeWireConsumer{"saveLiveHost", []any{f.sa.CSRFToken, input, update, key}}, "", nil)
	liveWireOperation(t, raw, update, "host_change", key, "confirmed")
	if err := scheduling.NewHostService(f.store, f.provider).Process(f.ctx, update); err != nil {
		t.Fatal("capture host observation", err)
	}
	readiness := scheduling.HostReadiness{ExpectedRevision: 2, PurchasedCapacity: 80, StorageAvailable: true, ObservedAt: time.Now().UTC(), ApprovalReference: "synthetic-approved", Reason: "Synthetic capture readiness"}
	readyKey := uuid.NewString()
	raw = b.capture(t, saRouter, f.sa, "owner", "host_readiness_200", "/v1/staff/live-hosts/"+key+"/readiness", readyKey, readiness, financeWireConsumer{"checkLiveHost", []any{f.sa.CSRFToken, key, readiness, readyKey}}, "", nil)
	liveWireOperation(t, raw, readyKey, "host_readiness", key, "confirmed")
	if liveWireValue[scheduling.HostAccount](t, read(f.sa, "owner", "host_ready_200", "/v1/staff/live-hosts/"+key, "liveHost", key)).Status != "ready" {
		t.Fatal("ready host missing actual observations")
	}
	start := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Hour)
	create := scheduling.CreateRequest{Proposal: scheduling.Proposal{Title: "Rejected capture class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: f.ownerHost, InstructorID: f.instructor.Account.ID}, Reason: "Synthetic rejected request"}
	path := "/v1/staff/batches/" + f.request.BatchID + "/classes"
	for _, row := range []struct {
		id                  string
		actor               identity.Session
		label, csrf, origin string
	}{
		{"admin_class_write_403", admin, "admin", admin.CSRFToken, liveWireOrigin},
		{"csrf_denied_403", f.sa, "owner", "synthetic-wrong-csrf", liveWireOrigin},
		{"origin_denied_403", f.sa, "owner", f.sa.CSRFToken, "https://foreign.invalid"},
	} {
		op := uuid.NewString()
		code := "forbidden"
		if row.id == "origin_denied_403" {
			code = "origin_forbidden"
		}
		b.capture(t, f.router(t, row.actor, true), row.actor, row.label, row.id, path, op, create, financeWireConsumer{"createClass", []any{row.csrf, f.request.BatchID, create, op}}, code, map[string]string{"X-CSRF-Token": row.csrf, "Origin": row.origin})
	}
	b.capture(t, f.router(t, f.instructor, true), f.instructor, "instructor", "instructor_staff_list_403", "/v1/staff/classes?limit=20", "", nil, financeWireConsumer{"liveClasses", []any{true}}, "forbidden", nil)
}

func (b *liveWireBundle) scheduleChanges(t *testing.T) {
	f := newLiveWireFixture(t)
	router := f.router(t, f.sa, true)
	key := uuid.NewString()
	start := time.Now().UTC().Truncate(time.Minute).Add(4 * time.Hour)
	p := scheduling.Proposal{Title: "Future capture class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: f.ownerHost, InstructorID: f.instructor.Account.ID}
	in := scheduling.CreateRequest{Proposal: p, Reason: "Synthetic capture create"}
	path := "/v1/staff/batches/" + f.request.BatchID + "/classes"
	consumer := financeWireConsumer{"createClass", []any{f.sa.CSRFToken, f.request.BatchID, in, key}}
	for _, id := range []string{"class_create_confirmed_201", "class_create_same_key_201"} {
		raw := b.capture(t, router, f.sa, "owner", id, path, key, in, consumer, "", nil)
		liveWireOperation(t, raw, key, "schedule_change", key, "confirmed")
	}
	changed := in
	changed.Title = "Different capture meaning"
	b.capture(t, router, f.sa, "owner", "class_payload_conflict_409", path, key, changed, financeWireConsumer{"createClass", []any{f.sa.CSRFToken, f.request.BatchID, changed, key}}, "operation_conflict", nil)
	run := func(op string) {
		t.Helper()
		if err := scheduling.NewService(f.store, f.provider, liveWireNow).Process(f.ctx, op); err != nil {
			t.Fatal("capture schedule processing", err)
		}
	}
	run(key)
	reschedule := scheduling.RescheduleRequest{Proposal: p, ExpectedRevision: 1, Reason: "Synthetic capture reschedule"}
	reschedule.StartsAt = start.Add(2 * time.Hour)
	reschedule.EndsAt = reschedule.StartsAt.Add(time.Hour)
	rekey := uuid.NewString()
	repath := "/v1/staff/classes/" + key + "/reschedule"
	reconsumer := financeWireConsumer{"changeClass", []any{f.sa.CSRFToken, key, "reschedule", reschedule, rekey}}
	f.journal.failStage = "applied"
	raw := b.capture(t, router, f.sa, "owner", "class_reschedule_pending_202", repath, rekey, reschedule, reconsumer, "", nil)
	liveWireOperation(t, raw, rekey, "schedule_change", key, "pending")
	raw = b.capture(t, router, f.sa, "owner", "operation_pending_200", "/v1/live/operations/"+rekey, "", nil, financeWireConsumer{"liveOperation", []any{rekey}}, "", nil)
	liveWireOperation(t, raw, rekey, "schedule_change", key, "pending")
	f.journal.failStage = ""
	if err := f.store.ReconcileLive(f.ctx); err != nil {
		t.Fatal("capture schedule receipt recovery", err)
	}
	raw = b.capture(t, router, f.sa, "owner", "class_reschedule_recovered_200", repath, rekey, reschedule, reconsumer, "", nil)
	liveWireOperation(t, raw, rekey, "schedule_change", key, "confirmed")
	run(rekey)
	raw = b.capture(t, router, f.sa, "owner", "operation_confirmed_200", "/v1/live/operations/"+rekey, "", nil, financeWireConsumer{"liveOperation", []any{rekey}}, "", nil)
	liveWireOperation(t, raw, rekey, "schedule_change", key, "confirmed")
	staleKey := uuid.NewString()
	b.capture(t, router, f.sa, "owner", "class_revision_conflict_409", repath, staleKey, reschedule, financeWireConsumer{"changeClass", []any{f.sa.CSRFToken, key, "reschedule", reschedule, staleKey}}, "operation_conflict", nil)
	sub := f.substitute.Account.ID
	subkey := uuid.NewString()
	subin := scheduling.SubstituteRequest{ExpectedRevision: 2, SubstituteID: &sub, EffectiveFrom: reschedule.StartsAt.Add(-30 * time.Minute), EffectiveUntil: reschedule.EndsAt, Reason: "Synthetic capture substitute"}
	raw = b.capture(t, router, f.sa, "owner", "class_substitute_confirmed_200", "/v1/staff/classes/"+key+"/substitute", subkey, subin, financeWireConsumer{"changeClass", []any{f.sa.CSRFToken, key, "substitute", subin, subkey}}, "", nil)
	liveWireOperation(t, raw, subkey, "schedule_change", key, "confirmed")
	run(subkey)
	reason := live.ReasonRequest{ExpectedRevision: 3, Reason: "Synthetic capture reconciliation"}
	reconcile := uuid.NewString()
	raw = b.capture(t, router, f.sa, "owner", "class_reconcile_confirmed_200", "/v1/staff/classes/"+key+"/reconcile", reconcile, reason, financeWireConsumer{"changeClass", []any{f.sa.CSRFToken, key, "reconcile", reason, reconcile}}, "", nil)
	liveWireOperation(t, raw, reconcile, "schedule_change", key, "confirmed")
	run(reconcile)
	reason.ExpectedRevision = 4
	reason.Reason = "Synthetic capture cancellation"
	cancel := uuid.NewString()
	raw = b.capture(t, router, f.sa, "owner", "class_cancel_confirmed_200", "/v1/staff/classes/"+key+"/cancel", cancel, reason, financeWireConsumer{"changeClass", []any{f.sa.CSRFToken, key, "cancel", reason, cancel}}, "", nil)
	liveWireOperation(t, raw, cancel, "schedule_change", key, "confirmed")
	run(cancel)
	replace := scheduling.ReplaceRequest{Proposal: p, ExpectedRevision: 5, Reason: "Synthetic capture replacement"}
	replace.StartsAt = start.Add(4 * time.Hour)
	replace.EndsAt = replace.StartsAt.Add(time.Hour)
	replacement := uuid.NewString()
	raw = b.capture(t, router, f.sa, "owner", "class_replace_confirmed_200", "/v1/staff/classes/"+key+"/replace", replacement, replace, financeWireConsumer{"changeClass", []any{f.sa.CSRFToken, key, "replace", replace, replacement}}, "", nil)
	liveWireOperation(t, raw, replacement, "schedule_change", replacement, "confirmed")
	run(replacement)
}

func (f liveWireFixture) register(t *testing.T, permit string) string {
	t.Helper()
	service := live.NewRegistrationService(f.store, f.provider, liveWireNow)
	f.control.mu.Lock()
	before := len(f.control.calls)
	f.control.mu.Unlock()
	var email string
	for step := range 2 {
		id, err := f.store.PrepareRegistration(f.ctx, permit)
		if err != nil || id == "" {
			t.Fatal("capture registration preparation", step, err)
		}
		work, err := f.store.LoadRegistrationWork(f.ctx, id)
		if err != nil || work.Email == "" || work.AccountID != f.session.Account.ID {
			t.Fatal("capture registration work binding", err)
		}
		email = work.Email
		if err = service.Process(f.ctx, id); err != nil {
			t.Fatal("capture registration provider path", step, err)
		}
	}
	if id, err := f.store.PrepareRegistration(f.ctx, permit); err != nil || id != "" {
		t.Fatal("approved registration did not settle preparation", err)
	}
	f.control.mu.Lock()
	calls := append([]string{}, f.control.calls[before:]...)
	f.control.mu.Unlock()
	creates, approvals := 0, 0
	for i, call := range calls {
		if strings.HasPrefix(call, "POST ") && strings.HasSuffix(call, "/registrants") {
			creates++
			if i+1 >= len(calls) || !strings.HasPrefix(calls[i+1], "GET ") {
				t.Fatal("registration missing independent readback")
			}
		}
		if strings.HasPrefix(call, "PUT ") && strings.HasSuffix(call, "/registrants/status") {
			approvals++
			if i+1 >= len(calls) || !strings.HasPrefix(calls[i+1], "GET ") {
				t.Fatal("approval missing independent readback")
			}
		}
	}
	if creates != 1 || approvals != 1 {
		t.Fatal("registration mutation count changed")
	}
	f.control.mu.Lock()
	defer f.control.mu.Unlock()
	for _, rows := range f.control.registrants {
		for id, row := range rows {
			if row["email"] == strings.ToLower(email) {
				return id
			}
		}
	}
	t.Fatal("approved local registrant missing")
	return ""
}

func (b *liveWireBundle) studentPermit(t *testing.T) {
	f := newLiveWireFixture(t)
	name := strings.Repeat("𐐀", 200)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET name=$2 WHERE id=$1", f.session.Account.ID, name); err != nil {
		t.Fatal("capture profile fixture")
	}
	router := f.router(t, f.session, true)
	key := uuid.NewString()
	in := live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}
	path := "/v1/classes/" + f.class + "/permits"
	issue := financeWireConsumer{"issueLivePermit", []any{f.session.CSRFToken, f.class, in, key}}
	permit := liveWireValue[live.Permit](t, b.capture(t, router, f.session, "student", "permit_issue_student_201", path, key, in, issue, "", nil))
	if permit.ID != key || permit.Status != "issued" || permit.Purpose != "join" {
		t.Fatal("issued learner permit association")
	}
	get := financeWireConsumer{"livePermit", []any{key, f.class, 1, "join"}}
	b.capture(t, router, f.session, "student", "permit_get_issued_200", "/v1/live/permits/"+key, "", nil, get, "", nil)
	redeem := financeWireConsumer{"redeemLivePermit", []any{f.session.CSRFToken, key, f.class, 1, "student"}}
	redeemPath := "/v1/live/permits/" + key + "/redeem"
	b.capture(t, router, f.session, "student", "permit_redeem_unready_503", redeemPath, "", map[string]any{}, redeem, "registration_pending", nil)
	foreign := f.actor(t, "student")
	b.capture(t, f.router(t, foreign, true), foreign, "foreign-student", "permit_foreign_owner_404", "/v1/live/permits/"+key, "", nil, get, "not_found", nil)
	start := live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}
	startKey := uuid.NewString()
	b.capture(t, router, f.session, "student", "student_start_403", path, startKey, start, financeWireConsumer{"issueLivePermit", []any{f.session.CSRFToken, f.class, start, startKey}}, "forbidden", nil)
	f.register(t, key)
	credentials := liveWireValue[live.JoinCredentials](t, b.capture(t, router, f.session, "student", "permit_redeem_student_200", redeemPath, "", map[string]any{}, redeem, "", nil))
	if credentials.Role != "student" || credentials.RegistrantToken == nil || credentials.ZAK != nil || credentials.UserName != name {
		t.Fatal("learner credential role/profile changed")
	}
	b.capture(t, router, f.session, "student", "permit_redeem_replay_409", redeemPath, "", map[string]any{}, redeem, "permit_consumed", nil)
	if liveWireValue[live.Permit](t, b.capture(t, router, f.session, "student", "permit_get_consumed_200", "/v1/live/permits/"+key, "", nil, get, "", nil)).Status != "consumed" {
		t.Fatal("permit consumption missing")
	}
	b.capture(t, router, f.session, "student", "permit_issue_consumed_409", path, key, in, issue, "permit_consumed", nil)
}

func (b *liveWireBundle) staffPermits(t *testing.T) {
	f := newLiveWireFixture(t)
	for _, row := range []struct {
		actor       identity.Session
		label, user string
	}{{f.instructor, "host", "wire-instructor"}, {f.substitute, "substitute", "wire-substitute"}} {
		account, _, err := f.accounts.AccountView(f.ctx, row.actor)
		if err != nil || account.Role != "instructor" || account.ID == f.sa.Account.ID || row.label == "host" && account.ID != f.instructor.Account.ID || row.label == "substitute" && account.ID != f.substitute.Account.ID {
			t.Fatal("staff capture must use the assigned instructor identity, distinct from the owner")
		}
		key := uuid.NewString()
		in := live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}
		router := f.router(t, row.actor, true)
		raw := b.capture(t, router, row.actor, row.label, "permit_issue_"+row.label+"_201", "/v1/classes/"+f.class+"/permits", key, in, financeWireConsumer{"issueLivePermit", []any{row.actor.CSRFToken, f.class, in, key}}, "", nil)
		if liveWireValue[live.Permit](t, raw).Purpose != "start" {
			t.Fatal("staff permit purpose changed")
		}
		f.control.mu.Lock()
		before := len(f.control.calls)
		f.control.mu.Unlock()
		creds := liveWireValue[live.JoinCredentials](t, b.capture(t, router, row.actor, row.label, "permit_redeem_"+row.label+"_200", "/v1/live/permits/"+key+"/redeem", "", map[string]any{}, financeWireConsumer{"redeemLivePermit", []any{row.actor.CSRFToken, key, f.class, 1, "host"}}, "", nil))
		if creds.Role != "host" || creds.RegistrantToken != nil || creds.ZAK == nil || *creds.ZAK != "wire-zak-"+row.user {
			t.Fatal("host credential identity changed")
		}
		f.control.mu.Lock()
		calls := append([]string(nil), f.control.calls[before:]...)
		f.control.mu.Unlock()
		zakReads := 0
		for _, call := range calls {
			if strings.HasSuffix(call, "/token") {
				if call != "GET /v2/users/"+row.user+"/token" {
					t.Fatal("staff redemption requested another provider identity")
				}
				zakReads++
			}
		}
		if zakReads != 1 {
			t.Fatal("staff redemption did not read its own provider credential exactly once")
		}
	}
}

func (b *liveWireBundle) pendingDenied(t *testing.T) {
	f := newLiveWireFixture(t)
	router := f.router(t, f.session, true)
	key := uuid.NewString()
	in := live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}
	path := "/v1/classes/" + f.class + "/permits"
	consumer := financeWireConsumer{"issueLivePermit", []any{f.session.CSRFToken, f.class, in, key}}
	f.journal.failStage = "intent"
	b.capture(t, router, f.session, "student", "permit_issue_pending_503", path, key, in, consumer, "recovery_unavailable", nil)
	get := financeWireConsumer{"livePermit", []any{key, f.class, 1, "join"}}
	if p := liveWireValue[live.Permit](t, b.capture(t, router, f.session, "student", "permit_get_pending_200", "/v1/live/permits/"+key, "", nil, get, "", nil)); p.Status != "pending" {
		t.Fatal("pending permit state changed")
	}
	f.journal.failStage = ""
	f.abortRegistrationOperation(t, key)
	if p := liveWireValue[live.Permit](t, b.capture(t, router, f.session, "student", "permit_get_denied_200", "/v1/live/permits/"+key, "", nil, get, "", nil)); p.Status != "denied" {
		t.Fatal("aborted permit state changed")
	}
	b.capture(t, router, f.session, "student", "permit_issue_denied_403", path, key, in, consumer, "forbidden", nil)
	raw := b.capture(t, router, f.session, "student", "operation_rejected_200", "/v1/live/operations/"+key, "", nil, financeWireConsumer{"liveOperation", []any{key}}, "", nil)
	liveWireOperation(t, raw, key, "permit_issue", key, "rejected")
}
func (b *liveWireBundle) expiredPermit(t *testing.T) {
	f := newLiveWireFixture(t)
	key := uuid.NewString()
	in := live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}
	if p, err := f.store.IssuePermit(f.ctx, f.session, key, f.class, in); err != nil || p.Status != "issued" {
		t.Fatal("expiry fixture allocation", err)
	}
	f.expirePermit(t, key)
	router := f.router(t, f.session, true)
	get := financeWireConsumer{"livePermit", []any{key, f.class, 1, "join"}}
	if p := liveWireValue[live.Permit](t, b.capture(t, router, f.session, "student", "permit_get_expired_200", "/v1/live/permits/"+key, "", nil, get, "", nil)); p.Status != "expired" {
		t.Fatal("expired permit state changed")
	}
	b.capture(t, router, f.session, "student", "permit_issue_expired_410", "/v1/classes/"+f.class+"/permits", key, in, financeWireConsumer{"issueLivePermit", []any{f.session.CSRFToken, f.class, in, key}}, "permit_expired", nil)
}
func (b *liveWireBundle) revokedRedemption(t *testing.T) {
	f := newLiveWireFixture(t)
	key := uuid.NewString()
	if _, err := f.store.IssuePermit(f.ctx, f.session, key, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
		t.Fatal("revoked fixture allocation", err)
	}
	f.register(t, key)
	var once sync.Once
	finished := make(chan error, 1)
	f.control.mu.Lock()
	f.control.beforeRead = func(path string) {
		if strings.Contains(path, "/registrants/") {
			once.Do(func() {
				o := capturedObservation(f.order)
				o.Payment.AmountRefundedPaise = o.Payment.Total.AmountPaise
				o.ProcessedRefundPaise = o.Payment.Total.AmountPaise
				o.Refunds = []payments.ProviderRefund{{ID: "rfnd_wire_revoke", PaymentID: o.Payment.ID, Status: "processed", Total: o.Payment.Total, CreatedAt: liveWireNow()}}
				finished <- f.financeFixture.store.Observe(f.ctx, f.order.Order.ID, o)
			})
		}
	}
	f.control.mu.Unlock()
	b.capture(t, f.router(t, f.session, true), f.session, "student", "permit_redeem_revoked_403", "/v1/live/permits/"+key+"/redeem", "", map[string]any{}, financeWireConsumer{"redeemLivePermit", []any{f.session.CSRFToken, key, f.class, 1, "student"}}, "forbidden", nil)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal("revocation during provider wait", err)
		}
	default:
		t.Fatal("redemption never reached the controlled revocation wait")
	}
}
func (b *liveWireBundle) activityRemoval(t *testing.T) {
	f := newLiveWireFixture(t)
	current, err := f.store.StaffClass(f.ctx, f.sa, f.class)
	if err != nil {
		t.Fatal("activity fixture work", err)
	}
	start := liveWireNow().Truncate(time.Minute).Add(-time.Minute)
	f.shiftSchedule(t, current.StartsAt, start)
	f.control.mu.Lock()
	var meeting, occurrence string
	for id, row := range f.control.meetings {
		meeting, occurrence = id, row["uuid"].(string)
		row["start_time"] = start.Format(time.RFC3339)
	}
	f.control.mu.Unlock()
	if meeting == "" || occurrence == "" {
		t.Fatal("activity meeting binding missing")
	}
	key := uuid.NewString()
	if _, err = f.store.IssuePermit(f.ctx, f.session, key, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
		t.Fatal("activity learner allocation", err)
	}
	registrant := f.register(t, key)
	if credentials, err := f.join.Redeem(f.ctx, f.session, key); err != nil || credentials.Role != "student" {
		t.Fatal("activity learner admission", err)
	}
	object := func() map[string]any {
		return map[string]any{"id": meeting, "uuid": occurrence, "host_id": "wire-owner", "type": 2, "start_time": start.Format(time.RFC3339)}
	}
	f.event(t, "meeting.started", start, object())
	joined := object()
	joined["participant"] = map[string]any{"participant_uuid": "wire-participant", "user_id": "701", "registrant_id": registrant, "join_time": start.Add(time.Second).Format(time.RFC3339)}
	f.event(t, "meeting.participant_joined", start.Add(time.Second), joined)
	router := f.router(t, f.instructor, true)
	teach := func(action string) {
		t.Helper()
		operation := uuid.NewString()
		in := live.TeachingRequest{ExpectedRevision: 1, Action: action, Reason: "Synthetic capture teaching"}
		raw := b.capture(t, router, f.instructor, "instructor", "teaching_"+action+"_200", "/v1/classes/"+f.class+"/teaching", operation, in, financeWireConsumer{"changeTeaching", []any{f.instructor.CSRFToken, f.class, in, operation}}, "", nil)
		liveWireOperation(t, raw, operation, "teaching_change", f.class, "confirmed")
	}
	teach("start")
	at := liveWireAfter(t, f.ctx, liveWireNow())
	f.event(t, "recording.started", at, object())
	at = liveWireAfter(t, f.ctx, at)
	f.event(t, "recording.stopped", at, object())
	if err = f.store.CheckRecording(f.ctx, f.class); err != nil {
		t.Fatal("recording incident processing", err)
	}
	activity, err := f.repo.Activity(f.ctx, f.instructor, f.class)
	if err != nil || len(activity.Participants) != 1 || len(activity.Incidents) == 0 {
		t.Fatal("activity evidence prerequisite", err)
	}
	participant := activity.Participants[0]
	if participant.AccountID == nil || *participant.AccountID != f.session.Account.ID || !participant.Connected || participant.OccurrenceID != occurrence {
		t.Fatal("participant registration binding missing")
	}
	removal := uuid.NewString()
	in := live.RemovalRequest{ExpectedRevision: 1, ParticipantID: participant.ID, Reason: "Synthetic removal request"}
	path := "/v1/classes/" + f.class + "/removals"
	raw := b.capture(t, router, f.instructor, "instructor", "removal_request_200", path, removal, in, financeWireConsumer{"requestLiveRemoval", []any{f.instructor.CSRFToken, f.class, in, removal}}, "", nil)
	liveWireOperation(t, raw, removal, "removal_request", participant.ID, "confirmed")
	auth := liveWireValue[live.RemovalAuthorization](t, b.capture(t, router, f.instructor, "instructor", "removal_authorize_200", path+"/"+removal+"/authorize", "", map[string]any{}, financeWireConsumer{"authorizeLiveRemoval", []any{f.instructor.CSRFToken, f.class, removal, participant.ID, 1, occurrence}}, "", nil))
	if auth.OperationID != removal || auth.ClassID != f.class || auth.ParticipantID != participant.ID || auth.SDKUserID != 701 || auth.OccurrenceID != occurrence {
		t.Fatal("removal authorization binding changed")
	}
	evidence := uuid.NewString()
	if evidence == removal || evidence == f.class || removal == f.class {
		t.Fatal("distinct removal identifiers required")
	}
	body := live.RemovalEvidence{ExpectedRevision: 1, ParticipantID: participant.ID, Outcome: "sdk_acknowledged"}
	consumer := financeWireConsumer{"recordLiveRemoval", []any{f.instructor.CSRFToken, f.class, removal, body, evidence}}
	for _, id := range []string{"removal_evidence_200", "removal_evidence_same_key_200"} {
		raw = b.capture(t, router, f.instructor, "instructor", id, path+"/"+removal+"/evidence", evidence, body, consumer, "", nil)
		liveWireOperation(t, raw, evidence, "removal_evidence", participant.ID, "confirmed")
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='removal_evidence' AND id=$1 AND resource_id=$2 AND state='confirmed'", evidence, participant.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("removal evidence replay did not converge", err)
	}
	for _, action := range []string{"pause", "resume", "end"} {
		teach(action)
	}
	activity = liveWireValue[live.ClassActivity](t, b.capture(t, router, f.instructor, "instructor", "activity_populated_200", "/v1/classes/"+f.class+"/activity", "", nil, financeWireConsumer{"liveActivity", []any{f.class}}, "", nil))
	if len(activity.Boundaries) != 4 || len(activity.Participants) == 0 || len(activity.Incidents) == 0 || activity.TeachingState != "ended" {
		t.Fatal("populated activity assertions incomplete")
	}
}

func liveWireAfter(t *testing.T, ctx context.Context, previous time.Time) time.Time {
	t.Helper()
	for range 10 {
		if at := liveWireNow().Truncate(time.Millisecond); at.After(previous) {
			return at
		}
		timer := time.NewTimer(time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			t.Fatal("fixture event clock canceled")
		case <-timer.C:
		}
	}
	t.Fatal("fixture event clock did not advance")
	return time.Time{}
}

func (f liveWireFixture) event(t *testing.T, kind string, at time.Time, object map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"event": kind, "event_ts": at.UnixMilli(), "payload": map[string]any{"account_id": "synthetic-provider-account", "object": object}})
	if err != nil {
		t.Fatal("fixture event encoding")
	}
	timestamp := strconv.FormatInt(liveWireNow().Unix(), 10)
	mac := hmac.New(sha256.New, []byte("wire-webhook-secret"))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(raw)
	r := httptest.NewRequest(http.MethodPost, "/webhooks/zoom", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Zm-Request-Timestamp", timestamp)
	r.Header.Set("X-Zm-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	f.router(t, f.sa, true).ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatal("signed event intake status", w.Code)
	}
	digest := sha256.Sum256(raw)
	var id string
	if err = f.owner.QueryRow(f.ctx, "SELECT id FROM app.live_webhook_receipts WHERE account_id=$1 AND body_hash=$2", "synthetic-provider-account", digest[:]).Scan(&id); err != nil {
		t.Fatal("signed event receipt missing", err)
	}
	if err = db.NewLiveEventService(f.store, f.inbox).Process(f.ctx, id); err != nil {
		t.Fatal("signed event application", kind, err)
	}
}

func (f liveWireFixture) expirePermit(t *testing.T, key string) {
	t.Helper()
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal("expiry fixture transaction", err)
	}
	defer tx.Rollback(f.ctx)
	var raw, intent []byte
	var allocation struct {
		Work     live.CredentialWork
		IssuedAt time.Time
	}
	if err = tx.QueryRow(f.ctx, "SELECT body FROM app.live_permit_requests WHERE operation_id=$1", key).Scan(&raw); err != nil || json.Unmarshal(raw, &allocation) != nil {
		t.Fatal("expiry allocation unavailable")
	}
	if err = tx.QueryRow(f.ctx, "SELECT intent_body FROM app.live_operations WHERE id=$1 AND state='confirmed'", key).Scan(&intent); err != nil {
		t.Fatal("expiry receipt unavailable")
	}
	var in struct {
		Epoch        int64           `json:"epoch"`
		OperationID  string          `json:"operation_id"`
		Kind         string          `json:"kind"`
		ActorID      string          `json:"actor_id"`
		ResourceKind string          `json:"resource_kind"`
		ResourceID   string          `json:"resource_id"`
		Hash         string          `json:"request_sha256"`
		Authority    live.Authority  `json:"authority"`
		Request      json.RawMessage `json:"request"`
	}
	if json.Unmarshal(intent, &in) != nil || !bytes.Equal(in.Request, raw) || in.OperationID != key || in.Kind != "permit_issue" || in.ResourceID != key {
		t.Fatal("expiry original binding invalid")
	}
	var now time.Time
	if err = tx.QueryRow(f.ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal("expiry clock unavailable")
	}
	allocation.IssuedAt = now.UTC().Truncate(time.Microsecond).Add(-2 * time.Minute)
	allocation.Work.PermitExpiresAt = allocation.IssuedAt.Add(live.PermitLifetime)
	raw, err = json.Marshal(allocation)
	if err != nil {
		t.Fatal("expiry allocation encoding")
	}
	in.Request = raw
	hash := sha256.Sum256(append([]byte(in.Kind+"|"+in.ActorID+"|"+in.ResourceKind+"|"+in.ResourceID+"|"), raw...))
	in.Hash = hex.EncodeToString(hash[:])
	intent, err = json.Marshal(in)
	if err != nil {
		t.Fatal("expiry intent encoding")
	}
	result, err := json.Marshal(struct {
		Data json.RawMessage `json:"data"`
	}{raw})
	if err != nil {
		t.Fatal("expiry result encoding")
	}
	intentHash := sha256.Sum256(intent)
	receipt, err := json.Marshal(struct {
		Epoch  int64           `json:"epoch"`
		Hash   string          `json:"intent_sha256"`
		Result json.RawMessage `json:"result"`
	}{in.Epoch, hex.EncodeToString(intentHash[:]), result})
	if err != nil {
		t.Fatal("expiry receipt encoding")
	}
	for _, table := range []string{"live_operations", "live_permit_requests"} {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER"); err != nil {
			t.Fatal("expiry fixture trigger boundary")
		}
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_permit_requests SET issued_at=$2,expires_at=$3,body=$4 WHERE operation_id=$1", key, allocation.IssuedAt, allocation.Work.PermitExpiresAt, raw); err != nil {
		t.Fatal("expiry fixture allocation update")
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET request_hash=$2,intent_body=$3,result_body=$4 WHERE id=$1", key, hash[:], intent, result); err != nil {
		t.Fatal("expiry fixture history update")
	}
	for _, table := range []string{"live_operations", "live_permit_requests"} {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
			t.Fatal("expiry fixture trigger restore")
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal("expiry fixture commit")
	}
	f.journal.mu.Lock()
	f.journal.records[key+"intent"], f.journal.records[key+"applied"] = string(intent), string(receipt)
	f.journal.mu.Unlock()
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("expiry fixture history", err)
	}
}

func (f liveWireFixture) shiftSchedule(t *testing.T, start, to time.Time) {
	t.Helper()
	replace := func(raw []byte) []byte {
		raw = bytes.ReplaceAll(raw, []byte(start.Add(time.Hour).Format(time.RFC3339Nano)), []byte(to.Add(time.Hour).Format(time.RFC3339Nano)))
		return bytes.ReplaceAll(raw, []byte(start.Format(time.RFC3339Nano)), []byte(to.Format(time.RFC3339Nano)))
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	tables := []string{"live_operations", "schedule_requests", "class_revisions", "schedule_dispatches", "schedule_results", "schedule_reservations", "schedule_result_heads", "classes"}
	for _, table := range tables {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	type operation struct {
		ID, Kind, Actor, ResourceKind, ResourceID string
		Epoch                                     int64
		Intent, Result                            []byte
	}
	rows, err := tx.Query(f.ctx, "SELECT id,kind,actor_id,resource_kind,resource_id,epoch,intent_body,result_body FROM app.live_operations WHERE resource_kind='class' AND resource_id=$1 ORDER BY id", f.class)
	if err != nil {
		t.Fatal(err)
	}
	var ops []operation
	for rows.Next() {
		var o operation
		if err = rows.Scan(&o.ID, &o.Kind, &o.Actor, &o.ResourceKind, &o.ResourceID, &o.Epoch, &o.Intent, &o.Result); err != nil {
			t.Fatal(err)
		}
		ops = append(ops, o)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, o := range ops {
		var in struct {
			Epoch        int64           `json:"epoch"`
			OperationID  string          `json:"operation_id"`
			Kind         string          `json:"kind"`
			ActorID      string          `json:"actor_id"`
			ResourceKind string          `json:"resource_kind"`
			ResourceID   string          `json:"resource_id"`
			Hash         string          `json:"request_sha256"`
			Authority    live.Authority  `json:"authority"`
			Request      json.RawMessage `json:"request"`
		}
		if err = json.Unmarshal(o.Intent, &in); err != nil {
			t.Fatal(err)
		}
		in.Request = replace(in.Request)
		oldID := o.ID
		if o.Kind == "schedule_result" {
			var result struct {
				RequestID string
				Result    scheduling.Result
			}
			if err = json.Unmarshal(in.Request, &result); err != nil {
				t.Fatal(err)
			}
			raw, e := json.Marshal(result)
			if e != nil {
				t.Fatal(e)
			}
			hash := sha256.Sum256(raw)
			o.ID = uuid.NewSHA1(uuid.NameSpaceOID, append([]byte("scheduling:result:v1|"+result.RequestID+"|"), hash[:]...)).String()
			in.OperationID = o.ID
		}
		digest := sha256.Sum256(append([]byte(o.Kind+"|"+o.Actor+"|"+o.ResourceKind+"|"+o.ResourceID+"|"), in.Request...))
		in.Hash = hex.EncodeToString(digest[:])
		o.Intent, err = json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		o.Result = replace(o.Result)
		if oldID != o.ID {
			_, err = tx.Exec(f.ctx, "INSERT INTO app.live_operations(id,kind,actor_id,resource_kind,resource_id,epoch,request_hash,intent_body,result_body,state,confirmed_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'confirmed',clock_timestamp()); UPDATE app.classes SET result_id=NULL WHERE result_id=$10; UPDATE app.schedule_results SET operation_id=$1 WHERE operation_id=$10; UPDATE app.schedule_result_heads SET operation_id=$1 WHERE operation_id=$10; UPDATE app.classes SET result_id=$1 WHERE id=$5; DELETE FROM app.live_operations WHERE id=$10", pgx.QueryExecModeSimpleProtocol, o.ID, o.Kind, o.Actor, o.ResourceKind, o.ResourceID, o.Epoch, digest[:], o.Intent, o.Result, oldID)
			delete(f.journal.records, oldID+"intent")
			delete(f.journal.records, oldID+"applied")
		} else {
			_, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET request_hash=$2,intent_body=$3,result_body=$4 WHERE id=$1", o.ID, digest[:], o.Intent, o.Result)
		}
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(o.Intent)
		receipt, err := json.Marshal(struct {
			Epoch  int64           `json:"epoch"`
			Hash   string          `json:"intent_sha256"`
			Result json.RawMessage `json:"result"`
		}{o.Epoch, hex.EncodeToString(hash[:]), o.Result})
		if err != nil {
			t.Fatal(err)
		}
		f.journal.records[o.ID+"intent"], f.journal.records[o.ID+"applied"] = string(o.Intent), string(receipt)
	}
	for _, table := range []string{"schedule_requests", "class_revisions", "schedule_dispatches", "schedule_results"} {
		if _, err = tx.Exec(f.ctx, "UPDATE app."+table+" SET body=convert_to(replace(replace(convert_from(body,'UTF8'),$1,$2),$3,$4),'UTF8')", start.Add(time.Hour).Format(time.RFC3339Nano), to.Add(time.Hour).Format(time.RFC3339Nano), start.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.schedule_reservations SET starts_at=starts_at+($2::timestamptz-$3::timestamptz),ends_at=ends_at+($2::timestamptz-$3::timestamptz) WHERE class_id=$1", f.class, to, start); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("synthetic schedule receipts", err)
	}
}
