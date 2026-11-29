package main

import (
	"bytes"
	"strings"
	"testing"
)

// runRoot executes the real command tree with args and returns its combined
// cobra output and the returned error.
func runRoot(t *testing.T, args ...string) (string, error) {
	t.Helper()

	// Isolate adapter discovery from the developer's machine.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", "")
	t.Setenv("GFLOW_ADAPTER_COMMAND", "")
	t.Setenv("GFLOW_ADAPTER_ARGS_JSON", "")
	t.Setenv("GFLOW_ADAPTER_ENV_JSON", "")
	t.Setenv("GFLOW_PROVIDER", "")

	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	rootCmd.SetArgs(args)
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
		providerFlag = ""
		for _, c := range rootCmd.Commands() {
			c.SilenceUsage = false
		}
	})

	err := rootCmd.Execute()
	return out.String(), err
}

func TestRuntimeErrorPrintsNoUsageAndNoDuplicate(t *testing.T) {
	out, err := runRoot(t, "chat", "hello", "-P", "zz-not-installed")
	if err == nil {
		t.Fatal("expected an error for an uninstalled provider")
	}
	if strings.Contains(out, "Usage:") {
		t.Errorf("runtime failure must not print usage; got:\n%s", out)
	}
	if strings.Contains(out, "Error:") {
		t.Errorf("cobra must not print the error (Execute prints it once); got:\n%s", out)
	}
}

func TestMisuseStillPrintsUsage(t *testing.T) {
	out, err := runRoot(t, "video")
	if err == nil {
		t.Fatal("expected an argument error")
	}
	if !strings.Contains(out, "Usage:") {
		t.Errorf("argument misuse should print usage; got:\n%s", out)
	}
	if strings.Contains(out, "Error:") {
		t.Errorf("cobra must not print the error (Execute prints it once); got:\n%s", out)
	}
}
