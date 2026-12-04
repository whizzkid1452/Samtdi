package collaboration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHostedGitRoundTrip(t *testing.T) {
	toolPath := os.Getenv("AYOTBI_TEST_PROJECT_TOOL")
	versionPath := os.Getenv("AYOTBI_TEST_VERSION_TOOL")
	documentPath := os.Getenv("AYOTBI_TEST_PROJECT_DOCUMENT")
	if toolPath == "" || versionPath == "" || documentPath == "" {
		t.Skip("set AYOTBI_TEST_PROJECT_TOOL, AYOTBI_TEST_VERSION_TOOL and AYOTBI_TEST_PROJECT_DOCUMENT")
	}
	pool := integrationPool(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	tool, err := NewProjectTool(toolPath)
	if err != nil {
		t.Fatal(err)
	}
	hook, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	blobs, writes := testObjectStore(t)
	var providerRequests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		providerRequests.Add(1)
		var request struct {
			Messages []struct{ Content string }
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Messages) != 2 ||
			!strings.Contains(request.Messages[1].Content, "객체: project") ||
			strings.Contains(request.Messages[1].Content, "Hosted version") {
			t.Error("provider must receive only grouped project changes")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"choices": []any{map[string]any{
			"message": map[string]string{"content": `{"message":"프로젝트 정보를 변경"}`},
		}}})
	}))
	t.Cleanup(provider.Close)
	assistant := AssistantConfig{QwenAPIKey: "fixture", QwenBaseURL: provider.URL, DailyLimit: 1, AccountDailyLimit: 1}
	start := func() *httptest.Server {
		t.Helper()
		listener := httptest.NewUnstartedServer(nil)
		repositories, err := NewGitRepositories(t.Context(), GitConfig{
			Root: filepath.Join(t.TempDir(), "repos"), Executable: git, Durable: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		handler := &Server{pool: pool, origin: "http://" + listener.Listener.Addr().String(),
			mux: http.NewServeMux(), git: repositories, blobs: blobs, projectTool: tool}
		handler.config.Assistant = assistant
		handler.qwen, err = newQwenClient(assistant, true)
		if err != nil {
			t.Fatal(err)
		}
		handler.receive, err = startReceiveGate(hook, 1, handler.validateReceive)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = handler.Close() })
		handler.routes()
		listener.Config.Handler = handler
		listener.Start()
		t.Cleanup(listener.Close)
		return listener
	}

	server := start()
	owner, token := seedNative(t, pool, "hosted-owner")
	_, outsider := seedNative(t, pool, "hosted-outsider")
	reviewer, reviewerToken := seedNative(t, pool, "hosted-reviewer")
	projectID := seedProject(t, pool, map[string]Role{owner: Owner, reviewer: Reviewer})
	webToken, err := createSession(t.Context(), pool, owner, "web")
	if err != nil {
		t.Fatal(err)
	}
	base := "/v1/projects/" + projectID + "/native-versions"
	response(t, server.Client(), http.MethodGet, server.URL+base, outsider, "", nil, 404, nil)

	work := t.TempDir()
	media, raw := hostedProjectFixture(t, documentPath)
	assetHash := sha256.Sum256(media)
	assetPath := "assets/" + hex.EncodeToString(assetHash[:]) + ".wav"
	if err := os.Mkdir(filepath.Join(work, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, assetPath), media, 0600); err != nil {
		t.Fatal(err)
	}

	runVersion := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), versionPath, args...)
		cmd.Env = append(os.Environ(), "AYOTBI_REMOTE_TOKEN="+token)
		output, err := cmd.CombinedOutput()
		if err != nil || bytes.Contains(output, []byte(token)) {
			t.Fatalf("native %s failed: %v: %s", args[0], err, output)
		}
		return output
	}
	if err := os.WriteFile(filepath.Join(work, "project.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	runVersion("init", work)
	commit := func(document []byte, message string, head any) string {
		t.Helper()
		digest := sha256.Sum256(document)
		request, err := json.Marshal(map[string]any{
			"expectedDocumentHash": hex.EncodeToString(digest[:]), "expectedHead": head, "branch": "main",
			"message": message, "author": map[string]string{"name": "Test", "email": "test@example.test"},
		})
		if err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string][]byte{"project.json": document, "commit-request.json": request} {
			if err := os.WriteFile(filepath.Join(work, name), content, 0600); err != nil {
				t.Fatal(err)
			}
		}
		var result struct{ Commit string }
		if err := json.Unmarshal(runVersion("commit", work, filepath.Join(work, "commit-request.json")), &result); err != nil {
			t.Fatal(err)
		}
		return result.Commit
	}

	first := commit(raw, "첫 저장", nil)
	runVersion("remote-push", work, server.URL, projectID, "main")
	revised := bytes.Replace(raw, []byte("Hosted version demo"), []byte("Hosted version update"), 1)
	second := commit(revised, "원본을 보존한 두 번째 저장", first)
	runVersion("remote-push", work, server.URL, projectID, "main")
	if first == second || writes() != 1 {
		t.Fatalf("expected two commits reusing one asset, storage writes=%d", writes())
	}

	// Simulate replacement of the Render instance and its entire Git filesystem.
	server.Close()
	server = start()
	webGet := func(target string) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: webSessionCookie, Value: webToken})
		result, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer result.Body.Close()
		body, err := io.ReadAll(result.Body)
		if err != nil || result.StatusCode != http.StatusOK {
			t.Fatalf("web request returned %d: %v, %s", result.StatusCode, err, body)
		}
		return body
	}
	var history nativeHistory
	if err := json.Unmarshal(webGet(base), &history); err != nil {
		t.Fatal(err)
	}
	if history.Commit != second || len(history.Commits) != 2 || history.Commits[1].ID != first {
		t.Fatalf("unexpected history: %+v", history)
	}
	fileQuery := url.Values{"branch": {"main"}, "commit": {first}, "path": {assetPath}}
	if file := webGet(base + "/file?" + fileQuery.Encode()); !bytes.Equal(file, media) {
		t.Fatal("web asset download differed from the original WAV")
	}
	fileQuery.Set("path", "project.json")
	if file := webGet(base + "/file?" + fileQuery.Encode()); !bytes.Contains(file, []byte("Hosted version demo")) {
		t.Fatal("web project download did not return the selected historical version")
	}
	response(t, server.Client(), http.MethodGet, server.URL+base+"/file?"+fileQuery.Encode(), outsider, "", nil, 404, nil)

	firstQuery := url.Values{"branch": {"main"}, "commit": {first}}
	firstSummary := server.URL + base + "/summary?" + firstQuery.Encode()
	var summary nativeVersionSummary
	response(t, server.Client(), http.MethodPost, firstSummary, token, "", nil, 200, &summary)
	if summary.Summary == nil || *summary.Summary != "프로젝트 최초 버전" || providerRequests.Load() != 0 {
		t.Fatalf("first version should summarize without a model: %+v", summary)
	}

	secondQuery := url.Values{"branch": {"main"}, "commit": {second}}
	secondSummary := server.URL + base + "/summary?" + secondQuery.Encode()
	response(t, server.Client(), http.MethodGet, secondSummary, outsider, "", nil, 404, nil)
	response(t, server.Client(), http.MethodPost, secondSummary, reviewerToken, "", nil, 403, nil)
	response(t, server.Client(), http.MethodPost, secondSummary, token, "", nil, 200, &summary)
	if summary.Summary == nil || *summary.Summary != "프로젝트 정보를 변경" || providerRequests.Load() != 1 {
		t.Fatalf("second version should be summarized once: %+v", summary)
	}

	// Saved summaries are readable after a deployment with no model credentials.
	assistant = AssistantConfig{}
	server.Close()
	server = start()
	response(t, server.Client(), http.MethodGet, server.URL+base+"/summary?"+secondQuery.Encode(), reviewerToken, "", nil, 200, &summary)
	if summary.Summary == nil || *summary.Summary != "프로젝트 정보를 변경" || summary.CanGenerate || providerRequests.Load() != 1 {
		t.Fatalf("reviewer should see the saved summary without model access: %+v", summary)
	}

	destination := filepath.Join(t.TempDir(), "restored")
	runVersion("remote-pull", destination, server.URL, projectID, "main")
	restored, err := os.ReadFile(filepath.Join(destination, assetPath))
	if err != nil || !bytes.Equal(restored, media) {
		t.Fatalf("native pull differed from the original WAV: %v", err)
	}
}

func hostedProjectFixture(t *testing.T, documentPath string) ([]byte, []byte) {
	t.Helper()
	data, err := os.ReadFile(documentPath)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	document["trackOrder"] = []string{}
	document["name"] = "Hosted version demo"
	for _, field := range strings.Fields("tracks audioClips patterns midiClips plugins routes automation") {
		document[field] = map[string]any{}
	}
	media := []byte("RIFF\x26\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\xbb\x00\x00\x00\x77\x01\x00\x02\x00\x10\x00data\x02\x00\x00\x00\x00\x00")
	hash := sha256.Sum256(media)
	document["assets"] = map[string]any{hex.EncodeToString(hash[:]): map[string]any{"channels": 1, "lengthSamples": 1, "sampleRateHz": 48000}}
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return media, raw
}
