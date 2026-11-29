package adapter_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kayiik/gflow/pkg/adapter"
	"github.com/kayiik/gflow/pkg/application"
	"github.com/kayiik/gflow/pkg/history"
	"github.com/kayiik/gflow/pkg/mcp"
)

func TestAdapterBackendApplicationFlowAndClose(t *testing.T) {
	payload := []byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GFLOW_ADAPTER_HELPER_ASSET_URL", server.URL+"/asset")

	client, err := startHelper(t, "success-env-url", 0)
	if err != nil {
		t.Fatal(err)
	}
	var entries []history.Entry
	backend, err := adapter.NewBackend(client, t.TempDir(), adapter.WithPollInterval(time.Millisecond), adapter.WithHistoryWriter(func(entry history.Entry) error {
		entries = append(entries, entry)
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	service := application.NewMediaService(backend, 1)
	job, err := service.EnqueueVideo(context.Background(), application.VideoRequest{Prompt: "move", Resolution: "720p"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		current, ok := service.VideoJob(job.ID)
		if ok && current.Status == "completed" {
			got, err := os.ReadFile(current.FilePath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, payload) || len(entries) != 1 || entries[0].Type != "video" {
				t.Fatalf("payload/history mismatch: bytes=%v entries=%+v", got, entries)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job did not complete: %+v", current)
		}
		time.Sleep(time.Millisecond)
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GenerateImage(context.Background(), application.ImageRequest{Prompt: "draw"}); err != adapter.ErrClosed {
		t.Fatalf("adapter after service close error = %v, want ErrClosed", err)
	}
}

func TestAdapterBackendThroughMCPAndClose(t *testing.T) {
	payload := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GFLOW_ADAPTER_HELPER_ASSET_URL", server.URL+"/asset")

	client, err := startHelper(t, "success-env-url", 0)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := adapter.NewBackend(client, t.TempDir(), adapter.WithHistoryWriter(func(history.Entry) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	capabilities := application.NewMediaService(backend, 1)
	serverMCP := mcp.NewServerWithCapabilities(capabilities)
	input := strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"generate_flow_image\",\"arguments\":{\"prompt\":\"draw\",\"count\":2}}}\n")
	var output bytes.Buffer
	if err := serverMCP.RunWithIO(input, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `Generated 1 image`) || !strings.Contains(output.String(), `image-1`) {
		t.Fatalf("MCP output = %s", output.String())
	}
	if _, err := client.GenerateImage(context.Background(), application.ImageRequest{Prompt: "draw"}); err != adapter.ErrClosed {
		t.Fatalf("adapter after MCP close error = %v, want ErrClosed", err)
	}
}

func TestVideoDeadlineLeavesAdapterUsable(t *testing.T) {
	client, err := startHelper(t, "video-running", 0)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := adapter.NewBackend(client, t.TempDir(), adapter.WithPollInterval(time.Millisecond), adapter.WithHistoryWriter(func(history.Entry) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = backend.GenerateVideo(ctx, application.VideoRequest{Prompt: "move"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("video error = %v, want deadline exceeded", err)
	}
	if _, err := client.GenerateImage(context.Background(), application.ImageRequest{Prompt: "draw", Count: 2}); err != nil {
		t.Fatalf("adapter was closed after video deadline: %v", err)
	}
}

func TestCanceledImageRestartsAdapter(t *testing.T) {
	marker := t.TempDir() + "/first-call"
	t.Setenv("GFLOW_ADAPTER_HELPER_BLOCK_ONCE_MARKER", marker)
	client, err := startHelper(t, "block-once", 0)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := adapter.NewBackend(client, t.TempDir(), adapter.WithHistoryWriter(func(history.Entry) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = backend.GenerateImage(ctx, application.ImageRequest{Prompt: "draw", Count: 2})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled image error = %v, want deadline exceeded", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		callCtx, callCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		_, err = client.GenerateImage(callCtx, application.ImageRequest{Prompt: "draw", Count: 2})
		callCancel()
		if err == nil {
			return
		}
		if !errors.Is(err, adapter.ErrClosed) && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("adapter recovery error = %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("adapter did not restart after a canceled image request")
}

func TestCanceledQueuedVideoIsNotSubmitted(t *testing.T) {
	dir := t.TempDir()
	imageMarker := dir + "/image-started"
	videoMarker := dir + "/video-submitted"
	t.Setenv("GFLOW_ADAPTER_HELPER_IMAGE_MARKER", imageMarker)
	t.Setenv("GFLOW_ADAPTER_HELPER_VIDEO_MARKER", videoMarker)
	client, err := startHelper(t, "delay-image-and-record-video", 0)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := adapter.NewBackend(client, t.TempDir(), adapter.WithHistoryWriter(func(history.Entry) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })

	imageDone := make(chan error, 1)
	go func() {
		_, err := client.GenerateImage(context.Background(), application.ImageRequest{Prompt: "draw", Count: 2})
		imageDone <- err
	}()
	deadline := time.Now().Add(time.Second)
	for {
		if _, err := os.Stat(imageMarker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("image call did not acquire the adapter gate")
		}
		time.Sleep(time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = backend.GenerateVideo(ctx, application.VideoRequest{Prompt: "move"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("video error = %v, want deadline exceeded", err)
	}
	if err := <-imageDone; err != nil {
		t.Fatalf("blocking image call error = %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(videoMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("video submit marker error = %v, want no submit", err)
	}
}
