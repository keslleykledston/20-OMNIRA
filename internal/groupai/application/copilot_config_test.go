package application

import (
	"testing"
	"time"
)

func TestCopilotConfigFromEnvKeepsTheDebounceAndTheMaximumWaitInRange(t *testing.T) {
	d := DefaultCopilotConfig()
	if d.Policy.Idle != 45*time.Second || d.Policy.MaxAge != 3*time.Minute {
		t.Fatalf("defaults: idle %v, max wait %v (want 45s and 3min)", d.Policy.Idle, d.Policy.MaxAge)
	}
	if err := d.Policy.Validate(); err != nil {
		t.Fatal(err)
	}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	c := CopilotConfigFromEnv(env(map[string]string{"OMNIRA_GROUP_COPILOT_IDLE_SECONDS": "30", "OMNIRA_GROUP_COPILOT_MAX_WAIT_SECONDS": "120"}))
	if c.Policy.Idle != 30*time.Second || c.Policy.MaxAge != 2*time.Minute {
		t.Fatalf("configured: %v %v", c.Policy.Idle, c.Policy.MaxAge)
	}
	// out of range: the default stands (a debounce of 5 seconds or 10 minutes is not a configuration, it is a mistake)
	c = CopilotConfigFromEnv(env(map[string]string{"OMNIRA_GROUP_COPILOT_IDLE_SECONDS": "5", "OMNIRA_GROUP_COPILOT_MAX_WAIT_SECONDS": "9000"}))
	if c.Policy.Idle != 45*time.Second || c.Policy.MaxAge != 3*time.Minute {
		t.Fatalf("out of range: %v %v", c.Policy.Idle, c.Policy.MaxAge)
	}
	// the maximum wait is never shorter than the silence
	c = CopilotConfigFromEnv(env(map[string]string{"OMNIRA_GROUP_COPILOT_IDLE_SECONDS": "60", "OMNIRA_GROUP_COPILOT_MAX_WAIT_SECONDS": "60"}))
	if c.Policy.MaxAge < c.Policy.Idle {
		t.Fatalf("max wait %v < idle %v", c.Policy.MaxAge, c.Policy.Idle)
	}
	if err := c.Policy.Validate(); err != nil {
		t.Fatal(err)
	}
}
