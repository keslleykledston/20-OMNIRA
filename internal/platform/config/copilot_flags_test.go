package config

import "testing"

// CP.05 (found by the real-stack browser journeys): every Copilot/retention switch of this initiative must be READ from its environment variable. OMNIRA_COPILOT_MEDIA_ENABLED
// had a field and a consumer but no line that filled it, so the on-demand media tool could never be switched on. All default OFF; "true" turns each ON, nothing else does.
func TestCopilotAndRetentionSwitchesAreReadFromTheEnvironmentAndDefaultOff(t *testing.T) {
	flags := map[string]func(*Config) bool{
		"OMNIRA_COPILOT_WORKSPACE_ENABLED":   func(c *Config) bool { return c.CopilotWorkspaceEnabled },
		"OMNIRA_COPILOT_DELEGATED_ENABLED":   func(c *Config) bool { return c.CopilotDelegatedEnabled },
		"OMNIRA_COPILOT_MEDIA_ENABLED":       func(c *Config) bool { return c.CopilotMediaEnabled },
		"OMNIRA_RETENTION_EXECUTE_ENABLED":   func(c *Config) bool { return c.RetentionExecuteEnabled },
		"OMNIRA_RETENTION_MEDIA_FROM_POLICY": func(c *Config) bool { return c.RetentionMediaFromPolicy },
	}
	for name, get := range flags {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "")
			if get(Load()) {
				t.Fatalf("%s must default to OFF", name)
			}
			t.Setenv(name, "true")
			if !get(Load()) {
				t.Fatalf("%s=true must turn it ON", name)
			}
			t.Setenv(name, "1")
			if get(Load()) {
				t.Fatalf("%s accepts only the literal \"true\"", name)
			}
		})
	}
}

func TestCopilotCRMConcurrencyDefaultsToTwoAndIsConfigurable(t *testing.T) {
	t.Setenv("OMNIRA_COPILOT_CRM_CONCURRENCY", "")
	if got := Load().CopilotCRMConcurrency; got != 2 {
		t.Fatalf("default = %d, want 2", got)
	}
	t.Setenv("OMNIRA_COPILOT_CRM_CONCURRENCY", "5")
	if got := Load().CopilotCRMConcurrency; got != 5 {
		t.Fatalf("configured = %d, want 5", got)
	}
}
