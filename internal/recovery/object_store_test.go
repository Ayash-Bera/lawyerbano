package recovery

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestRecoveryControlRealObjectHTTPUncertainWrites(t *testing.T) {
	var mu sync.Mutex
	objects := map[string][]byte{}
	creates := 0
	lost := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/control/")
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			type item struct {
				Key  string
				Size int
			}
			var entries []item
			for k, v := range objects {
				if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
					entries = append(entries, item{k, len(v)})
				}
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].Key < entries[j].Key })
			w.Header().Set("Content-Type", "application/xml")
			_ = xml.NewEncoder(w).Encode(struct {
				XMLName     xml.Name `xml:"ListBucketResult"`
				IsTruncated bool
				Contents    []item `xml:"Contents"`
			}{Contents: entries})
			return
		}
		switch r.Method {
		case http.MethodPut:
			b, err := io.ReadAll(io.LimitReader(r.Body, MaxControlBytes+1))
			if err != nil || len(b) > MaxControlBytes {
				w.WriteHeader(400)
				return
			}
			old, exists := objects[key]
			if r.Header.Get("If-None-Match") == "*" {
				if exists {
					w.WriteHeader(412)
					return
				}
			} else if !exists || r.Header.Get("If-Match") != "\""+DigestBytes(old)+"\"" {
				w.WriteHeader(412)
				return
			}
			objects[key] = b
			creates++
			if lost {
				w.WriteHeader(500)
				return
			}
			w.Header().Set("ETag", "\""+DigestBytes(b)+"\"")
		case http.MethodGet:
			b, ok := objects[key]
			if !ok {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(404)
				_, _ = io.WriteString(w, "<Error><Code>NoSuchKey</Code></Error>")
				return
			}
			w.Header().Set("ETag", "\""+DigestBytes(b)+"\"")
			w.Header().Set("Content-Length", fmt.Sprint(len(b)))
			_, _ = w.Write(b)
		default:
			w.WriteHeader(405)
		}
	}))
	defer server.Close()
	client := s3.New(s3.Options{Region: "local", BaseEndpoint: aws.String(server.URL), UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider("local-key", "local-secret", ""), HTTPClient: server.Client(), RetryMaxAttempts: 1, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired})
	r := &recoveryObjectsReader{client, "control"}
	w := &recoveryObjectsWriter{client, "control"}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b := Binding{"local-http", "b5070798-45ef-49ca-bac9-2247710ac749"}
	v, err := NewControlVerifier(r, b, map[string]ed25519.PublicKey{"operator": pub}, Head{})
	if err != nil {
		t.Fatal(err)
	}
	o, err := NewControlOperator(v, w, "operator", key, "operator")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	e := ControlEvent{Version: 1, Binding: b, Generation: 1, OperationID: "3904b686-34fd-473b-8dfa-c7d10f858782", Target: "source-local", Mode: Maintenance, Reason: "drill", Scopes: []Domain{Security, Finance, Live}, StartedAt: now, Deadline: now.Add(OperationBudget)}
	h, err := o.Advance(context.Background(), e, now)
	if err != nil {
		t.Fatal(err)
	}
	if h.Generation != 1 || creates != 2 {
		t.Fatalf("writes=%d head=%+v", creates, h)
	}
	if _, err := v.Current(context.Background()); err != nil {
		t.Fatal(err)
	}
	lost = false
	if _, err := o.Advance(context.Background(), e, now); err != nil || creates != 2 {
		t.Fatal("replay replaced original event", err)
	}
}

func TestRecoveryObjectReadRejectsTruncationAndOversize(t *testing.T) {
	for _, mode := range []string{"truncated", "oversize", "missing-etag"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode != "missing-etag" {
					w.Header().Set("ETag", "\"local\"")
				}
				if mode == "truncated" {
					w.Header().Set("Content-Length", "100")
				}
				_, _ = w.Write(bytes.Repeat([]byte("x"), 20))
			}))
			defer server.Close()
			client := s3.New(s3.Options{Region: "local", BaseEndpoint: aws.String(server.URL), UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider("local", "local", ""), HTTPClient: server.Client(), RetryMaxAttempts: 1})
			r := &recoveryObjectsReader{client, "control"}
			max := 100
			if mode == "oversize" {
				max = 10
			}
			if _, _, err := r.Get(context.Background(), "events/local.json", max); err == nil {
				t.Fatal("accepted", mode)
			}
		})
	}
}

func TestRecoveryIndependentJournalInventory(t *testing.T) {
	m := &memoryObjects{objects: map[string][]byte{}}
	j := testJournal(t, m)
	e := Evidence{OperationID: "3904b686-34fd-473b-8dfa-c7d10f858782", Kind: "role", Stage: "intent", Body: []byte(`{"epoch":1}`)}
	if err := j.Record(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	got, err := j.ReadInventory(context.Background(), 1)
	if err != nil || len(got) != 1 || got[0].OperationID != e.OperationID {
		t.Fatalf("independent inventory: %+v %v", got, err)
	}
	if err := j.Verify(context.Background(), 1, nil); err == nil {
		t.Fatal("SQL-only empty set accepted")
	}
}
