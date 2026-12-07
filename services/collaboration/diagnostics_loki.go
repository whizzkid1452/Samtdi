package collaboration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	diagnosticMaxBody    = 32 << 10
	diagnosticMaxBatch   = 32
	diagnosticByteBudget = 900_000 // Per minute, including both products and the Loki envelope.
	diagnosticSeenLimit  = 50_000
)

type DiagnosticsConfig struct {
	URL, Username, Token string
}

type diagnosticSink struct {
	config  DiagnosticsConfig
	client  *http.Client
	pending chan lokiEvent
	dropped atomic.Uint64
	cancel  context.CancelFunc
	done    chan struct{}

	mu            sync.Mutex
	minute        int64
	bytesUsed     int
	accounts      map[string]int
	accepted      map[string]struct{}
	acceptedOrder []string
	inflight      map[string]struct{}
}

func newDiagnosticSink(config DiagnosticsConfig, loopback bool) (*diagnosticSink, error) {
	if config == (DiagnosticsConfig{}) {
		return nil, nil
	}
	endpoint, err := url.Parse(config.URL)
	if err != nil || !validEndpoint(endpoint, loopback) || endpoint.Path != "/loki/api/v1/push" ||
		config.Username == "" || config.Token == "" {
		return nil, errors.New("invalid Loki diagnostics configuration")
	}
	ctx, cancel := context.WithCancel(context.Background())
	sink := &diagnosticSink{
		config: config,
		client: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		pending: make(chan lokiEvent, 512), cancel: cancel, done: make(chan struct{}),
		accepted: make(map[string]struct{}), inflight: make(map[string]struct{}),
	}
	go sink.run(ctx)
	return sink, nil
}

var errDiagnosticBudget = errors.New("diagnostic log budget exhausted")

func (s *diagnosticSink) resetBudget() {
	minute := time.Now().Unix() / 60
	if minute != s.minute {
		s.minute = minute
		s.bytesUsed = 0
		s.accounts = make(map[string]int)
	}
}

func (s *diagnosticSink) chargeAccount(account string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resetBudget()
	if (len(s.accounts) >= 2048 && s.accounts[account] == 0) || s.accounts[account] >= 12 {
		return false
	}
	s.accounts[account]++
	return true
}

func (s *diagnosticSink) push(ctx context.Context, service string, events []lokiEvent) error {
	type stream struct {
		Labels map[string]string `json:"stream"`
		Values [][2]string       `json:"values"`
	}
	entry := stream{Labels: map[string]string{"service_name": service, "environment": "production"}}
	slices.SortStableFunc(events, func(a, b lokiEvent) int { return a.at.Compare(b.at) })
	for _, event := range events {
		line, err := json.Marshal(event.line)
		if err != nil {
			return errors.New("encode diagnostic log line")
		}
		entry.Values = append(entry.Values, [2]string{strconv.FormatInt(event.at.UnixNano(), 10), string(line)})
	}
	body, err := json.Marshal(struct {
		Streams []stream `json:"streams"`
	}{[]stream{entry}})
	if err != nil {
		return errors.New("encode diagnostic log batch")
	}

	s.mu.Lock()
	s.resetBudget()
	if s.bytesUsed+len(body) > diagnosticByteBudget {
		s.mu.Unlock()
		return errDiagnosticBudget
	}
	s.bytesUsed += len(body)
	s.mu.Unlock()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.config.URL, bytes.NewReader(body))
	if err != nil {
		return errors.New("create Loki request")
	}
	request.SetBasicAuth(s.config.Username, s.config.Token)
	request.Header.Set("Content-Type", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		return errors.New("Loki request failed")
	}
	defer response.Body.Close()
	// Loki can return 260 when ingestion is administratively blocked.
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("Loki returned %d", response.StatusCode)
	}
	return nil
}

func (s *diagnosticSink) observe(line map[string]any) {
	if s == nil {
		return
	}
	at := time.Now().UTC()
	line["ts"] = at.Format(time.RFC3339Nano)
	select {
	case s.pending <- lokiEvent{at: at, line: line}:
	default:
		s.dropped.Add(1)
	}
}

func (s *diagnosticSink) run(ctx context.Context) {
	defer close(s.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	batch := make([]lokiEvent, 0, 64)
	flush := func() {
		if len(batch) > 0 {
			if err := s.push(ctx, "samtdi", batch); err != nil {
				slog.Warn("server diagnostics delivery failed", "reason", err.Error(), "lost", len(batch))
			}
			batch = batch[:0]
		}
		if lost := s.dropped.Swap(0); lost > 0 {
			slog.Warn("server diagnostics queue full", "lost", lost)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-s.pending:
			batch = append(batch, event)
			if len(batch) == cap(batch) {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func (s *diagnosticSink) reserve(events []lokiEvent) ([]lokiEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fresh := make([]lokiEvent, 0, len(events))
	for _, event := range events {
		id := event.identity()
		if _, pending := s.inflight[id]; pending {
			return nil, false
		}
		if _, duplicate := s.accepted[id]; !duplicate {
			fresh = append(fresh, event)
		}
	}
	if len(s.inflight)+len(fresh) > 128 {
		return nil, false
	}
	for _, event := range fresh {
		s.inflight[event.identity()] = struct{}{}
	}
	return fresh, true
}

func (s *diagnosticSink) release(events []lokiEvent, delivered bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, event := range events {
		id := event.identity()
		delete(s.inflight, id)
		if delivered {
			if len(s.acceptedOrder) == diagnosticSeenLimit {
				delete(s.accepted, s.acceptedOrder[0])
				s.acceptedOrder = s.acceptedOrder[1:]
			}
			s.accepted[id] = struct{}{}
			s.acceptedOrder = append(s.acceptedOrder, id)
		}
	}
}

func (s *Server) uploadDiagnostics(w http.ResponseWriter, r *http.Request) {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") || !tokenPattern.MatchString(token) {
		problem(w, http.StatusUnauthorized, "authentication_required")
		return
	}
	session, err := s.authenticate(r, false)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		problem(w, http.StatusUnauthorized, "authentication_required")
		return
	case err != nil:
		internal(w, "authenticate_diagnostics", err)
		return
	case session.Kind != "native":
		problem(w, http.StatusForbidden, "native_session_required")
		return
	}

	sink := s.diagnostics
	if sink == nil {
		problem(w, http.StatusServiceUnavailable, "diagnostics_unavailable")
		return
	}
	if !sink.chargeAccount(session.AccountID) {
		w.Header().Set("Retry-After", "60")
		problem(w, http.StatusTooManyRequests, "diagnostics_rate_limited")
		return
	}

	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, diagnosticMaxBody))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	var batch diagnosticBatch
	if decoder.Decode(&batch) != nil || decoder.Decode(new(any)) != io.EOF ||
		len(batch.Events) == 0 || len(batch.Events) > diagnosticMaxBatch {
		problem(w, http.StatusBadRequest, "invalid_diagnostic_batch")
		return
	}

	now := time.Now()
	events := make([]lokiEvent, 0, len(batch.Events))
	unique := make(map[string]bool, len(batch.Events))
	for _, raw := range batch.Events {
		event, ok := validateDiagnostic(raw, now)
		if !ok {
			problem(w, http.StatusBadRequest, "invalid_diagnostic_event")
			return
		}
		if id := event.identity(); !unique[id] {
			unique[id] = true
			// Keep the origin time in the JSON while using collection time for Loki ordering.
			event.at = now
			events = append(events, event)
		}
	}
	fresh, available := sink.reserve(events)
	if !available {
		w.Header().Set("Retry-After", "5")
		problem(w, http.StatusTooManyRequests, "diagnostics_busy")
		return
	}
	if len(fresh) > 0 {
		err := sink.push(r.Context(), "ayotbi", fresh)
		sink.release(fresh, err == nil)
		if err != nil {
			slog.Warn("desktop diagnostics delivery failed", "reason", err.Error())
			problem(w, http.StatusServiceUnavailable, "diagnostics_delivery_failed")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
