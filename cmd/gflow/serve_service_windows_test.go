//go:build windows

package main

import (
	"bytes"
	"context"
	"os"
	"os/user"
	"strings"
	"testing"

	"github.com/kayiik/gflow/pkg/application"
)

func TestServeTaskArgumentsUseRequestedSettings(t *testing.T) {
	command := serveTaskArguments(serveTaskSettings{
		host:      "127.0.0.1",
		port:      8181,
		outputDir: `C:\Users\Example User\gflow-output`,
	}, application.ProviderGemini, "https://gflow.example.test/api", 2)
	for _, want := range []string{
		"serve",
		"--host 127.0.0.1",
		"--port 8181",
		"--provider gemini",
		`--output "C:\Users\Example User\gflow-output"`,
		"--max-concurrent 2",
		"--public-url https://gflow.example.test/api",
	} {
		if !strings.Contains(command, want) {
			t.Fatalf("task command %q does not contain %q", command, want)
		}
	}
	if strings.Contains(command, "api-key") {
		t.Fatalf("task command must not contain API credentials: %q", command)
	}
}

func TestServeTaskXMLUsesOwnerInteractiveTokenAndExplicitPaths(t *testing.T) {
	data, err := serveTaskXML(
		"S-1-5-21-123",
		`C:\Users\Example User\go\bin\gflow.exe`,
		`serve --port 8181`,
		`C:\Users\Example User\go\bin`,
		false,
	)
	if err != nil {
		t.Fatalf("serveTaskXML: %v", err)
	}
	xml := string(data)
	for _, want := range []string{
		`encoding="UTF-16"`,
		`<UserId>S-1-5-21-123</UserId>`,
		`<LogonType>InteractiveToken</LogonType>`,
		`<Enabled>false</Enabled>`,
		`<MultipleInstancesPolicy>StopExisting</MultipleInstancesPolicy>`,
		`<Command>C:\Users\Example User\go\bin\gflow.exe</Command>`,
		`<WorkingDirectory>C:\Users\Example User\go\bin</WorkingDirectory>`,
	} {
		if !strings.Contains(xml, want) {
			t.Fatalf("task XML %q does not contain %q", xml, want)
		}
	}
}

func TestServeTaskNameIsOwnerScoped(t *testing.T) {
	if got, want := serveTaskName("S-1-5-21-123"), "gflow HTTP API - S-1-5-21-123"; got != want {
		t.Fatalf("serveTaskName() = %q, want %q", got, want)
	}
}

func TestExistingTaskIsOwnedByChecksTheTaskPrincipal(t *testing.T) {
	original := scheduledTaskOwner
	t.Cleanup(func() { scheduledTaskOwner = original })
	scheduledTaskOwner = func(_ context.Context, taskName string) (string, error) {
		if want := "gflow HTTP API - S-1-5-21-123"; taskName != want {
			t.Fatalf("task name = %q, want %q", taskName, want)
		}
		return "S-1-5-21-123", nil
	}

	exists, err := existingTaskIsOwnedBy(context.Background(), "gflow HTTP API - S-1-5-21-123", &user.User{Uid: "S-1-5-21-123", Username: "EXAMPLE\\user"})
	if err != nil || !exists {
		t.Fatalf("existingTaskIsOwnedBy() = %v, %v; want true, nil", exists, err)
	}
}

func TestTaskPrincipalBelongsToOwnerBySIDOrUsername(t *testing.T) {
	owner := &user.User{Uid: "S-1-5-21-123", Username: "EXAMPLE\\user"}
	for _, principal := range []string{"s-1-5-21-123", "example\\USER"} {
		if !taskPrincipalBelongsTo(principal, owner) {
			t.Fatalf("taskPrincipalBelongsTo(%q) = false", principal)
		}
	}
	if taskPrincipalBelongsTo("EXAMPLE\\other", owner) {
		t.Fatal("another user was accepted as the task owner")
	}
}

func TestWriteTaskXMLUsesUTF16LE(t *testing.T) {
	definition, err := serveTaskXML("S-1-5-21-123", "gflow.exe", "serve", `C:\gflow`, false)
	if err != nil {
		t.Fatal(err)
	}
	path, err := writeTaskXML(definition)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte{0xFF, 0xFE}) {
		t.Fatalf("task XML does not have a UTF-16LE byte-order mark: %x", data[:min(8, len(data))])
	}
}

func TestDisableAndQuiesceServeTaskEndsRunningTaskBeforeReturning(t *testing.T) {
	originalRun := scheduledTaskRun
	originalState := scheduledTaskState
	t.Cleanup(func() {
		scheduledTaskRun = originalRun
		scheduledTaskState = originalState
	})
	states := []int{taskStateRunning, taskStateDisabled}
	stateIndex := 0
	scheduledTaskState = func(_ context.Context, taskName string) (int, error) {
		if taskName != "gflow HTTP API - S-1-5-21-123" {
			t.Fatalf("task name = %q", taskName)
		}
		state := states[min(stateIndex, len(states)-1)]
		stateIndex++
		return state, nil
	}
	var calls []string
	scheduledTaskRun = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		return "", nil
	}
	if err := disableAndQuiesceServeTask(context.Background(), "gflow HTTP API - S-1-5-21-123"); err != nil {
		t.Fatalf("disableAndQuiesceServeTask: %v", err)
	}
	if got, want := strings.Join(calls, "\n"), "/Change /TN gflow HTTP API - S-1-5-21-123 /Disable\n/End /TN gflow HTTP API - S-1-5-21-123"; got != want {
		t.Fatalf("scheduler calls = %q, want %q", got, want)
	}
}

func TestServeServiceCommandsAreRegistered(t *testing.T) {
	found := map[string]bool{}
	for _, command := range serveCmd.Commands() {
		found[command.Name()] = true
	}
	for _, name := range []string{"install", "status", "uninstall"} {
		if !found[name] {
			t.Fatalf("serve subcommand %q is not registered", name)
		}
	}
}
