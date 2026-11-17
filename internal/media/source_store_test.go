package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

var sourceStoreNow = time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)

type sourceTransport func(*http.Request) (*http.Response, error)

func (f sourceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type sourceFixture struct {
	t                              *testing.T
	object                         ObjectSpec
	data                           []byte
	parts                          []PartReceipt
	metadata                       http.Header
	calls                          map[string]int
	exists                         bool
	lose                           string
	change                         func(string, *http.Response)
	checksums                      bool
	version                        string
	requestedRange, requestedMatch string
}

func sourceFixtureStore(t *testing.T, size int64) (*S3SourceStore, *sourceFixture) {
	t.Helper()
	source := live.RecordingIdentity{AccountID: "provider-account", OwnerID: "owner", MeetingID: "meeting", OccurrenceID: "occurrence", FileID: "file"}
	key, err := SourceKey("local", source)
	if err != nil {
		t.Fatal(err)
	}
	f := &sourceFixture{t: t, calls: make(map[string]int), metadata: make(http.Header)}
	f.object = ObjectSpec{Environment: "local", SourceKey: key, Source: source, SourceValidator: "original-validator", Generation: 7, Bucket: "private-source", Key: "media/sources/local/" + key + "/7", Size: size}
	s, err := NewSourceStore(SourceStoreConfig{AccountID: strings.Repeat("a", 32), AccessKeyID: "synthetic-key", SecretAccessKey: "synthetic-secret", Bucket: "private-source", Environment: "local"}, sourceTransport(f.roundTrip), func() time.Time { return sourceStoreNow })
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatal("constructor dispatched")
	}
	return s, f
}

func sourceXML(value string) string {
	var out bytes.Buffer
	_ = xml.EscapeText(&out, []byte(value))
	return out.String()
}

func sourceResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}
}

func (f *sourceFixture) roundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != strings.Repeat("a", 32)+".r2.cloudflarestorage.com" || r.URL.Path != "/"+f.object.Bucket+"/"+f.object.Key || r.Header.Get("Authorization") == "" {
		f.t.Error("request escaped fixed authenticated storage endpoint")
		return nil, errors.New("private diagnostic")
	}
	q := r.URL.Query()
	stage := ""
	var out *http.Response
	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		stage = "begin"
		for k, values := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-amz-meta-") {
				f.metadata[k] = append([]string(nil), values...)
			}
		}
		out = sourceResponse(r, 200, "<InitiateMultipartUploadResult><Bucket>private-source</Bucket><Key>"+sourceXML(f.object.Key)+"</Key><UploadId>upload-7</UploadId></InitiateMultipartUploadResult>")
	case r.Method == http.MethodPut && q.Get("uploadId") == "upload-7":
		stage = "part"
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if int64(len(body)) != r.ContentLength {
			f.t.Error("upload length mismatch")
		}
		f.data = append([]byte(nil), body...)
		sum := sha256.Sum256(body)
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.parts = append(f.parts, PartReceipt{Number: n, Offset: int64(n-1) * TransferPartBytes, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]), ETag: fmt.Sprintf("\"part-%d\"", n)})
		out = sourceResponse(r, 200, "")
		out.Header.Set("ETag", f.parts[len(f.parts)-1].ETag)
	case r.Method == http.MethodGet && q.Get("uploadId") == "upload-7":
		stage = "parts"
		if q.Get("max-parts") != "1000" {
			f.t.Error("missing bounded page size")
		}
		marker := q.Get("part-number-marker")
		start, _ := strconv.Atoi(marker)
		end := min(start+1000, len(f.parts))
		var body strings.Builder
		fmt.Fprintf(&body, "<ListPartsResult><Bucket>private-source</Bucket><Key>%s</Key><UploadId>upload-7</UploadId><PartNumberMarker>%d</PartNumberMarker><MaxParts>1000</MaxParts><IsTruncated>%t</IsTruncated>", sourceXML(f.object.Key), start, end < len(f.parts))
		if end < len(f.parts) {
			fmt.Fprintf(&body, "<NextPartNumberMarker>%d</NextPartNumberMarker>", end)
		}
		for _, part := range f.parts[start:end] {
			fmt.Fprintf(&body, "<Part><PartNumber>%d</PartNumber><ETag>%s</ETag><Size>%d</Size>", part.Number, sourceXML(part.ETag), part.Size)
			if f.checksums {
				raw, _ := hex.DecodeString(part.SHA256)
				fmt.Fprintf(&body, "<ChecksumSHA256>%s</ChecksumSHA256>", base64.StdEncoding.EncodeToString(raw))
			}
			body.WriteString("</Part>")
		}
		body.WriteString("</ListPartsResult>")
		out = sourceResponse(r, 200, body.String())
	case r.Method == http.MethodPost && q.Get("uploadId") == "upload-7":
		stage = "complete"
		if r.Header.Get("If-None-Match") != "*" {
			f.t.Error("completion permits replacement")
		}
		var completed struct {
			Parts []struct {
				Number int    `xml:"PartNumber"`
				ETag   string `xml:"ETag"`
			} `xml:"Part"`
		}
		if xml.NewDecoder(r.Body).Decode(&completed) != nil || len(completed.Parts) != len(f.parts) {
			f.t.Error("incomplete completion body")
		}
		for i, p := range completed.Parts {
			if i >= len(f.parts) || p.Number != f.parts[i].Number || p.ETag != f.parts[i].ETag {
				f.t.Error("changed completion association")
			}
		}
		f.exists = true
		out = sourceResponse(r, 200, "<CompleteMultipartUploadResult><Bucket>private-source</Bucket><Key>"+sourceXML(f.object.Key)+"</Key><ETag>&quot;object-7&quot;</ETag></CompleteMultipartUploadResult>")
		if f.version != "" {
			out.Header.Set("x-amz-version-id", f.version)
		}
	case r.Method == http.MethodHead:
		stage = "inspect"
		if !f.exists {
			out = sourceResponse(r, 404, "")
			break
		}
		out = sourceResponse(r, 200, "")
		out.ContentLength = f.object.Size
		out.Header.Set("Content-Length", strconv.FormatInt(f.object.Size, 10))
		out.Header.Set("ETag", "\"object-7\"")
		if f.version != "" {
			out.Header.Set("x-amz-version-id", f.version)
		}
		for k, v := range f.metadata {
			out.Header[k] = v
		}
	case r.Method == http.MethodGet:
		stage = "read"
		f.requestedRange, f.requestedMatch = r.Header.Get("Range"), r.Header.Get("If-Match")
		if f.version != "" && q.Get("versionId") != f.version {
			f.t.Error("unpinned version")
		}
		var from, to int64
		if _, err := fmt.Sscanf(f.requestedRange, "bytes=%d-%d", &from, &to); err != nil || from < 0 || to >= int64(len(f.data)) {
			return nil, errors.New("invalid range")
		}
		out = sourceResponse(r, 206, string(f.data[from:to+1]))
		out.Header.Set("Content-Length", strconv.FormatInt(out.ContentLength, 10))
		out.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, to, f.object.Size))
		out.Header.Set("ETag", "\"object-7\"")
		if f.version != "" {
			out.Header.Set("x-amz-version-id", f.version)
		}
		for k, v := range f.metadata {
			out.Header[k] = v
		}
	default:
		f.t.Errorf("unexpected method %s", r.Method)
		return nil, errors.New("unexpected request")
	}
	f.calls[stage]++
	if stage == f.lose {
		out.Body.Close()
		return sourceResponse(r, 503, "<Error><Code>InternalError</Code><Message>private-secret-diagnostic</Message></Error>"), nil
	}
	if f.change != nil {
		f.change(stage, out)
	}
	return out, nil
}

func sourceBegin(t *testing.T, s *S3SourceStore, f *sourceFixture) UploadCheckpoint {
	t.Helper()
	u, err := s.Begin(context.Background(), f.object)
	if err != nil || u.Object != f.object || u.Generation != 7 || u.UploadID != "upload-7" {
		t.Fatalf("frozen begin: %v, %v", u, err)
	}
	return u
}

func sourceUpload(t *testing.T, s *S3SourceStore, f *sourceFixture, data []byte) (UploadCheckpoint, PartReceipt) {
	t.Helper()
	u := sourceBegin(t, s, f)
	h := sha256.Sum256(data)
	p, err := s.WritePart(context.Background(), u, 1, bytes.NewReader(data), int64(len(data)), hex.EncodeToString(h[:]))
	if err != nil || p.Number != 1 || p.Offset != 0 || p.Size != int64(len(data)) || p.SHA256 != hex.EncodeToString(h[:]) || p.ETag != "\"part-1\"" {
		t.Fatalf("part: %+v %v", p, err)
	}
	return u, p
}

func TestSourceStoreSDKLifecycle(t *testing.T) {
	data := []byte("private original media bytes")
	s, f := sourceFixtureStore(t, int64(len(data)))
	u, p := sourceUpload(t, s, f, data)
	r, err := s.Complete(context.Background(), u, []PartReceipt{p})
	if err != nil || r.Object != f.object || r.Size != int64(len(data)) || r.ETag != "\"object-7\"" || r.ObservedAt != sourceStoreNow {
		t.Fatalf("completion: %+v %v", r, err)
	}
	b, err := s.ReadRange(context.Background(), r, 3, 8)
	if err != nil {
		t.Fatal(err)
	}
	got, readErr := io.ReadAll(b)
	closeErr := b.Close()
	if readErr != nil || closeErr != nil || string(got) != string(data[3:11]) || f.requestedRange != "bytes=3-10" || f.requestedMatch != r.ETag {
		t.Fatalf("readback: %q %v %v", got, readErr, closeErr)
	}
	if f.calls["begin"] != 1 || f.calls["part"] != 1 || f.calls["complete"] != 1 || f.calls["parts"] != 1 {
		t.Fatal("mutation or inventory counts", f.calls)
	}
}

func TestSourceStoreLargeInventories(t *testing.T) {
	for _, count := range []int{1000, 1001, 2048} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			s, f := sourceFixtureStore(t, int64(count)*TransferPartBytes)
			u := sourceBegin(t, s, f)
			for n := 1; n <= count; n++ {
				f.parts = append(f.parts, PartReceipt{Number: n, Offset: int64(n-1) * TransferPartBytes, Size: TransferPartBytes, SHA256: strings.Repeat("b", 64), ETag: fmt.Sprintf("\"part-%d\"", n)})
			}
			var pages []PartPage
			cursor := ""
			for {
				page, err := s.Parts(context.Background(), u, cursor)
				if err != nil {
					t.Fatal(err)
				}
				if page.Upload != u || page.Cursor != cursor || len(page.Parts) > 1000 {
					t.Fatal("page binding changed")
				}
				for _, p := range page.Parts {
					if p.SHA256 != nil {
						t.Fatal("invented provider checksum")
					}
				}
				pages = append(pages, page)
				if page.Terminal {
					if page.NextCursor != "" {
						t.Fatal("terminal continuation")
					}
					break
				}
				cursor = page.NextCursor
				if len(pages) > 3 {
					t.Fatal("nonterminating pagination")
				}
			}
			parts, err := ReconcileParts(u, f.parts, pages)
			if err != nil || len(parts) != count {
				t.Fatal("reconcile", err)
			}
			if _, err = s.Complete(context.Background(), u, parts); err != nil {
				t.Fatal("complete", err)
			}
			if f.calls["complete"] != 1 || f.calls["parts"] != 2*((count+999)/1000) {
				t.Fatal("incomplete fresh inventory", f.calls)
			}
		})
	}
}

func TestSourceStoreUnknownMutationsNeverRetry(t *testing.T) {
	for _, stage := range []string{"begin", "part", "complete"} {
		t.Run(stage, func(t *testing.T) {
			data := []byte("content")
			s, f := sourceFixtureStore(t, int64(len(data)))
			var err error
			switch stage {
			case "begin":
				f.lose = stage
				_, err = s.Begin(context.Background(), f.object)
			case "part":
				u := sourceBegin(t, s, f)
				f.lose = stage
				sum := sha256.Sum256(data)
				_, err = s.WritePart(context.Background(), u, 1, bytes.NewReader(data), int64(len(data)), hex.EncodeToString(sum[:]))
			case "complete":
				u, p := sourceUpload(t, s, f, data)
				f.lose = stage
				_, err = s.Complete(context.Background(), u, []PartReceipt{p})
			}
			if !errors.Is(err, ErrProviderUncertain) || strings.Contains(err.Error(), "private") || f.calls[stage] != 1 {
				t.Fatalf("unknown outcome: %v %v", err, f.calls)
			}
			if stage == "complete" {
				v, inspectErr := s.Inspect(context.Background(), f.object)
				if inspectErr != nil || v.Exists == nil || !*v.Exists || v.Receipt == nil || v.Receipt.Object != f.object || f.calls["complete"] != 1 {
					t.Fatal("read-only recovery", v, inspectErr)
				}
			}
		})
	}
}

func sourceReplaceBody(t *testing.T, out *http.Response, edit func(string) string) {
	t.Helper()
	b, err := io.ReadAll(out.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = out.Body.Close()
	body := edit(string(b))
	out.Body = io.NopCloser(strings.NewReader(body))
	out.ContentLength = int64(len(body))
}

func TestSourceStoreValidationBeforeDispatch(t *testing.T) {
	c := SourceStoreConfig{AccountID: strings.Repeat("a", 32), AccessKeyID: "key", SecretAccessKey: "secret", Bucket: "private-source", Environment: "local"}
	for _, change := range []func(*SourceStoreConfig){
		func(v *SourceStoreConfig) { v.AccountID = strings.Repeat("A", 32) },
		func(v *SourceStoreConfig) { v.AccountID = "https://foreign.invalid" },
		func(v *SourceStoreConfig) { v.AccessKeyID = "" },
		func(v *SourceStoreConfig) { v.SecretAccessKey = "secret\nheader" },
		func(v *SourceStoreConfig) { v.Bucket = "../foreign" },
		func(v *SourceStoreConfig) { v.Environment = "local/../prod" },
	} {
		bad := c
		change(&bad)
		if _, err := NewSourceStore(bad, sourceTransport(func(*http.Request) (*http.Response, error) { t.Fatal("constructor dispatched"); return nil, nil }), func() time.Time { return sourceStoreNow }); err != ErrValidation {
			t.Fatalf("config: %v", err)
		}
	}
	for _, clock := range []func() time.Time{nil, func() time.Time { return time.Time{} }, func() time.Time { return sourceStoreNow.In(time.FixedZone("offset", 3600)) }} {
		if _, err := NewSourceStore(c, nil, clock); err != ErrValidation {
			t.Fatalf("clock: %v", err)
		}
	}
	s, f := sourceFixtureStore(t, 7)
	for _, change := range []func(*ObjectSpec){
		func(v *ObjectSpec) { v.Bucket = "other-bucket" },
		func(v *ObjectSpec) { v.Key += "/extra" },
		func(v *ObjectSpec) { v.Generation++ },
		func(v *ObjectSpec) { v.Source.FileID = "other-file" },
		func(v *ObjectSpec) { v.SourceValidator = "" },
		func(v *ObjectSpec) { v.Size = MaximumSourceBytes + 1 },
		func(v *ObjectSpec) { v.Environment = "other" },
	} {
		bad := f.object
		change(&bad)
		if u, err := s.Begin(context.Background(), bad); err != ErrValidation || u != (UploadCheckpoint{}) {
			t.Fatalf("object accepted: %v", err)
		}
	}
	if _, err := s.Begin(nil, f.object); err != ErrValidation {
		t.Fatal(err)
	}
	var absent *S3SourceStore
	if _, err := absent.Begin(context.Background(), f.object); err != ErrUnavailable {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	u := UploadCheckpoint{Object: f.object, UploadID: "upload-7", Generation: 7}
	r := ObjectReceipt{Object: f.object, ETag: "\"object-7\"", Size: 7, ObservedAt: sourceStoreNow}
	operations := []func() error{
		func() error { _, err := s.Begin(ctx, f.object); return err },
		func() error {
			_, err := s.WritePart(ctx, u, 1, strings.NewReader("content"), 7, strings.Repeat("a", 64))
			return err
		},
		func() error { _, err := s.Parts(ctx, u, ""); return err },
		func() error { _, err := s.Complete(ctx, u, nil); return err },
		func() error { _, err := s.Inspect(ctx, f.object); return err },
		func() error { _, err := s.ReadRange(ctx, r, 0, 7); return err },
	}
	for _, run := range operations {
		if err := run(); err != context.Canceled {
			t.Fatal(err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatal("invalid input dispatched", f.calls)
	}
}

func TestSourceStorePartBytesBeforeMutation(t *testing.T) {
	for _, body := range []string{"conten", "content!", "changed"} {
		t.Run(body, func(t *testing.T) {
			s, f := sourceFixtureStore(t, 7)
			u := sourceBegin(t, s, f)
			h := sha256.Sum256([]byte("content"))
			if p, err := s.WritePart(context.Background(), u, 1, strings.NewReader(body), 7, hex.EncodeToString(h[:])); err != ErrValidation || p != (PartReceipt{}) {
				t.Fatalf("part mismatch: %+v %v", p, err)
			}
			if f.calls["part"] != 0 {
				t.Fatal("unverified bytes dispatched")
			}
		})
	}
	s, f := sourceFixtureStore(t, 7)
	u := sourceBegin(t, s, f)
	for _, number := range []int{0, -1, 2, 2049} {
		if _, err := s.WritePart(context.Background(), u, number, strings.NewReader("content"), 7, strings.Repeat("a", 64)); err != ErrValidation {
			t.Fatal(err)
		}
	}
	bad := u
	bad.Generation++
	if _, err := s.Parts(context.Background(), bad, ""); err != ErrValidation {
		t.Fatal(err)
	}
	if f.calls["part"] != 0 || f.calls["parts"] != 0 {
		t.Fatal("invalid checkpoint dispatched")
	}
}

func TestSourceStoreProviderChecksumObservations(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		t.Run(strconv.FormatBool(mismatch), func(t *testing.T) {
			data := []byte("content")
			h := sha256.Sum256(data)
			s, f := sourceFixtureStore(t, 7)
			u := sourceBegin(t, s, f)
			f.change = func(stage string, out *http.Response) {
				if stage == "part" {
					sum := h
					if mismatch {
						sum[0] ^= 1
					}
					out.Header.Set("x-amz-checksum-sha256", base64.StdEncoding.EncodeToString(sum[:]))
				}
			}
			p, err := s.WritePart(context.Background(), u, 1, bytes.NewReader(data), 7, hex.EncodeToString(h[:]))
			if mismatch {
				if !errors.Is(err, ErrProviderUncertain) || p != (PartReceipt{}) || f.calls["part"] != 1 {
					t.Fatalf("mismatch: %+v %v", p, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			f.checksums = true
			page, err := s.Parts(context.Background(), u, "")
			if err != nil || len(page.Parts) != 1 || page.Parts[0].SHA256 == nil || *page.Parts[0].SHA256 != p.SHA256 {
				t.Fatalf("observed checksum: %+v %v", page, err)
			}
		})
	}
}

func TestSourceStoreInventoryRejectsBeforeCompletion(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"missing-terminal", "<IsTruncated>false</IsTruncated>", ""},
		{"missing-marker", "<IsTruncated>false</IsTruncated>", "<IsTruncated>true</IsTruncated>"},
		{"repeated-marker", "<IsTruncated>false</IsTruncated>", "<IsTruncated>true</IsTruncated><NextPartNumberMarker>0</NextPartNumberMarker>"},
		{"terminal-marker", "<IsTruncated>false</IsTruncated>", "<IsTruncated>false</IsTruncated><NextPartNumberMarker>1</NextPartNumberMarker>"},
		{"foreign-upload", "<UploadId>upload-7</UploadId>", "<UploadId>foreign</UploadId>"},
		{"foreign-bucket", "<Bucket>private-source</Bucket>", "<Bucket>foreign</Bucket>"},
		{"wrong-input-marker", "<PartNumberMarker>0</PartNumberMarker>", "<PartNumberMarker>1</PartNumberMarker>"},
		{"wrong-number", "<PartNumber>1</PartNumber>", "<PartNumber>2</PartNumber>"},
		{"wrong-size", "<Size>7</Size>", "<Size>6</Size>"},
		{"wrong-etag", "part-1", "changed"},
		{"malformed-checksum", "</Part>", "<ChecksumSHA256>invalid</ChecksumSHA256></Part>"},
		{"changed-checksum", "</Part>", "<ChecksumSHA256>" + base64.StdEncoding.EncodeToString(make([]byte, 32)) + "</ChecksumSHA256></Part>"},
		{"premature-terminal", "<Part><PartNumber>1</PartNumber><ETag>&#34;part-1&#34;</ETag><Size>7</Size></Part>", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := sourceFixtureStore(t, 7)
			u, p := sourceUpload(t, s, f, []byte("content"))
			f.change = func(stage string, out *http.Response) {
				if stage == "parts" {
					sourceReplaceBody(t, out, func(body string) string {
						if !strings.Contains(body, tc.from) {
							t.Fatalf("fixture text not found: %s", tc.name)
						}
						return strings.ReplaceAll(body, tc.from, tc.to)
					})
				}
			}
			if r, err := s.Complete(context.Background(), u, []PartReceipt{p}); err == nil || r != (ObjectReceipt{}) {
				t.Fatalf("accepted bad inventory: %+v %v", r, err)
			}
			if f.calls["parts"] != 1 || f.calls["complete"] != 0 {
				t.Fatal("completed or retried invalid inventory", f.calls)
			}
		})
	}
}

func TestSourceStoreCursorAndRetainedIdentity(t *testing.T) {
	s, f := sourceFixtureStore(t, 2*TransferPartBytes)
	u := sourceBegin(t, s, f)
	cursor, err := PartCursor(u, 1)
	if err != nil {
		t.Fatal(err)
	}
	foreign := u
	foreign.UploadID = "other"
	for _, token := range []string{cursor + "=", strings.Repeat("x", 1025)} {
		if _, err := s.Parts(context.Background(), u, token); err != ErrValidation {
			t.Fatal(err)
		}
	}
	if _, err := s.Parts(context.Background(), foreign, cursor); err != ErrValidation {
		t.Fatal(err)
	}
	if f.calls["parts"] != 0 {
		t.Fatal("foreign cursor dispatched")
	}
	s, f = sourceFixtureStore(t, 7)
	u, p := sourceUpload(t, s, f, []byte("content"))
	p.ETag = "\"other\""
	if _, err := s.Complete(context.Background(), u, []PartReceipt{p}); err != ErrConflict {
		t.Fatal(err)
	}
	if f.calls["complete"] != 0 {
		t.Fatal("retained receipt ignored")
	}
}

func sourceCompleted(t *testing.T, version string) (*S3SourceStore, *sourceFixture, ObjectReceipt) {
	t.Helper()
	s, f := sourceFixtureStore(t, 7)
	f.version = version
	u, p := sourceUpload(t, s, f, []byte("content"))
	r, err := s.Complete(context.Background(), u, []PartReceipt{p})
	if err != nil {
		t.Fatal(err)
	}
	return s, f, r
}

func TestSourceStoreInspectionAndVersion(t *testing.T) {
	s, f := sourceFixtureStore(t, 7)
	missing, err := s.Inspect(context.Background(), f.object)
	if err != nil || missing.Exists == nil || *missing.Exists || missing.Receipt != nil || missing.ObservedAt != sourceStoreNow {
		t.Fatalf("absence: %+v %v", missing, err)
	}
	s, f, r := sourceCompleted(t, "version-7")
	b, err := s.ReadRange(context.Background(), r, 0, 7)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(b)
	_ = b.Close()
	if err != nil || string(got) != "content" || r.Version != "version-7" || f.requestedMatch != r.ETag {
		t.Fatal("version read", err)
	}
	for _, header := range []string{"ETag", "Content-Length", "x-amz-meta-source-binding"} {
		t.Run(header, func(t *testing.T) {
			f.change = func(stage string, out *http.Response) {
				if stage == "inspect" {
					out.Header.Del(header)
					if header == "Content-Length" {
						out.ContentLength = -1
					}
				}
			}
			if out, err := s.Inspect(context.Background(), f.object); err == nil || out.Exists != nil || out.Receipt != nil {
				t.Fatalf("unbound observation: %+v %v", out, err)
			}
		})
	}
}

func TestSourceStoreRangeResponseIntegrity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*http.Response)
	}{
		{"whole-object-response", func(out *http.Response) { out.StatusCode = 200 }},
		{"wrong-range", func(out *http.Response) { out.Header.Set("Content-Range", "bytes 0-6/8") }},
		{"wrong-length", func(out *http.Response) { out.Header.Set("Content-Length", "6"); out.ContentLength = 6 }},
		{"changed-etag", func(out *http.Response) { out.Header.Set("ETag", "\"replacement\"") }},
		{"changed-version", func(out *http.Response) { out.Header.Set("x-amz-version-id", "replacement") }},
		{"changed-generation", func(out *http.Response) { out.Header.Set("x-amz-meta-source-binding", strings.Repeat("b", 64)) }},
		{"encoded-body", func(out *http.Response) { out.Header.Set("Content-Encoding", "gzip") }},
		{"precondition", func(out *http.Response) { out.StatusCode = 412 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, r := sourceCompleted(t, "version-7")
			f.change = func(stage string, out *http.Response) {
				if stage == "read" {
					tc.change(out)
				}
			}
			body, err := s.ReadRange(context.Background(), r, 0, 7)
			if body != nil {
				_ = body.Close()
				t.Fatal("returned changed object bytes")
			}
			if err == nil || strings.Contains(err.Error(), "replacement") || f.calls["read"] != 1 {
				t.Fatalf("range failure: %v", err)
			}
		})
	}
	for _, body := range []string{"conten", "content!"} {
		t.Run(body, func(t *testing.T) {
			s, f, r := sourceCompleted(t, "")
			f.change = func(stage string, out *http.Response) {
				if stage == "read" {
					_ = out.Body.Close()
					out.Body = io.NopCloser(strings.NewReader(body))
				}
			}
			reader, err := s.ReadRange(context.Background(), r, 0, 7)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(reader)
			_ = reader.Close()
			if !errors.Is(err, ErrConflict) || len(got) > 7 {
				t.Fatalf("range framing: %d %v", len(got), err)
			}
		})
	}
}

type sourceBlockingBody struct {
	started, closed chan struct{}
	start, close    sync.Once
	closes          atomic.Int32
}

func sourceBlocked() *sourceBlockingBody {
	return &sourceBlockingBody{started: make(chan struct{}), closed: make(chan struct{})}
}
func (b *sourceBlockingBody) Read([]byte) (int, error) {
	b.start.Do(func() { close(b.started) })
	<-b.closed
	return 0, errors.New("private blocked body")
}
func (b *sourceBlockingBody) Close() error {
	b.close.Do(func() { b.closes.Add(1); close(b.closed) })
	return nil
}

func TestSourceStoreCancellationClosesBlockedStreams(t *testing.T) {
	for _, stage := range []string{"input", "control", "range"} {
		t.Run(stage, func(t *testing.T) {
			s, f, receipt := sourceCompleted(t, "")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			blocked := sourceBlocked()
			defer blocked.Close()
			f.change = func(kind string, out *http.Response) {
				if stage == "control" && kind == "inspect" || stage == "range" && kind == "read" {
					_ = out.Body.Close()
					out.Body = blocked
				}
			}
			result := make(chan error, 1)
			go func() {
				switch stage {
				case "input":
					u := UploadCheckpoint{Object: f.object, Generation: 7, UploadID: "upload-7"}
					_, err := s.WritePart(ctx, u, 1, blocked, 7, strings.Repeat("a", 64))
					result <- err
				case "control":
					_, err := s.Inspect(ctx, f.object)
					result <- err
				case "range":
					r, err := s.ReadRange(ctx, receipt, 0, 7)
					if err == nil {
						_, err = io.ReadAll(r)
						_ = r.Close()
					}
					result <- err
				}
			}()
			select {
			case <-blocked.started:
			case <-time.After(2 * time.Second):
				t.Fatal("read did not start")
			}
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "private") {
					t.Fatalf("cancellation: %v", err)
				}
			case <-time.After(2 * time.Second):
				_ = blocked.Close()
				<-result
				t.Fatal("cancellation left reader blocked")
			}
			if blocked.closes.Load() != 1 {
				t.Fatal("stream not closed")
			}
		})
	}
}

func TestSourceStoreResponseBoundsAndRedirect(t *testing.T) {
	for _, kind := range []string{"body", "headers", "redirect", "embedded-error"} {
		t.Run(kind, func(t *testing.T) {
			s, f := sourceFixtureStore(t, 7)
			f.change = func(stage string, out *http.Response) {
				if stage != "begin" {
					return
				}
				switch kind {
				case "body":
					sourceReplaceBody(t, out, func(string) string { return strings.Repeat("x", (1<<20)+1) })
				case "headers":
					out.Header.Set("Oversized", strings.Repeat("x", (64<<10)+1))
				case "redirect":
					out.StatusCode = 307
					out.Header.Set("Location", "https://foreign.invalid/private")
				case "embedded-error":
					sourceReplaceBody(t, out, func(string) string {
						return "<Error><Code>InternalError</Code><Message>private-diagnostic</Message></Error>"
					})
				}
			}
			if _, err := s.Begin(context.Background(), f.object); !errors.Is(err, ErrProviderUncertain) || strings.Contains(err.Error(), "private") {
				t.Fatalf("unsafe response: %v", err)
			}
			if f.calls["begin"] != 1 {
				t.Fatal("response retried", f.calls)
			}
		})
	}
}
