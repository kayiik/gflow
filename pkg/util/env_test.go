package util

import "testing"

func TestChildEnvDoesNotExposeLocalAPISecrets(t *testing.T) {
	t.Setenv("FLOW_API_TOKEN", "api-secret")
	t.Setenv("FLOW_BRIDGE_TOKEN", "bridge-secret")
	t.Setenv("GFLOW_API_TOKEN", "legacy-secret")
	t.Setenv("GFLOW_ADAPTER_HELPER_MODE", "test")

	values := make(map[string]string)
	for _, entry := range ChildEnv() {
		for i := 0; i < len(entry); i++ {
			if entry[i] == '=' {
				values[entry[:i]] = entry[i+1:]
				break
			}
		}
	}
	for _, key := range []string{"FLOW_API_TOKEN", "FLOW_BRIDGE_TOKEN", "GFLOW_API_TOKEN"} {
		if _, ok := values[key]; ok {
			t.Fatalf("ChildEnv exposed %s", key)
		}
	}
	if values["GFLOW_ADAPTER_HELPER_MODE"] != "test" {
		t.Fatalf("helper environment was not preserved: %q", values["GFLOW_ADAPTER_HELPER_MODE"])
	}
}
