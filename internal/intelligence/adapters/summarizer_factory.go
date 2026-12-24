package adapters

import (
	"github.com/omnira/omnira/internal/aiusage/platformai"
	"os"
	"strings"
	"time"

	"github.com/omnira/omnira/internal/aiusage"
	"github.com/omnira/omnira/internal/intelligence/application"
	"github.com/omnira/omnira/internal/intelligence/ports"
	"github.com/omnira/omnira/internal/platform/config"
)

// NewModelRouterFromConfig reuses the provider the conversation summary already uses (same provider, key, timeout and
// global AI switch). Each task may use its own model: OMNIRA_AI_MODEL_TOPIC_CLASSIFY, OMNIRA_AI_MODEL_TOPIC_SUMMARY and OMNIRA_AI_MODEL_COPILOT
// override OMNIRA_AI_MODEL (a small model to classify, a better one to summarize). When AI is not ready the router is
// empty: every task is simply unavailable, never a half-configured attempt that fails at request time.
//
// Every route is built by platformai.PlatformGenerator, i.e. behind the platform AI budget guard; without a guard the router
// is empty (no unguarded platform AI).
func NewModelRouterFromConfig(cfg *config.Config, guard *aiusage.Guard) *application.ModelRouter {
	router := application.NewModelRouter()
	if cfg == nil || !cfg.AIReady() || guard == nil {
		return router
	}
	timeout := time.Duration(cfg.AITimeoutSeconds) * time.Second
	add := func(task application.Task, envName string, maxTokens int) {
		model := strings.TrimSpace(os.Getenv(envName))
		if model == "" {
			model = cfg.AIModel
		}
		gen, err := platformai.PlatformGenerator(guard, cfg.AIProvider, cfg.AIAPIKey, model, timeout)
		if err != nil {
			return
		}
		router.Set(task, application.ModelRoute{Provider: cfg.AIProvider, Model: model, Generator: gen, MaxOutputTokens: maxTokens, Timeout: timeout})
	}
	add(application.TaskTopicClassify, "OMNIRA_AI_MODEL_TOPIC_CLASSIFY", 200)
	add(application.TaskTopicSummary, "OMNIRA_AI_MODEL_TOPIC_SUMMARY", 600)
	add(application.TaskCopilotReply, "OMNIRA_AI_MODEL_COPILOT", 700)
	add(application.TaskClosingSuggest, "OMNIRA_AI_MODEL_CLOSING_SUGGEST", 700)               // ADR-0020: closing summary and follow-up items
	add(application.TaskContextWindowAnalyze, "OMNIRA_AI_MODEL_CONTEXT_WINDOW_ANALYZE", 1200) // CONTEXT.2B: up to 20 facts + summary per window
	// ADR-0060: the group copilot's memory extraction, its consolidation and the draft of a proposal
	add(application.TaskGroupMemory, "OMNIRA_AI_MODEL_GROUP_MEMORY", 3000)
	add(application.TaskGroupConsolidate, "OMNIRA_AI_MODEL_GROUP_CONSOLIDATE", 3000)
	add(application.TaskGroupProposal, "OMNIRA_AI_MODEL_GROUP_PROPOSAL", 500)
	add(application.TaskGroupCopilot, "OMNIRA_AI_MODEL_GROUP_COPILOT", 2000) // F7: up to 12 closed-schema suggestions
	// ADR-0061: classification suggestion — short, structured JSON, no conversation history involved.
	add(application.TaskCommunityClassify, "OMNIRA_AI_MODEL_COMMUNITY_CLASSIFY", 400)
	return router
}

// NewTopicSummarizerFromConfig is the summary task of the router as a TopicSummarizer (nil when unavailable).
func NewTopicSummarizerFromConfig(cfg *config.Config, guard *aiusage.Guard) ports.TopicSummarizer {
	r, err := NewModelRouterFromConfig(cfg, guard).Route(application.TaskTopicSummary)
	if err != nil {
		return nil
	}
	s, err := application.NewAITopicSummarizer(r.Generator, r.Provider, r.Model, r.MaxOutputTokens)
	if err != nil {
		return nil
	}
	return s
}
