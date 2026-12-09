package platformai

import (
	"errors"
	"time"

	aiadapters "github.com/omnira/omnira/internal/ai/adapters"
	aiports "github.com/omnira/omnira/internal/ai/ports"
	"github.com/omnira/omnira/internal/aiusage"
)

// ErrNoGuard: a platform generator was asked for without the budget guard. There is no unguarded platform AI.
var ErrNoGuard = errors.New("aiusage: the platform AI needs the budget guard")

// PlatformGenerator is the ONLY constructor of a generator that uses the platform's AI key: the provider adapter wrapped by the
// budget guard. TestOnlyPlatformGeneratorBuildsPlatformAI (architecture test) fails if anything else calls
// aiadapters.NewTextGenerator outside tests.
func PlatformGenerator(guard *aiusage.Guard, provider, apiKey, model string, timeout time.Duration) (aiports.TextGenerator, error) {
	if guard == nil {
		return nil, ErrNoGuard
	}
	gen, err := aiadapters.NewTextGenerator(provider, apiKey, model, timeout)
	if err != nil {
		return nil, err
	}
	return guard.Wrap(gen, provider, model, timeout), nil
}

// PlatformChat is the ONLY constructor of a chat generator (multi-turn, tool calling) on the platform's AI key: the provider adapter
// wrapped by the budget guard. A provider without chat support yields ports.ErrChatUnsupported. The architecture test fails if anything
// else calls aiadapters.NewChatGenerator outside tests.
func PlatformChat(guard *aiusage.Guard, provider, apiKey, model string, timeout time.Duration) (aiports.ChatGenerator, error) {
	if guard == nil {
		return nil, ErrNoGuard
	}
	gen, err := aiadapters.NewChatGenerator(provider, apiKey, model, timeout)
	if err != nil {
		return nil, err
	}
	return guard.WrapChat(gen, provider, model, timeout), nil
}
