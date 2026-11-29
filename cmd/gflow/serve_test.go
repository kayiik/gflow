package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kayiik/gflow/pkg/application"
)

type fakeServeOperations struct {
	chatCanceled bool
	chatRequest  application.ChatRequest
	chatResult   application.ChatResult
	chatErr      error
	chatPanic    bool
	imageRequest application.ImageRequest
	imageResult  application.ImageOutput
	imageErr     error
	videoRequest application.VideoRequest
	videoCreated application.VideoJob
	videoErr     error
	videoJobs    map[string]application.VideoJob
}

func (f *fakeServeOperations) Chat(ctx context.Context, request application.ChatRequest) (application.ChatResult, error) {
	select {
	case <-ctx.Done():
		f.chatCanceled = true
	default:
	}
	f.chatRequest = request
	if f.chatPanic {
		panic("chat panic")
	}
	return f.chatResult, f.chatErr
}

func (f *fakeServeOperations) GenerateImage(_ context.Context, request application.ImageRequest) (application.ImageOutput, error) {
	f.imageRequest = request
	return f.imageResult, f.imageErr
}

func (f *fakeServeOperations) EnqueueVideo(_ context.Context, request application.VideoRequest) (application.VideoJob, error) {
	f.videoRequest = request
	return f.videoCreated, f.videoErr
}

func (f *fakeServeOperations) VideoJob(id string) (application.VideoJob, bool) {
	job, ok := f.videoJobs[id]
	return job, ok
}

func authorizedRequest(method, target string, body string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-key")
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestHTTPAPIRequiresBearerTokenAndListsModels(t *testing.T) {
	api := newHTTPAPI(&fakeServeOperations{}, application.ProviderGemini, "test-key", "", 1)

	unauthorized := httptest.NewRecorder()
	api.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d, want %d", unauthorized.Code, http.StatusUnauthorized)
	}

	authorized := httptest.NewRecorder()
	api.ServeHTTP(authorized, authorizedRequest(http.MethodGet, "/v1/models", ""))
	if authorized.Code != http.StatusOK {
		t.Fatalf("models status = %d, want %d: %s", authorized.Code, http.StatusOK, authorized.Body.String())
	}
	var response struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(authorized.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Data) != 1 || response.Data[0].ID != "gemini" {
		t.Fatalf("models = %+v, want gemini", response.Data)
	}
}

func TestHTTPAPIChatCompletionMapsMessagesAndModel(t *testing.T) {
	operations := &fakeServeOperations{chatResult: application.ChatResult{Text: "Hello."}}
	api := newHTTPAPI(operations, application.ProviderGemini, "test-key", "", 1)

	recorder := httptest.NewRecorder()
	api.ServeHTTP(recorder, authorizedRequest(http.MethodPost, "/v1/chat/completions", `{
		"model":"gemini-pro",
		"messages":[
			{"role":"system","content":"Be concise."},
			{"role":"user","content":[{"type":"text","text":"Say hello"}]}
		]
	}`))
	if recorder.Code != http.StatusOK {
		t.Fatalf("chat status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if operations.chatRequest.Model != "gemini-pro" {
		t.Fatalf("model = %q, want gemini-pro", operations.chatRequest.Model)
	}
	if operations.chatRequest.Prompt != "system: Be concise.\nuser: Say hello\nassistant:" {
		t.Fatalf("prompt = %q", operations.chatRequest.Prompt)
	}
	var response struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Model != "gemini-pro" || len(response.Choices) != 1 || response.Choices[0].Message.Content != "Hello." {
		t.Fatalf("chat response = %+v", response)
	}
}

func TestHTTPAPIDoesNotPassCanceledRequestContextToSharedAdapter(t *testing.T) {
	operations := &fakeServeOperations{chatResult: application.ChatResult{Text: "Hello."}}
	api := newHTTPAPI(operations, application.ProviderGemini, "test-key", "", 1)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := authorizedRequest(http.MethodPost, "/v1/chat/completions", `{"messages":[{"role":"user","content":"Hello"}]}`).WithContext(ctx)
	recorder := httptest.NewRecorder()
	api.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("chat status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if operations.chatCanceled {
		t.Fatal("adapter received the canceled request context")
	}
}

func TestHTTPAPIRejectsUnsupportedMultimodalContent(t *testing.T) {
	api := newHTTPAPI(&fakeServeOperations{}, application.ProviderGemini, "test-key", "", 1)
	recorder := httptest.NewRecorder()
	api.ServeHTTP(recorder, authorizedRequest(http.MethodPost, "/v1/chat/completions", `{
		"messages":[{"role":"user","content":[
			{"type":"text","text":"Describe this"},
			{"type":"image_url","image_url":{"url":"https://example.test/image.png"}}
		]}]
	}`))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("multimodal status = %d, want %d: %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "image_url") {
		t.Fatalf("multimodal error = %s", recorder.Body.String())
	}
}

func TestHTTPAPIReleasesConcurrencySlotAfterPanic(t *testing.T) {
	operations := &fakeServeOperations{chatResult: application.ChatResult{Text: "Hello."}, chatPanic: true}
	api := newHTTPAPI(operations, application.ProviderGemini, "test-key", "", 1)

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected chat panic")
			}
		}()
		api.ServeHTTP(httptest.NewRecorder(), authorizedRequest(http.MethodPost, "/v1/chat/completions", `{"messages":[{"role":"user","content":"Hello"}]}`))
	}()

	operations.chatPanic = false
	recorder := httptest.NewRecorder()
	api.ServeHTTP(recorder, authorizedRequest(http.MethodPost, "/v1/chat/completions", `{"messages":[{"role":"user","content":"Hello"}]}`))
	if recorder.Code != http.StatusOK {
		t.Fatalf("chat after panic status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
}

func TestValidatePublicURLRejectsUnsafeComponents(t *testing.T) {
	for _, raw := range []string{
		"https://gflow.example.test/base?token=bad",
		"https://gflow.example.test/base#fragment",
		"https://user:secret@gflow.example.test/base",
	} {
		if err := validatePublicURL(raw); err == nil {
			t.Fatalf("validatePublicURL(%q) succeeded", raw)
		}
	}
	if err := validatePublicURL("https://gflow.example.test/base"); err != nil {
		t.Fatalf("valid public URL rejected: %v", err)
	}
}

func TestHTTPAPIRejectsOversizedJSONBodies(t *testing.T) {
	api := newHTTPAPI(&fakeServeOperations{}, application.ProviderGemini, "test-key", "", 1)
	body := `{"messages":[{"role":"user","content":"Hello"}]}` + strings.Repeat(" ", maxAPIRequestBytes)
	recorder := httptest.NewRecorder()
	api.ServeHTTP(recorder, authorizedRequest(http.MethodPost, "/v1/chat/completions", body))
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want %d: %s", recorder.Code, http.StatusRequestEntityTooLarge, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "request_too_large") {
		t.Fatalf("oversized error = %s", recorder.Body.String())
	}
}

func TestHTTPAPIRejectsUnsafeVideoReferencesAndOversizedModel(t *testing.T) {
	api := newHTTPAPI(&fakeServeOperations{videoCreated: application.VideoJob{ID: "job-1"}}, application.ProviderGemini, "test-key", "", 1)
	for _, body := range []string{
		`{"prompt":"move","start_image":"C:\\secret.png"}`,
		`{"prompt":"move","end_image":"/etc/shadow"}`,
		`{"prompt":"move","model":"` + strings.Repeat("m", maxVideoModelBytes+1) + `"}`,
	} {
		recorder := httptest.NewRecorder()
		api.ServeHTTP(recorder, authorizedRequest(http.MethodPost, "/v1/videos", body))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("video validation status = %d, want %d: %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
		}
	}
}

func TestHTTPAPIBoundsRetainedVideoMetadata(t *testing.T) {
	api := newHTTPAPI(&fakeServeOperations{}, application.ProviderGemini, "test-key", "", 1)
	for i := 0; i <= application.DefaultTerminalJobRetention; i++ {
		api.registerVideoModel(strconv.Itoa(i), "model")
	}
	if len(api.videoModels) != application.DefaultTerminalJobRetention {
		t.Fatalf("retained video models = %d, want %d", len(api.videoModels), application.DefaultTerminalJobRetention)
	}
	if api.videoModel("0") != "" {
		t.Fatal("oldest video model was not evicted")
	}
}

func TestHTTPAPIImageURLAndVideoContentServeGeneratedFiles(t *testing.T) {
	dir := t.TempDir()
	imagePath := dir + "/image.png"
	videoPath := dir + "/video.mp4"
	imageData := []byte("image bytes")
	videoData := []byte("video bytes")
	if err := os.WriteFile(imagePath, imageData, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(videoPath, videoData, 0600); err != nil {
		t.Fatal(err)
	}

	created := application.VideoJob{ID: "job-video", Status: "queued", CreatedAt: time.Unix(100, 0)}
	operations := &fakeServeOperations{
		imageResult:  application.ImageOutput{Files: []string{imagePath}},
		videoCreated: created,
		videoJobs: map[string]application.VideoJob{
			"job-video": {
				ID:        "job-video",
				Status:    "completed",
				CreatedAt: time.Unix(100, 0),
				FilePath:  videoPath,
			},
		},
	}
	api := newHTTPAPI(operations, application.ProviderGemini, "test-key", "", 1)

	imageRecorder := httptest.NewRecorder()
	api.ServeHTTP(imageRecorder, authorizedRequest(http.MethodPost, "/v1/images/generations", `{"prompt":"draw","size":"1024x1024"}`))
	if imageRecorder.Code != http.StatusOK {
		t.Fatalf("image status = %d, want %d: %s", imageRecorder.Code, http.StatusOK, imageRecorder.Body.String())
	}
	if operations.imageRequest.Aspect != "square" {
		t.Fatalf("image aspect = %q, want square", operations.imageRequest.Aspect)
	}
	var imageResponse struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(imageRecorder.Body.Bytes(), &imageResponse); err != nil {
		t.Fatal(err)
	}
	if len(imageResponse.Data) != 1 || imageResponse.Data[0].URL == "" {
		t.Fatalf("image response = %+v", imageResponse)
	}
	imageURL := strings.TrimPrefix(imageResponse.Data[0].URL, "http://example.com")
	fileRecorder := httptest.NewRecorder()
	api.ServeHTTP(fileRecorder, httptest.NewRequest(http.MethodGet, imageURL, nil))
	if fileRecorder.Code != http.StatusOK || !bytes.Equal(fileRecorder.Body.Bytes(), imageData) {
		t.Fatalf("served image status/body = %d/%q", fileRecorder.Code, fileRecorder.Body.Bytes())
	}

	videoRecorder := httptest.NewRecorder()
	api.ServeHTTP(videoRecorder, authorizedRequest(http.MethodPost, "/v1/videos", `{"prompt":"move","duration":8}`))
	if videoRecorder.Code != http.StatusOK {
		t.Fatalf("video create status = %d, want %d: %s", videoRecorder.Code, http.StatusOK, videoRecorder.Body.String())
	}
	if operations.videoRequest.Duration != 8 || operations.videoRequest.Aspect != "landscape" {
		t.Fatalf("video request = %+v", operations.videoRequest)
	}

	contentRecorder := httptest.NewRecorder()
	api.ServeHTTP(contentRecorder, authorizedRequest(http.MethodGet, "/v1/videos/job-video/content", ""))
	if contentRecorder.Code != http.StatusOK || !bytes.Equal(contentRecorder.Body.Bytes(), videoData) {
		t.Fatalf("served video status/body = %d/%q", contentRecorder.Code, contentRecorder.Body.Bytes())
	}
}

func TestHTTPAPIBase64ImagesDoNotRetainFileCapabilities(t *testing.T) {
	path := t.TempDir() + "/image.png"
	if err := os.WriteFile(path, []byte("image bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	api := newHTTPAPI(&fakeServeOperations{
		imageResult: application.ImageOutput{Files: []string{path}},
	}, application.ProviderGemini, "test-key", "", 1)
	recorder := httptest.NewRecorder()
	api.ServeHTTP(recorder, authorizedRequest(http.MethodPost, "/v1/images/generations", `{"prompt":"draw","response_format":"b64_json"}`))
	if recorder.Code != http.StatusOK {
		t.Fatalf("base64 image status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if len(api.files) != 0 || len(api.fileIDs) != 0 {
		t.Fatalf("base64 image retained file capabilities: files=%d ids=%d", len(api.files), len(api.fileIDs))
	}
}
