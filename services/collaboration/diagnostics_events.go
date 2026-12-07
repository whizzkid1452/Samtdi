package collaboration

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
)

const diagnosticsRoute = "POST /v1/diagnostics/events"

type diagnosticBatch struct {
	Events []map[string]any `json:"events"`
}

type lokiEvent struct {
	at   time.Time
	line map[string]any
}

var diagnosticUUID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
var diagnosticVersion = regexp.MustCompile(`^[0-9]{1,5}\.[0-9]{1,5}\.[0-9]{1,5}$`)

var diagnosticActions = map[string]string{
	"app": "lifecycle update", "project": "create open import save save_as",
	"edit": "edit move_clip gain undo redo", "audio": "play stop device record",
	"recovery": "save find restore import", "render": "export bounce consolidate",
	"plugin": "scan", "collaboration": "login sync", "ai": "inspect restore refresh model choose apply cancel undo resolve",
}

var programStages = strings.Fields("start ready end capture write read activate device prepare apply cancel close sample process dispatch change")
var assistantStages = strings.Fields("action worker_process ui_dispatch worker_ready worker_response model_request model_validation model_setup control_rpc checkpoint_open checkpoint_read checkpoint_write task_link edit_gain edit_apply edit_undo edit_review edit_reconcile edit_outcome hosted_response")
var diagnosticOutcomes = strings.Fields("pending ok error cancelled unknown rejected replayed no_change")
var diagnosticErrors = strings.Fields("busy project_changed dirty input_active invalid_destination capture_failed write_failed read_failed missing_media runtime_failed import_failed device_unavailable play_failed edit_blocked edit_rejected request_capacity plugin_edits_pending request_id_conflict old_revision_saved previous_project_saved missing_plugins disk_write write_backlog engine_warning device_lost deadline input_overrun plugin_latency_changed midi_pending process_timeout process_failed process_start_failed authentication_required network_failed not_measured recovered snapshot_changed render_failed render_settings timeout aborted http_error invalid_json invalid_schema connection_failed operation_failed session_unavailable connection_lost invalid_response task_busy task_changed wrong_generation stale_revision preview_required outcome_unknown unknown_request invalid_target no_change worker_start_failed worker_timeout worker_output_limit worker_control_failed worker_exit_failed worker_invalid_response worker_failed worker_thread_failed panel_closed ui_dispatch_failed")

func diagnosticText(row map[string]any, key string) string {
	value, _ := row[key].(string)
	return value
}

func diagnosticNumber(value any) (float64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	result, err := number.Float64()
	return result, err == nil && result >= 0 && result <= 1_000_000_000
}

// Fields are reconstructed here even though the native recorder already filters them.
func validateDiagnostic(row map[string]any, now time.Time) (lokiEvent, bool) {
	at, err := time.Parse(time.RFC3339Nano, diagnosticText(row, "ts"))
	version, _ := diagnosticNumber(row["schema_version"])
	sequence, _ := diagnosticNumber(row["sequence"])
	session := diagnosticText(row, "session_id")
	appVersion := diagnosticText(row, "app_version")
	area := diagnosticText(row, "area")
	stage := diagnosticText(row, "stage")
	action := diagnosticText(row, "action")
	outcome := diagnosticText(row, "outcome")
	stages := programStages
	if area == "ai" {
		stages = assistantStages
	}
	if err != nil || at.Before(now.Add(-24*time.Hour)) || at.After(now.Add(5*time.Minute)) ||
		version != 2 || sequence < 1 || sequence != math.Trunc(sequence) || !diagnosticUUID.MatchString(session) ||
		!diagnosticVersion.MatchString(appVersion) || !slices.Contains(stages, stage) ||
		(area != "ai" && !slices.Contains(diagnosticOutcomes, outcome)) ||
		(outcome != "" && !slices.Contains(diagnosticOutcomes, outcome)) {
		return lokiEvent{}, false
	}
	if !slices.Contains(strings.Fields(diagnosticActions[area]), action) {
		return lokiEvent{}, false
	}

	line := map[string]any{
		"schema_version": 2, "ts": at.UTC().Format(time.RFC3339Nano), "session_id": session,
		"sequence": uint64(sequence), "app_version": appVersion, "area": area, "stage": stage, "action": action,
	}
	for _, key := range []string{"trace_id", "task_id", "event_id", "span_id", "parent_span_id"} {
		if value := diagnosticText(row, key); diagnosticUUID.MatchString(value) {
			line[key] = value
		}
	}
	if id := diagnosticText(row, "server_request_id"); tokenPattern.MatchString(id) {
		line["request_id"] = id
	}
	if outcome != "" {
		line["outcome"] = outcome
	}
	if code := diagnosticText(row, "error_code"); slices.Contains(diagnosticErrors, code) {
		line["error_code"] = code
	}
	for key, values := range map[string]string{
		"phase": "start end", "component": "desktop worker", "provider": "ollama qwen openai anthropic hosted",
	} {
		value := diagnosticText(row, key)
		if slices.Contains(strings.Fields(values), value) {
			line[key] = value
		}
	}
	for _, key := range []string{"duration_ms", "http_status", "project", "count", "sample_rate", "buffer_size", "xruns", "dropped_events"} {
		if value, valid := diagnosticNumber(row[key]); valid {
			line[key] = value
		}
	}

	return lokiEvent{at: at, line: line}, true
}

func (event lokiEvent) identity() string {
	return fmt.Sprintf("%s:%d", event.line["session_id"], event.line["sequence"])
}
