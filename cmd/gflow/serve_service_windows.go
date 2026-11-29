//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/kayiik/gflow/pkg/application"
	"github.com/kayiik/gflow/pkg/config"
	"github.com/spf13/cobra"
	"golang.org/x/sys/windows"
)

const (
	serveTaskNamePrefix = "gflow HTTP API"
	taskStateDisabled   = 1
	taskStateQueued     = 2
	taskStateReady      = 3
	taskStateRunning    = 4
)

var (
	serveExecutablePath = os.Executable
	scheduledTaskRun    = runScheduledTask
	scheduledTaskState  = queryScheduledTaskState
	scheduledTaskOwner  = queryScheduledTaskOwner
)

func addServeServiceCommands(parent *cobra.Command) {
	parent.AddCommand(
		&cobra.Command{
			Use:   "install",
			Short: "Install the HTTP API as a background task for the current Windows user",
			Args:  cobra.NoArgs,
			RunE:  installServeTask,
		},
		&cobra.Command{
			Use:   "status",
			Short: "Show the background HTTP API task status",
			Args:  cobra.NoArgs,
			RunE:  statusServeTask,
		},
		&cobra.Command{
			Use:   "uninstall",
			Short: "Remove the background HTTP API task",
			Args:  cobra.NoArgs,
			RunE:  uninstallServeTask,
		},
	)
}

type serveTaskSettings struct {
	host      string
	port      int
	outputDir string
}

func installServeTask(cmd *cobra.Command, _ []string) error {
	if strings.TrimSpace(serveAPIKey) != "" {
		return fmt.Errorf("--api-key is not stored in a scheduled task; set FLOW_API_TOKEN for the owner or use the token in ~/.gflow/auth.json")
	}
	settings, err := resolveServeTaskSettings()
	if err != nil {
		return err
	}
	if err := validatePublicURL(servePublicURL); err != nil {
		return err
	}
	exe, err := serveExecutablePath()
	if err != nil {
		return fmt.Errorf("resolve gflow executable: %w", err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return fmt.Errorf("resolve absolute executable path: %w", err)
	}
	owner, err := currentTaskOwner()
	if err != nil {
		return err
	}
	taskName := serveTaskName(owner.Uid)
	args := serveTaskArguments(settings, application.ProviderID(getProvider()), servePublicURL, serveMaxConcurrent)
	xmlData, err := serveTaskXML(owner.Uid, exe, args, filepath.Dir(exe), false)
	if err != nil {
		return fmt.Errorf("build background task definition: %w", err)
	}
	xmlPath, err := writeTaskXML(xmlData)
	if err != nil {
		return fmt.Errorf("write background task definition: %w", err)
	}
	defer os.Remove(xmlPath)

	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	existing, err := existingTaskIsOwnedBy(ctx, taskName, owner)
	if err != nil {
		return err
	}
	if existing {
		if err := disableAndQuiesceServeTask(ctx, taskName); err != nil {
			return err
		}
	}
	createArgs := []string{"/Create", "/TN", taskName, "/XML", xmlPath}
	if existing {
		createArgs = append(createArgs, "/F")
	}
	if output, err := scheduledTaskRun(ctx, createArgs...); err != nil {
		return fmt.Errorf("create disabled background task: %w%s", err, taskOutputSuffix(output))
	}
	if output, err := scheduledTaskRun(ctx, "/Change", "/TN", taskName, "/Enable"); err != nil {
		return fmt.Errorf("enable background task: %w%s", err, taskOutputSuffix(output))
	}
	if output, err := scheduledTaskRun(ctx, "/Run", "/TN", taskName); err != nil {
		_ = disableAndQuiesceServeTask(ctx, taskName)
		return fmt.Errorf("background task was installed but start could not be requested: %w%s", err, taskOutputSuffix(output))
	}

	fmt.Fprintf(cmd.OutOrStdout(), "Installed %q for %s; a start was requested. It will start again when that user signs in.\n", taskName, owner.Username)
	fmt.Fprintln(cmd.OutOrStdout(), "Check readiness with `gflow serve status`; manage it with `gflow serve uninstall`.")
	return nil
}

func statusServeTask(cmd *cobra.Command, _ []string) error {
	owner, err := currentTaskOwner()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	output, err := scheduledTaskRun(ctx, "/Query", "/TN", serveTaskName(owner.Uid), "/FO", "LIST", "/V")
	if err != nil {
		return fmt.Errorf("query background task: %w%s", err, taskOutputSuffix(output))
	}
	_, err = fmt.Fprint(cmd.OutOrStdout(), output)
	return err
}

func uninstallServeTask(cmd *cobra.Command, _ []string) error {
	owner, err := currentTaskOwner()
	if err != nil {
		return err
	}
	taskName := serveTaskName(owner.Uid)
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	existing, err := existingTaskIsOwnedBy(ctx, taskName, owner)
	if err != nil {
		return err
	}
	if !existing {
		return fmt.Errorf("cannot verify ownership of background task %q; it may not exist", taskName)
	}
	if err := disableAndQuiesceServeTask(ctx, taskName); err != nil {
		return err
	}
	output, err := scheduledTaskRun(ctx, "/Delete", "/TN", taskName, "/F")
	if err != nil {
		return fmt.Errorf("remove background task: %w%s", err, taskOutputSuffix(output))
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Removed %q.\n", taskName)
	return nil
}

func resolveServeTaskSettings() (serveTaskSettings, error) {
	cfg := config.LoadConfig()
	host := strings.TrimSpace(serveHost)
	if host == "" {
		host = cfg.Host
	}
	if err := validateServeHost(host); err != nil {
		return serveTaskSettings{}, err
	}
	port := servePort
	if port == 0 {
		port = cfg.Port
	}
	if err := config.ValidatePort(port); err != nil {
		return serveTaskSettings{}, err
	}
	if serveMaxConcurrent < 1 {
		return serveTaskSettings{}, fmt.Errorf("max-concurrent must be at least 1")
	}
	outputDir := strings.TrimSpace(serveOutputDir)
	if outputDir == "" {
		outputDir = cfg.OutputDir
	}
	outputDir, err := filepath.Abs(outputDir)
	if err != nil {
		return serveTaskSettings{}, fmt.Errorf("resolve output directory: %w", err)
	}
	return serveTaskSettings{host: host, port: port, outputDir: outputDir}, nil
}

func currentTaskOwner() (*user.User, error) {
	owner, err := user.Current()
	if err != nil {
		return nil, fmt.Errorf("resolve current Windows user: %w", err)
	}
	if strings.TrimSpace(owner.Username) == "" || strings.TrimSpace(owner.Uid) == "" {
		return nil, fmt.Errorf("current Windows user has no usable name or SID")
	}
	return owner, nil
}

func serveTaskName(ownerSID string) string {
	return serveTaskNamePrefix + " - " + ownerSID
}

func serveTaskArguments(settings serveTaskSettings, provider application.ProviderID, publicURL string, maxConcurrent int) string {
	args := []string{
		"serve",
		"--host", settings.host,
		"--port", strconv.Itoa(settings.port),
		"--provider", string(provider),
		"--output", settings.outputDir,
		"--max-concurrent", strconv.Itoa(maxConcurrent),
	}
	if publicURL = strings.TrimSpace(publicURL); publicURL != "" {
		args = append(args, "--public-url", publicURL)
	}
	return windowsCommandLine(args)
}

func windowsCommandLine(args []string) string {
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		quoted = append(quoted, quoteWindowsArg(arg))
	}
	return strings.Join(quoted, " ")
}

func quoteWindowsArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if !strings.ContainsAny(arg, " \t\"") {
		return arg
	}
	var out strings.Builder
	out.WriteByte('"')
	backslashes := 0
	for _, r := range arg {
		if r == '\\' {
			backslashes++
			continue
		}
		if r == '"' {
			out.WriteString(strings.Repeat("\\", backslashes*2+1))
			out.WriteRune(r)
			backslashes = 0
			continue
		}
		out.WriteString(strings.Repeat("\\", backslashes))
		backslashes = 0
		out.WriteRune(r)
	}
	out.WriteString(strings.Repeat("\\", backslashes*2))
	out.WriteByte('"')
	return out.String()
}

type scheduledTaskDefinition struct {
	XMLName      xml.Name                  `xml:"Task"`
	Version      string                    `xml:"version,attr"`
	XMLNS        string                    `xml:"xmlns,attr"`
	Registration scheduledTaskRegistration `xml:"RegistrationInfo"`
	Triggers     scheduledTaskTriggers     `xml:"Triggers"`
	Principals   scheduledTaskPrincipals   `xml:"Principals"`
	Settings     scheduledTaskSettingsXML  `xml:"Settings"`
	Actions      scheduledTaskActions      `xml:"Actions"`
}

type scheduledTaskRegistration struct {
	Author      string `xml:"Author"`
	Description string `xml:"Description"`
}

type scheduledTaskTriggers struct {
	Logon scheduledTaskLogonTrigger `xml:"LogonTrigger"`
}

type scheduledTaskLogonTrigger struct {
	Enabled bool   `xml:"Enabled"`
	UserID  string `xml:"UserId"`
}

type scheduledTaskPrincipals struct {
	Principal scheduledTaskPrincipal `xml:"Principal"`
}

type scheduledTaskPrincipal struct {
	ID        string `xml:"id,attr"`
	UserID    string `xml:"UserId"`
	LogonType string `xml:"LogonType"`
	RunLevel  string `xml:"RunLevel"`
}

type scheduledTaskSettingsXML struct {
	Enabled                    bool   `xml:"Enabled"`
	MultipleInstancesPolicy    string `xml:"MultipleInstancesPolicy"`
	DisallowStartIfOnBatteries bool   `xml:"DisallowStartIfOnBatteries"`
	StopIfGoingOnBatteries     bool   `xml:"StopIfGoingOnBatteries"`
	AllowHardTerminate         bool   `xml:"AllowHardTerminate"`
	StartWhenAvailable         bool   `xml:"StartWhenAvailable"`
	ExecutionTimeLimit         string `xml:"ExecutionTimeLimit"`
}

type scheduledTaskActions struct {
	Context string            `xml:"Context,attr"`
	Exec    scheduledTaskExec `xml:"Exec"`
}

type scheduledTaskExec struct {
	Command          string `xml:"Command"`
	Arguments        string `xml:"Arguments"`
	WorkingDirectory string `xml:"WorkingDirectory"`
}

func serveTaskXML(ownerSID, executable, arguments, workingDirectory string, enabled bool) ([]byte, error) {
	definition := scheduledTaskDefinition{
		Version: "1.4",
		XMLNS:   "http://schemas.microsoft.com/windows/2004/02/mit/task",
		Registration: scheduledTaskRegistration{
			Author:      ownerSID,
			Description: "gflow OpenAI-compatible HTTP API",
		},
		Triggers: scheduledTaskTriggers{Logon: scheduledTaskLogonTrigger{Enabled: true, UserID: ownerSID}},
		Principals: scheduledTaskPrincipals{Principal: scheduledTaskPrincipal{
			ID: "Owner", UserID: ownerSID, LogonType: "InteractiveToken", RunLevel: "LeastPrivilege",
		}},
		Settings: scheduledTaskSettingsXML{
			Enabled:                    enabled,
			MultipleInstancesPolicy:    "StopExisting",
			DisallowStartIfOnBatteries: false,
			StopIfGoingOnBatteries:     false,
			AllowHardTerminate:         true,
			StartWhenAvailable:         true,
			ExecutionTimeLimit:         "PT0S",
		},
		Actions: scheduledTaskActions{Context: "Owner", Exec: scheduledTaskExec{
			Command: executable, Arguments: arguments, WorkingDirectory: workingDirectory,
		}},
	}
	data, err := xml.MarshalIndent(definition, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte("<?xml version=\"1.0\" encoding=\"UTF-16\"?>\n"), data...), nil
}

func writeTaskXML(data []byte) (string, error) {
	file, err := os.CreateTemp("", "gflow-http-api-*.xml")
	if err != nil {
		return "", err
	}
	path := file.Name()
	utf16Data := utf16.Encode([]rune(string(data)))
	buffer := make([]byte, 2+len(utf16Data)*2)
	binary.LittleEndian.PutUint16(buffer, 0xFEFF)
	for i, value := range utf16Data {
		binary.LittleEndian.PutUint16(buffer[2+i*2:], value)
	}
	if _, err := file.Write(buffer); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func existingTaskIsOwnedBy(ctx context.Context, taskName string, owner *user.User) (bool, error) {
	principal, err := scheduledTaskOwner(ctx, taskName)
	if err != nil {
		return false, nil // /Create without /F is safe when the task is absent or cannot be queried.
	}
	if !taskPrincipalBelongsTo(principal, owner) {
		return false, fmt.Errorf("refusing to replace task %q because it is not owned by the current Windows user", taskName)
	}
	return true, nil
}

func disableAndQuiesceServeTask(ctx context.Context, taskName string) error {
	output, err := scheduledTaskRun(ctx, "/Change", "/TN", taskName, "/Disable")
	if err != nil {
		return fmt.Errorf("disable background task: %w%s", err, taskOutputSuffix(output))
	}
	for {
		state, err := scheduledTaskState(ctx, taskName)
		if err != nil {
			return fmt.Errorf("query disabled background task state: %w", err)
		}
		switch state {
		case taskStateDisabled:
			return nil
		case taskStateRunning:
			output, err := scheduledTaskRun(ctx, "/End", "/TN", taskName)
			if err != nil {
				state, queryErr := scheduledTaskState(ctx, taskName)
				if queryErr == nil && state == taskStateDisabled {
					return nil
				}
				return fmt.Errorf("stop background task: %w%s", err, taskOutputSuffix(output))
			}
		case taskStateQueued, taskStateReady:
			// A trigger that raced with disabling is still settling.
		default:
			return fmt.Errorf("unexpected background task state %d after disable", state)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for background task to stop: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func taskPrincipalBelongsTo(principal string, owner *user.User) bool {
	principal = strings.TrimSpace(principal)
	return strings.EqualFold(principal, owner.Uid) || strings.EqualFold(principal, owner.Username)
}

func runScheduledTask(ctx context.Context, args ...string) (string, error) {
	directory, err := windows.GetSystemDirectory()
	if err != nil {
		return "", fmt.Errorf("resolve Windows system directory: %w", err)
	}
	path := filepath.Join(directory, "schtasks.exe")
	output, err := exec.CommandContext(ctx, path, args...).CombinedOutput()
	return string(output), err
}

func queryScheduledTaskState(ctx context.Context, taskName string) (int, error) {
	output, err := runTaskPowerShell(ctx, taskName, "[Console]::Out.Write([int]$task.State)")
	if err != nil {
		return 0, err
	}
	state, err := strconv.Atoi(strings.TrimSpace(output))
	if err != nil {
		return 0, fmt.Errorf("parse task state %q: %w", strings.TrimSpace(output), err)
	}
	return state, nil
}

func queryScheduledTaskOwner(ctx context.Context, taskName string) (string, error) {
	output, err := runTaskPowerShell(ctx, taskName, "[Console]::Out.Write($task.Principal.UserId)")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(output), nil
}

func runTaskPowerShell(ctx context.Context, taskName, action string) (string, error) {
	directory, err := windows.GetSystemDirectory()
	if err != nil {
		return "", fmt.Errorf("resolve Windows system directory: %w", err)
	}
	powershell := filepath.Join(filepath.Dir(directory), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	quotedName := strings.ReplaceAll(taskName, "'", "''")
	script := "$task = Get-ScheduledTask -TaskName '" + quotedName + "' -ErrorAction Stop; " + action
	output, err := exec.CommandContext(ctx, powershell, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("read task details: %w%s", err, taskOutputSuffix(string(output)))
	}
	return string(output), nil
}

func taskOutputSuffix(output string) string {
	if output = strings.TrimSpace(output); output != "" {
		return ": " + output
	}
	return ""
}
