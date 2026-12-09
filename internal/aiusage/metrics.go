package aiusage

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Counters renders the guard's metrics as Prometheus text (appended to /metrics of the API and of the worker). Per process;
// labels never carry a tenant id. Alert on increase(omnira_ai_budget_threshold_crossed_total[...]) > 0.
type Counters struct {
	mu      sync.Mutex
	calls   map[string]uint64
	denied  map[[2]string]uint64
	crossed map[[2]string]uint64
}

func NewCounters() *Counters {
	return &Counters{calls: map[string]uint64{}, denied: map[[2]string]uint64{}, crossed: map[[2]string]uint64{}}
}

func (c *Counters) Call(outcome string) {
	c.mu.Lock()
	c.calls[outcome]++
	c.mu.Unlock()
}

func (c *Counters) Denied(scope, reason string) {
	c.mu.Lock()
	c.denied[[2]string{scope, reason}]++
	c.mu.Unlock()
}

func (c *Counters) Crossed(scope string, level int) {
	c.mu.Lock()
	c.crossed[[2]string{scope, fmt.Sprint(level)}]++
	c.mu.Unlock()
}

func (c *Counters) Render() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	b.WriteString("# HELP omnira_ai_budget_calls_total Platform AI calls seen by the budget guard, by outcome.\n# TYPE omnira_ai_budget_calls_total counter\n")
	keys := make([]string, 0, len(c.calls))
	for k := range c.calls {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "omnira_ai_budget_calls_total{outcome=%q} %d\n", k, c.calls[k])
	}
	render2 := func(name, help, l1, l2 string, m map[[2]string]uint64) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n", name, help, name)
		ks := make([][2]string, 0, len(m))
		for k := range m {
			ks = append(ks, k)
		}
		sort.Slice(ks, func(i, j int) bool { return ks[i][0]+ks[i][1] < ks[j][0]+ks[j][1] })
		for _, k := range ks {
			fmt.Fprintf(&b, "%s{%s=%q,%s=%q} %d\n", name, l1, k[0], l2, k[1], m[k])
		}
	}
	render2("omnira_ai_budget_denied_total", "Platform AI calls refused by a budget limit.", "scope", "reason", c.denied)
	render2("omnira_ai_budget_threshold_crossed_total", "AI budget thresholds (80/100 percent) crossed for the first time in a period.", "scope", "level", c.crossed)
	return b.String()
}
