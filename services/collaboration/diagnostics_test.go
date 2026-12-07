package collaboration

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProductionDiagnosticsPrivacyAndCorrelation(t *testing.T) {
	pool := integrationPool(t)
	var account string
	err := pool.QueryRow(t.Context(), `INSERT INTO accounts (issuer,subject,email)
 VALUES ('test','diagnostics','diagnostics@example.test') RETURNING id::text`).Scan(&account)
	if err != nil {
		t.Fatal(err)
	}
	token, err := createSession(t.Context(), pool, account, "native")
	if err != nil {
		t.Fatal(err)
	}

	type stream struct {
		Stream map[string]string `json:"stream"`
		Values [][2]string       `json:"values"`
	}
	events := make(chan stream, 16)
	var fail atomic.Bool
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username, password, auth := r.BasicAuth()
		raw, err := io.ReadAll(r.Body)
		if err != nil || !auth || username != "test" || password != "loki-secret" {
			t.Error("invalid Loki transport")
		}
		if strings.Contains(string(raw), "PRIVATE_") || strings.Contains(string(raw), token) {
			t.Error("private fixture escaped onto Loki wire")
		}
		if fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var body struct{ Streams []stream }
		if err := json.Unmarshal(raw, &body); err != nil || len(body.Streams) != 1 {
			t.Error("invalid Loki push envelope")
		} else {
			events <- body.Streams[0]
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer loki.Close()

	oidc, _ := testProvider(t)
	handler, err := NewServer(t.Context(), pool, Config{
		Origin: oidc.URL, Issuer: oidc.URL, ClientID: "test-client", ClientSecret: "test-secret", AllowLoopbackHTTP: true,
		Diagnostics: DiagnosticsConfig{loki.URL + "/loki/api/v1/push", "test", "loki-secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer handler.Close()

	do := func(method, path, bearer, payload string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != wantStatus {
			t.Fatalf("%s %s: got %d want %d", method, path, rr.Code, wantStatus)
		}
		return rr
	}

	const upload = "/v1/diagnostics/events"
	do("POST", upload, "", "{}", 401)
	do("POST", upload, token, "{}", 400)
	failure := do("POST", "/v1/assistant/interpret", token, `{"text":"PRIVATE_PROMPT"}`, 503)
	requestID := failure.Header().Get("X-Request-ID")
	batch := diagnosticBatch{Events: []map[string]any{{
		"schema_version": 2, "ts": time.Now().UTC().Format(time.RFC3339Nano),
		"session_id": "01888888-8888-0888-0888-888888888888", "sequence": 1, "app_version": "0.1.14",
		"area": "ai", "action": "inspect", "stage": "model_request", "outcome": "error",
		"server_request_id": requestID, "duration_ms": 25, "http_status": 503,
		"provider": "PRIVATE_EMAIL", "path": "PRIVATE_PATH", "token": token, "prompt": "PRIVATE_PROMPT",
	}}}
	payload, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}

	fail.Store(true)
	do("POST", upload, token, string(payload), 503)
	do("GET", "/v1/auth/options", "", "", 200)
	fail.Store(false)
	do("POST", upload, token, string(payload), 204)
	do("POST", upload, token, string(payload), 204)

	timeout := time.After(5 * time.Second)
	var desktopCount, correlatedServerCount int
	for desktopCount == 0 || correlatedServerCount == 0 {
		select {
		case pushed := <-events:
			if pushed.Stream["environment"] != "production" || len(pushed.Stream) != 2 {
				t.Fatal("only bounded service and environment labels should be pushed")
			}
			for _, value := range pushed.Values {
				line := value[1]
				if !strings.Contains(line, requestID) {
					continue
				}
				if pushed.Stream["service_name"] == "ayotbi" {
					desktopCount++
				} else if strings.Contains(line, `"error_code":"assistant_unavailable"`) &&
					strings.Contains(line, `"model_called":false`) {
					correlatedServerCount++
				}
			}
		case <-timeout:
			t.Fatal("missing desktop or server event in Loki")
		}
	}
	if desktopCount != 1 || len(events) != 0 {
		t.Fatal("same desktop event should be accepted only once")
	}
}

func TestDiagnosticValidationRejectsForgedMetadata(t *testing.T) {
	event := map[string]any{
		"schema_version": json.Number("2"), "sequence": json.Number("1"),
		"session_id": "01888888-8888-0888-0888-888888888888", "app_version": "0.1.14",
		"area": "app", "action": "lifecycle", "stage": "start", "outcome": "pending",
	}
	now := time.Now()
	event["ts"] = now.Add(-25 * time.Hour).Format(time.RFC3339Nano)
	if _, valid := validateDiagnostic(event, now); valid {
		t.Fatal("expired event accepted")
	}
	event["ts"] = now.Format(time.RFC3339Nano)
	event["action"] = "/Users/secret/path"
	if _, valid := validateDiagnostic(event, now); valid {
		t.Fatal("free text accepted in an enumerated field")
	}
}
