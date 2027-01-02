package attachments

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"time"
)

type ScannerOptions struct {
	Network, Address, ConfigVersion, ParserPolicyVersion string
	MaxSignatureAge, Timeout                             time.Duration
	MaxBytes                                             int64
}
type Scanner interface {
	Scan(context.Context, FrozenObject, io.ReadCloser) (ScanEvidence, error)
}
type ClamdScanner struct {
	options ScannerOptions
	peerPID int
}

func NewClamdScanner(options ScannerOptions) (*ClamdScanner, error) {
	if options.ConfigVersion == "" || options.ParserPolicyVersion != "text-prose-v3" || options.MaxSignatureAge <= 0 || options.Timeout <= 0 || options.Timeout > 120*time.Second || options.MaxBytes <= 0 || options.MaxBytes > 250<<20 {
		return nil, ErrValidation
	}
	switch options.Network {
	case "unix":
		if !filepath.IsAbs(options.Address) {
			return nil, ErrValidation
		}
	case "tcp":
		host, _, err := net.SplitHostPort(options.Address)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || (!ip.IsLoopback() && !ip.IsPrivate()) {
			return nil, ErrValidation
		}
	default:
		return nil, ErrValidation
	}
	return &ClamdScanner{options: options}, nil
}

// VERSION cannot attest the effective daemon configuration or its continuity.
func (s *ClamdScanner) ReleaseReady() bool { return false }

func (s *ClamdScanner) Scan(ctx context.Context, object FrozenObject, source io.ReadCloser) (evidence ScanEvidence, err error) {
	if s == nil || source == nil {
		return ScanEvidence{}, ErrUnavailable
	}
	if !validHash(object.SHA256) || object.Bytes <= 0 || object.Bytes > s.options.MaxBytes {
		return ScanEvidence{}, ErrValidation
	}
	ctx, cancel := context.WithTimeout(ctx, s.options.Timeout)
	defer cancel()
	stopSource := context.AfterFunc(ctx, func() { _ = source.Close() })
	defer func() {
		stopSource()
		if closeErr := source.Close(); closeErr != nil {
			evidence = ScanEvidence{}
			err = errors.Join(err, fmt.Errorf("close scanned object: %w", closeErr))
		}
	}()
	before, err := s.version(ctx)
	if err != nil {
		return ScanEvidence{}, err
	}
	conn, closeConn, err := s.connect(ctx)
	if err != nil {
		return ScanEvidence{}, err
	}
	defer closeConn()
	if _, err = io.WriteString(conn, "zINSTREAM\x00"); err != nil {
		return ScanEvidence{}, fmt.Errorf("start malware scan: %w", err)
	}
	digest := sha256.New()
	parser := textInspector{supported: true}
	reader := io.LimitReader(contextReader{ctx, source}, object.Bytes+1)
	buffer := make([]byte, 16384)
	var length int64
	for {
		n, readErr := reader.Read(buffer)
		if n > 0 {
			length += int64(n)
			if length > object.Bytes {
				return ScanEvidence{}, ErrIntegrity
			}
			_, _ = digest.Write(buffer[:n])
			parser.consume(buffer[:n])
			if err = binary.Write(conn, binary.BigEndian, uint32(n)); err != nil {
				return ScanEvidence{}, fmt.Errorf("write scan chunk length: %w", err)
			}
			if _, err = conn.Write(buffer[:n]); err != nil {
				return ScanEvidence{}, fmt.Errorf("write scan chunk: %w", err)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return ScanEvidence{}, fmt.Errorf("read scan object: %w", readErr)
		}
		if n == 0 {
			return ScanEvidence{}, io.ErrNoProgress
		}
	}
	if length != object.Bytes || hex.EncodeToString(digest.Sum(nil)) != object.SHA256 {
		return ScanEvidence{}, ErrIntegrity
	}
	if err = binary.Write(conn, binary.BigEndian, uint32(0)); err != nil {
		return ScanEvidence{}, fmt.Errorf("finish scan stream: %w", err)
	}
	reply, err := scannerReply(conn)
	if err != nil {
		return ScanEvidence{}, err
	}
	malware := ""
	coverageAlert := ""
	switch {
	case reply == "stream: OK":
		malware = "clean"
	case strings.HasPrefix(reply, "stream: Heuristics.Encrypted.") && strings.HasSuffix(reply, " FOUND"):
		malware, coverageAlert = "incomplete", "encrypted"
	case strings.HasPrefix(reply, "stream: Heuristics.Limits.Exceeded") && strings.HasSuffix(reply, " FOUND"):
		malware, coverageAlert = "incomplete", "limit_exceeded"
	case strings.HasPrefix(reply, "stream: ") && strings.HasSuffix(reply, " FOUND"):
		malware = "infected"
	default:
		return ScanEvidence{}, ErrUnavailable
	}
	after, err := s.version(ctx)
	if err != nil {
		return ScanEvidence{}, err
	}
	if before != after {
		return ScanEvidence{}, ErrUnavailable
	}
	evidence = ScanEvidence{SHA256: object.SHA256, Bytes: length, Malware: malware, Coverage: "unsupported", EngineVersion: before.engine, SignatureVersion: before.signature, SignatureUpdatedAt: before.updated, ParserPolicyVersion: s.options.ParserPolicyVersion, FinishedAt: time.Now().UTC(), Reason: "format_requires_complete_inspection"}
	if parser.complete() {
		evidence.Coverage = "complete"
		evidence.Format = "text/plain"
		evidence.Reason = "runtime_configuration_unverified"
	}
	if coverageAlert != "" {
		evidence.Coverage, evidence.Reason, evidence.Format = coverageAlert, coverageAlert, ""
	}
	return evidence, nil
}

type scannerVersion struct {
	engine, signature string
	updated           time.Time
}

func (s *ClamdScanner) version(ctx context.Context) (scannerVersion, error) {
	conn, closeConn, err := s.connect(ctx)
	if err != nil {
		return scannerVersion{}, err
	}
	defer closeConn()
	if _, err = io.WriteString(conn, "zVERSION\x00"); err != nil {
		return scannerVersion{}, fmt.Errorf("request scanner version: %w", err)
	}
	reply, err := scannerReply(conn)
	if err != nil {
		return scannerVersion{}, err
	}
	parts := strings.Split(reply, "/")
	if len(parts) != 3 || !strings.HasPrefix(parts[0], "ClamAV ") || strings.TrimPrefix(parts[0], "ClamAV ") == "" || parts[1] == "" {
		return scannerVersion{}, ErrUnavailable
	}
	updated, err := time.Parse("Mon Jan _2 15:04:05 2006", parts[2])
	now := time.Now().UTC()
	if err != nil || updated.After(now) || !now.Before(updated.Add(s.options.MaxSignatureAge)) {
		return scannerVersion{}, ErrUnavailable
	}
	return scannerVersion{parts[0], parts[1], updated}, nil
}
func (s *ClamdScanner) connect(ctx context.Context) (net.Conn, func(), error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, s.options.Network, s.options.Address)
	if err != nil {
		return nil, nil, fmt.Errorf("connect private scanner: %w", err)
	}
	if s.peerPID > 0 {
		if err := verifyScannerPeer(conn, s.peerPID); err != nil {
			_ = conn.Close()
			return nil, nil, err
		}
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		_ = conn.Close()
		return nil, nil, ErrValidation
	}
	if err = conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	return conn, func() { stop(); _ = conn.Close() }, nil
}
func scannerReply(conn net.Conn) (string, error) {
	reader := bufio.NewReader(io.LimitReader(conn, 4097))
	reply, err := reader.ReadString(0)
	if err != nil || len(reply) > 4096 {
		return "", fmt.Errorf("read scanner result: %w", ErrUnavailable)
	}
	return strings.TrimSuffix(reply, "\x00"), nil
}

// Complete coverage means this restricted ASCII prose grammar, not arbitrary
// text decoding: lines <=512 bytes, words <=24 letters (lowercase, title case,
// or acronyms <=5), decimals <=8 digits, and the separators listed below.
// At most one decimal or hex-only word may occur between other prose words.
// Separators and stream chunks cannot reset that ambiguity check.
type textInspector struct {
	supported    bool
	token        []byte
	lineBytes    int
	letters      bool
	last         byte
	ambiguousRun int
}

func (p *textInspector) consume(data []byte) {
	for _, b := range data {
		if !p.supported {
			return
		}
		p.lineBytes++
		if b == '\n' {
			p.lineBytes = 0
		}
		if p.lineBytes > 512 {
			p.supported = false
			return
		}
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' {
			p.token = append(p.token, b)
			if len(p.token) > 24 {
				p.supported = false
				return
			}
		} else {
			p.finishToken()
			// Restrict complete coverage to prose grammar; other text needs a parser.
			if !strings.ContainsRune(" \t\r\n.,:;?!'()-", rune(b)) || b == '-' && p.last == '-' {
				p.supported = false
				return
			}
		}
		p.last = b
	}
}

func (p *textInspector) finishToken() {
	if len(p.token) == 0 {
		return
	}
	lower, upper, digits := 0, 0, 0
	hexOnly := true
	for _, b := range p.token {
		if !(b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F') {
			hexOnly = false
		}
		switch {
		case b >= 'a' && b <= 'z':
			lower++
		case b >= 'A' && b <= 'Z':
			upper++
		default:
			digits++
		}
	}
	word := digits == 0 && (upper == 0 || lower == 0 && upper <= 5 || upper == 1 && p.token[0] >= 'A' && p.token[0] <= 'Z')
	number := digits == len(p.token) && digits <= 8
	if !word && !number {
		p.supported = false
	}
	if number || word && hexOnly {
		p.ambiguousRun++
		if p.ambiguousRun > 1 {
			p.supported = false
		}
	} else if word {
		p.ambiguousRun = 0
	}
	if word {
		p.letters = true
	}
	p.token = p.token[:0]
}
func (p *textInspector) complete() bool {
	p.finishToken()
	return p.supported && p.letters
}
