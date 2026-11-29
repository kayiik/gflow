package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kayiik/gflow/pkg/adapter"
	"github.com/kayiik/gflow/pkg/application"
	"github.com/kayiik/gflow/pkg/config"
	"github.com/spf13/cobra"
)

const (
	maxAPIRequestBytes  = 1 << 20
	maxInlineImageSize  = 20 << 20
	maxVideoModelBytes  = 256
	chatRequestTimeout  = 2 * time.Minute
	imageRequestTimeout = 5 * time.Minute
)

var errRequestBodyTooLarge = errors.New("request body exceeds the 1 MiB limit")

var (
	serveHost          string
	servePort          int
	serveAPIKey        string
	servePublicURL     string
	serveOutputDir     string
	serveMaxConcurrent int
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start an authenticated OpenAI-compatible HTTP API",
	Long: `Starts an HTTP API for one selected gflow provider adapter.

The server binds to loopback by default. To accept requests from another device,
set --host explicitly and keep the bearer token private.`,
	Args: cobra.NoArgs,
	RunE: runServe,
}

// serveOperations keeps the HTTP transport independent from a concrete adapter
// process and makes the request mapping directly testable.
type serveOperations interface {
	Chat(context.Context, application.ChatRequest) (application.ChatResult, error)
	GenerateImage(context.Context, application.ImageRequest) (application.ImageOutput, error)
	EnqueueVideo(context.Context, application.VideoRequest) (application.VideoJob, error)
	VideoJob(string) (application.VideoJob, bool)
}

type liveServeOperations struct {
	backend *adapter.Backend
	media   *application.MediaService
}

func (s *liveServeOperations) Chat(ctx context.Context, request application.ChatRequest) (application.ChatResult, error) {
	return s.backend.Chat(ctx, request)
}

func (s *liveServeOperations) GenerateImage(ctx context.Context, request application.ImageRequest) (application.ImageOutput, error) {
	return s.media.GenerateImage(ctx, request)
}

func (s *liveServeOperations) EnqueueVideo(ctx context.Context, request application.VideoRequest) (application.VideoJob, error) {
	return s.media.EnqueueVideo(ctx, request)
}

func (s *liveServeOperations) VideoJob(id string) (application.VideoJob, bool) {
	return s.media.VideoJob(id)
}

func (s *liveServeOperations) Close() error {
	return s.media.Close()
}

func newLiveServeOperations(ctx context.Context, provider application.ProviderID, output string, queueCapacity int) (*liveServeOperations, error) {
	adapterConfig, found, err := adapter.ResolveAdapter(ctx, provider, version)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%w: provider %q is not installed; install an adapter in %s, on PATH, or set GFLOW_ADAPTER_COMMAND", application.ErrUnknownProvider, provider, adapter.AdaptersDir())
	}

	client, err := adapter.Handshake(ctx, adapterConfig)
	if err != nil {
		return nil, fmt.Errorf("start adapter for %q: %w", provider, err)
	}
	if actual := client.Descriptor().ID; actual != provider && actual != "all" {
		_ = client.Close()
		return nil, fmt.Errorf("adapter provider ID %q does not match selected provider %q", actual, provider)
	}

	backend, err := adapter.NewBackend(client, output)
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	return &liveServeOperations{
		backend: backend,
		media:   application.NewMediaService(backend, queueCapacity),
	}, nil
}

func runServe(cmd *cobra.Command, _ []string) error {
	cfg := config.LoadConfig()
	host := strings.TrimSpace(serveHost)
	if host == "" {
		host = cfg.Host
	}
	if err := validateServeHost(host); err != nil {
		return err
	}

	port := servePort
	if port == 0 {
		port = cfg.Port
	}
	if err := config.ValidatePort(port); err != nil {
		return err
	}
	if serveMaxConcurrent < 1 {
		return fmt.Errorf("max-concurrent must be at least 1")
	}
	if err := validatePublicURL(servePublicURL); err != nil {
		return err
	}

	apiKey := strings.TrimSpace(serveAPIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(cfg.APIToken)
	}
	if apiKey == "" {
		return fmt.Errorf("HTTP API key is empty: set FLOW_API_TOKEN or pass --api-key")
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	outputDir := strings.TrimSpace(serveOutputDir)
	if outputDir == "" {
		outputDir = cfg.OutputDir
	}
	provider := application.ProviderID(getProvider())
	operations, err := newLiveServeOperations(ctx, provider, outputDir, serveMaxConcurrent)
	if err != nil {
		return err
	}

	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return errors.Join(fmt.Errorf("listen on %s:%d: %w", host, port, err), operations.Close())
	}
	defer listener.Close()

	server := &http.Server{
		Handler:           newHTTPAPIWithContext(ctx, operations, provider, apiKey, servePublicURL, serveMaxConcurrent),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      10 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	fmt.Fprintf(cmd.OutOrStdout(), "gflow HTTP API listening on http://%s/v1\n", listener.Addr())
	fmt.Fprintln(cmd.OutOrStdout(), "Authenticate with Authorization: Bearer <FLOW_API_TOKEN> or the value passed to --api-key.")

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()

	var serveResult error
	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			serveResult = nil
		} else {
			serveResult = err
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		serveResult = server.Shutdown(shutdownCtx)
	}
	return errors.Join(serveResult, operations.Close())
}

func validateServeHost(host string) error {
	host = strings.TrimSpace(host)
	if host == "localhost" || host == "" {
		return nil
	}
	if net.ParseIP(host) == nil {
		return fmt.Errorf("invalid serve host %q: use localhost or an IP address", host)
	}
	return nil
}

func validatePublicURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return fmt.Errorf("invalid public URL %q: use an absolute http(s) URL", raw)
	}
	return nil
}

type httpAPI struct {
	context    context.Context
	operations serveOperations
	provider   application.ProviderID
	apiKey     string
	publicURL  string
	gate       chan struct{}

	mu          sync.RWMutex
	files       map[string]servedFile
	fileIDs     map[string]string
	videoFiles  map[string]string
	videoModels map[string]string
	videoOrder  []string
}

type servedFile struct {
	path string
}

func newHTTPAPI(operations serveOperations, provider application.ProviderID, apiKey, publicURL string, maxConcurrent int) *httpAPI {
	return newHTTPAPIWithContext(context.Background(), operations, provider, apiKey, publicURL, maxConcurrent)
}

func newHTTPAPIWithContext(ctx context.Context, operations serveOperations, provider application.ProviderID, apiKey, publicURL string, maxConcurrent int) *httpAPI {
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	return &httpAPI{
		context:     ctx,
		operations:  operations,
		provider:    provider,
		apiKey:      apiKey,
		publicURL:   strings.TrimRight(strings.TrimSpace(publicURL), "/"),
		gate:        make(chan struct{}, maxConcurrent),
		files:       make(map[string]servedFile),
		fileIDs:     make(map[string]string),
		videoFiles:  make(map[string]string),
		videoModels: make(map[string]string),
	}
}

func (s *httpAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/v1/files/") {
		s.handleFile(w, r)
		return
	}
	if !s.authorized(r) {
		writeOpenAIError(w, http.StatusUnauthorized, "invalid API key", "authentication_error", "invalid_api_key")
		return
	}

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		s.handleModels(w)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/models/"):
		s.handleModel(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
		s.handleChatCompletions(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/images/generations":
		s.handleImageGenerations(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/videos":
		s.handleVideoCreate(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/videos/"):
		s.handleVideoGet(w, r)
	default:
		writeOpenAIError(w, http.StatusNotFound, "endpoint not found", "invalid_request_error", "not_found")
	}
}

func (s *httpAPI) authorized(r *http.Request) bool {
	const prefix = "Bearer "
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	provided := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	return len(provided) == len(s.apiKey) && subtle.ConstantTimeCompare([]byte(provided), []byte(s.apiKey)) == 1
}

func (s *httpAPI) handleModels(w http.ResponseWriter) {
	created := time.Now().Unix()
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data": []map[string]any{{
			"id":       string(s.provider),
			"object":   "model",
			"created":  created,
			"owned_by": "gflow",
		}},
	})
}

func (s *httpAPI) handleModel(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/v1/models/")
	if id != string(s.provider) || strings.Contains(id, "/") {
		writeOpenAIError(w, http.StatusNotFound, "model not found", "invalid_request_error", "model_not_found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":       id,
		"object":   "model",
		"created":  time.Now().Unix(),
		"owned_by": "gflow",
	})
}

type openAIChatRequest struct {
	Model    string              `json:"model"`
	Messages []openAIChatMessage `json:"messages"`
	Stream   bool                `json:"stream"`
}

type openAIChatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func (s *httpAPI) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	var request openAIChatRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		writeDecodeError(w, err)
		return
	}
	if request.Stream {
		writeOpenAIError(w, http.StatusBadRequest, "streaming is not supported", "invalid_request_error", "unsupported_streaming")
		return
	}
	prompt, err := chatPrompt(request.Messages)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_messages")
		return
	}
	if !s.tryAcquire() {
		writeApplicationError(w, application.ErrQueueFull)
		return
	}

	result, err := func() (application.ChatResult, error) {
		defer s.release()
		ctx, cancel := context.WithTimeout(s.context, chatRequestTimeout)
		defer cancel()
		return s.operations.Chat(ctx, application.ChatRequest{Prompt: prompt, Model: request.Model})
	}()
	if err != nil {
		writeApplicationError(w, err)
		return
	}
	id, err := opaqueID("chatcmpl-")
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, err.Error(), "api_error", "internal_error")
		return
	}
	model := s.modelName(request.Model)
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{
			"index": 0,
			"message": map[string]string{
				"role":    "assistant",
				"content": result.Text,
			},
			"finish_reason": "stop",
		}},
		"usage": map[string]int{
			"prompt_tokens":     0,
			"completion_tokens": 0,
			"total_tokens":      0,
		},
	})
}

func chatPrompt(messages []openAIChatMessage) (string, error) {
	if len(messages) == 0 {
		return "", fmt.Errorf("messages must not be empty")
	}
	var prompt strings.Builder
	for _, message := range messages {
		role := strings.TrimSpace(message.Role)
		if role == "" {
			return "", fmt.Errorf("each message requires a role")
		}
		text, err := messageText(message.Content)
		if err != nil {
			return "", err
		}
		if text == "" {
			continue
		}
		if prompt.Len() > 0 {
			prompt.WriteString("\n")
		}
		prompt.WriteString(role)
		prompt.WriteString(": ")
		prompt.WriteString(text)
	}
	if strings.TrimSpace(prompt.String()) == "" {
		return "", fmt.Errorf("messages contain no text content")
	}
	prompt.WriteString("\nassistant:")
	return prompt.String(), nil
}

func messageText(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", fmt.Errorf("message content must contain text")
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return strings.TrimSpace(text), nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", fmt.Errorf("message content must be text or an array of text parts")
	}
	var texts []string
	for _, part := range parts {
		switch part.Type {
		case "", "text", "input_text", "output_text":
			if trimmed := strings.TrimSpace(part.Text); trimmed != "" {
				texts = append(texts, trimmed)
			}
		default:
			return "", fmt.Errorf("message content part type %q is not supported", part.Type)
		}
	}
	if len(texts) == 0 {
		return "", fmt.Errorf("only text message content is supported")
	}
	return strings.Join(texts, "\n"), nil
}

type openAIImageRequest struct {
	Prompt         string   `json:"prompt"`
	Model          string   `json:"model"`
	N              int      `json:"n"`
	Size           string   `json:"size"`
	ResponseFormat string   `json:"response_format"`
	Aspect         string   `json:"aspect"`
	ReferenceIDs   []string `json:"reference_media_ids"`
	Seed           *int64   `json:"seed"`
}

func (s *httpAPI) handleImageGenerations(w http.ResponseWriter, r *http.Request) {
	var request openAIImageRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		writeDecodeError(w, err)
		return
	}
	aspect, err := config.ResolveImageAspect(request.Aspect, request.Size)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_size")
		return
	}
	format := request.ResponseFormat
	if format == "" {
		format = "url"
	}
	if format != "url" && format != "b64_json" {
		writeOpenAIError(w, http.StatusBadRequest, "response_format must be url or b64_json", "invalid_request_error", "invalid_response_format")
		return
	}
	if !s.tryAcquire() {
		writeApplicationError(w, application.ErrQueueFull)
		return
	}

	result, err := func() (application.ImageOutput, error) {
		defer s.release()
		ctx, cancel := context.WithTimeout(s.context, imageRequestTimeout)
		defer cancel()
		return s.operations.GenerateImage(ctx, application.ImageRequest{
			Prompt:            request.Prompt,
			Aspect:            aspect,
			Count:             request.N,
			Model:             request.Model,
			ReferenceMediaIDs: request.ReferenceIDs,
			Seed:              request.Seed,
		})
	}()
	if err != nil {
		writeApplicationError(w, err)
		return
	}
	if len(result.Files) == 0 {
		writeOpenAIError(w, http.StatusBadGateway, "generation returned no files", "api_error", "empty_generation")
		return
	}

	data := make([]map[string]string, 0, len(result.Files))
	for _, file := range result.Files {
		entry := make(map[string]string, 1)
		if format == "b64_json" {
			encoded, err := inlineFile(file)
			if err != nil {
				writeOpenAIError(w, http.StatusInternalServerError, err.Error(), "api_error", "file_error")
				return
			}
			entry["b64_json"] = encoded
		} else {
			fileID, err := s.registerFile(file)
			if err != nil {
				writeOpenAIError(w, http.StatusInternalServerError, err.Error(), "api_error", "file_error")
				return
			}
			entry["url"] = s.fileURL(r, fileID)
		}
		data = append(data, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"created": time.Now().Unix(),
		"data":    data,
	})
}

type gflowVideoRequest struct {
	Prompt     string `json:"prompt"`
	Model      string `json:"model"`
	Aspect     string `json:"aspect"`
	Duration   int    `json:"duration"`
	Resolution string `json:"resolution"`
	StartImage string `json:"start_image"`
	EndImage   string `json:"end_image"`
	Seed       *int64 `json:"seed"`
}

type gflowVideoResponse struct {
	ID         string           `json:"id"`
	Object     string           `json:"object"`
	CreatedAt  int64            `json:"created_at"`
	Status     string           `json:"status"`
	Model      string           `json:"model"`
	ContentURL string           `json:"content_url,omitempty"`
	Error      *gflowVideoError `json:"error,omitempty"`
}

type gflowVideoError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (s *httpAPI) handleVideoCreate(w http.ResponseWriter, r *http.Request) {
	var request gflowVideoRequest
	if err := decodeJSONBody(w, r, &request); err != nil {
		writeDecodeError(w, err)
		return
	}
	if len(request.Model) > maxVideoModelBytes {
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("model must be at most %d bytes", maxVideoModelBytes), "invalid_request_error", "invalid_model")
		return
	}
	if request.StartImage != "" || request.EndImage != "" {
		writeOpenAIError(w, http.StatusBadRequest, "start_image and end_image are not supported by the HTTP API", "invalid_request_error", "unsupported_reference")
		return
	}
	aspect, err := config.ResolveVideoAspect(request.Aspect)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_aspect")
		return
	}
	job, err := s.operations.EnqueueVideo(r.Context(), application.VideoRequest{
		Prompt:     request.Prompt,
		Aspect:     aspect,
		Duration:   request.Duration,
		Model:      request.Model,
		Resolution: request.Resolution,
		Start:      request.StartImage,
		End:        request.EndImage,
		Seed:       request.Seed,
	})
	if err != nil {
		writeApplicationError(w, err)
		return
	}
	s.registerVideoModel(job.ID, request.Model)
	response, err := s.videoResponse(r, job)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, err.Error(), "api_error", "file_error")
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *httpAPI) handleVideoGet(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v1/videos/")
	if path == "" {
		writeOpenAIError(w, http.StatusNotFound, "video not found", "invalid_request_error", "not_found")
		return
	}
	if strings.HasSuffix(path, "/content") {
		id := strings.TrimSuffix(path, "/content")
		if id == "" || strings.Contains(id, "/") {
			writeOpenAIError(w, http.StatusNotFound, "video not found", "invalid_request_error", "not_found")
			return
		}
		s.handleVideoContent(w, r, id)
		return
	}
	if strings.Contains(path, "/") {
		writeOpenAIError(w, http.StatusNotFound, "video not found", "invalid_request_error", "not_found")
		return
	}
	job, ok := s.operations.VideoJob(path)
	if !ok {
		writeOpenAIError(w, http.StatusNotFound, "video not found", "invalid_request_error", "not_found")
		return
	}
	response, err := s.videoResponse(r, job)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, err.Error(), "api_error", "file_error")
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *httpAPI) handleVideoContent(w http.ResponseWriter, r *http.Request, id string) {
	job, ok := s.operations.VideoJob(id)
	if !ok {
		writeOpenAIError(w, http.StatusNotFound, "video not found", "invalid_request_error", "not_found")
		return
	}
	if job.Status != "completed" || job.FilePath == "" {
		writeOpenAIError(w, http.StatusConflict, "video is not ready", "invalid_request_error", "video_not_ready")
		return
	}
	fileID, err := s.registerVideoFile(id, job.FilePath)
	if err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, err.Error(), "api_error", "file_error")
		return
	}
	s.serveFile(w, r, fileID, true)
}

func (s *httpAPI) videoResponse(r *http.Request, job application.VideoJob) (gflowVideoResponse, error) {
	created := job.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	response := gflowVideoResponse{
		ID:        job.ID,
		Object:    "video",
		CreatedAt: created.Unix(),
		Status:    openAIVideoStatus(job.Status),
		Model:     s.videoModel(job.ID),
	}
	if response.Model == "" {
		response.Model = string(s.provider)
	}
	if job.Status == "failed" {
		response.Error = &gflowVideoError{Code: application.CodeUpstream, Message: job.Error}
	}
	if job.Status == "completed" && job.FilePath != "" {
		fileID, err := s.registerVideoFile(job.ID, job.FilePath)
		if err != nil {
			return gflowVideoResponse{}, err
		}
		response.ContentURL = s.fileURL(r, fileID)
	}
	return response, nil
}

func openAIVideoStatus(status string) string {
	switch status {
	case "processing":
		return "in_progress"
	case "completed":
		return "completed"
	case "failed":
		return "failed"
	default:
		return "queued"
	}
}

func (s *httpAPI) videoModel(id string) string {
	s.mu.RLock()
	model := s.videoModels[id]
	s.mu.RUnlock()
	return model
}

func (s *httpAPI) registerVideoModel(id, requested string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.videoModels[id]; !exists {
		s.videoOrder = append(s.videoOrder, id)
	}
	s.videoModels[id] = s.modelName(requested)
	for len(s.videoOrder) > application.DefaultTerminalJobRetention {
		oldest := s.videoOrder[0]
		s.videoOrder = s.videoOrder[1:]
		delete(s.videoModels, oldest)
	}
}

func (s *httpAPI) modelName(requested string) string {
	if requested = strings.TrimSpace(requested); requested != "" {
		return requested
	}
	return string(s.provider)
}

func (s *httpAPI) tryAcquire() bool {
	select {
	case s.gate <- struct{}{}:
		return true
	default:
		return false
	}
}

func (s *httpAPI) release() {
	<-s.gate
}

func (s *httpAPI) handleFile(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/v1/files/")
	if id == "" || strings.Contains(id, "/") {
		writeOpenAIError(w, http.StatusNotFound, "file not found", "invalid_request_error", "not_found")
		return
	}
	// File IDs are random capabilities so ordinary OpenAI image clients can fetch
	// returned URLs without being able to call any authenticated API endpoint.
	s.serveFile(w, r, id, false)
}

func (s *httpAPI) serveFile(w http.ResponseWriter, r *http.Request, id string, download bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	s.mu.RLock()
	file, ok := s.files[id]
	s.mu.RUnlock()
	if !ok {
		writeOpenAIError(w, http.StatusNotFound, "file not found", "invalid_request_error", "not_found")
		return
	}
	if _, err := os.Stat(file.path); err != nil {
		writeOpenAIError(w, http.StatusNotFound, "file is no longer available", "invalid_request_error", "not_found")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if download {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(file.path)}))
	}
	http.ServeFile(w, r, file.path)
}

func (s *httpAPI) registerVideoFile(videoID, path string) (string, error) {
	s.mu.RLock()
	fileID := s.videoFiles[videoID]
	s.mu.RUnlock()
	if fileID != "" {
		return fileID, nil
	}
	fileID, err := s.registerFile(path)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if existing := s.videoFiles[videoID]; existing != "" {
		fileID = existing
	} else {
		s.videoFiles[videoID] = fileID
	}
	s.mu.Unlock()
	return fileID, nil
}

func (s *httpAPI) registerFile(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("generated path %q is a directory", absolute)
	}
	s.mu.RLock()
	if id := s.fileIDs[absolute]; id != "" {
		s.mu.RUnlock()
		return id, nil
	}
	s.mu.RUnlock()

	id, err := opaqueID("file-")
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if existing := s.fileIDs[absolute]; existing != "" {
		id = existing
	} else {
		s.fileIDs[absolute] = id
		s.files[id] = servedFile{path: absolute}
	}
	s.mu.Unlock()
	return id, nil
}

func (s *httpAPI) fileURL(r *http.Request, id string) string {
	base := s.publicURL
	if base == "" {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		base = scheme + "://" + r.Host
	}
	return strings.TrimRight(base, "/") + "/v1/files/" + id
}

func inlineFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Size() > maxInlineImageSize {
		return "", fmt.Errorf("generated image is too large for b64_json; request response_format=url")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return encodeBase64(data), nil
}

func encodeBase64(data []byte) string {
	return base64Encoding.EncodeToString(data)
}

var base64Encoding = base64.StdEncoding

func opaqueID(prefix string) (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(bytes), nil
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(target); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return errRequestBodyTooLarge
		}
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("request body must contain one JSON value")
		}
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return errRequestBodyTooLarge
		}
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func writeDecodeError(w http.ResponseWriter, err error) {
	if errors.Is(err, errRequestBodyTooLarge) {
		writeOpenAIError(w, http.StatusRequestEntityTooLarge, err.Error(), "invalid_request_error", "request_too_large")
		return
	}
	writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_json")
}

func writeApplicationError(w http.ResponseWriter, err error) {
	code := application.ErrorCode(err)
	status := http.StatusInternalServerError
	errType := "api_error"
	switch code {
	case application.CodeValidation, application.CodeUnsupported, application.CodeContentPolicy, application.CodePlanRequired, application.CodeRiskBlocked:
		status = http.StatusBadRequest
		errType = "invalid_request_error"
	case application.CodeAuthRequired:
		status = http.StatusUnauthorized
		errType = "authentication_error"
	case application.CodeNotFound:
		status = http.StatusNotFound
		errType = "invalid_request_error"
	case application.CodeQuotaExhausted, application.CodeQueueFull:
		status = http.StatusTooManyRequests
		errType = "rate_limit_error"
		w.Header().Set("Retry-After", "1")
	case application.CodeTimeout:
		status = http.StatusGatewayTimeout
	case application.CodeTransient:
		status = http.StatusServiceUnavailable
	}
	writeOpenAIError(w, status, err.Error(), errType, strings.ToLower(code))
}

func writeOpenAIError(w http.ResponseWriter, status int, message, errType, code string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"message": message,
			"type":    errType,
			"code":    code,
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(payload)
}

func init() {
	flags := serveCmd.PersistentFlags()
	flags.StringVar(&serveHost, "host", "", "Bind host (default: FLOW_HOST or 127.0.0.1)")
	flags.IntVar(&servePort, "port", 0, "Bind port (default: FLOW_PORT or 8001)")
	flags.StringVar(&serveAPIKey, "api-key", "", "Bearer token (default: FLOW_API_TOKEN or ~/.gflow/auth.json)")
	flags.StringVar(&servePublicURL, "public-url", "", "External base URL used in generated asset links")
	flags.StringVar(&serveOutputDir, "output", "", "Directory for generated media (default: FLOW_OUTPUT_DIR or ./output)")
	flags.IntVar(&serveMaxConcurrent, "max-concurrent", 1, "Maximum concurrent chat/image requests and queued video jobs")
	addServeServiceCommands(serveCmd)
	rootCmd.AddCommand(serveCmd)
}
