package config

import (
	stderrors "errors"
	"strings"

	"github.com/xichan96/cortex/agent/model"
	"github.com/xichan96/cortex/agent/model/providers/openai"
	"github.com/xichan96/cortex/agent/types"
	"github.com/xichan96/cortex/pkg/errors"
)

// OpenAIProviderType is the session provider type that serves the OpenAI chat
// completions protocol through the agent/model layer. Any OpenAI-compatible
// endpoint (DeepSeek, Volcengine, a local gateway) uses this type together
// with Provider.BaseURL and DefaultModel.
const OpenAIProviderType = "openai"

func init() {
	RegisterLLMProvider(OpenAIProviderType, NewOpenAIModelProvider)
}

// NewOpenAIModelProvider adapts openai.Provider to types.LLMProvider.
func NewOpenAIModelProvider(cfg *Config) (types.LLMProvider, error) {
	if cfg == nil {
		return nil, stderrors.New("openai: config is required")
	}
	apiKey := strings.TrimSpace(cfg.Provider.APIKey)
	if apiKey == "" {
		return nil, errors.EC_LLM_API_KEY_REQUIRED
	}

	provider := openai.New(openai.Config{
		APIKey:                    apiKey,
		BaseURL:                   cfg.Provider.BaseURL,
		Headers:                   cfg.Provider.Headers,
		PreferMaxCompletionTokens: cfg.Provider.PreferMaxCompletionTokens,
		Retry:                     providerRetry(cfg),
	})

	m := model.ModelFor(provider, cfg.DefaultModel, model.APIOpenAICompletions, []model.Modality{
		model.ModalityText, model.ModalityImage,
	})
	if m == nil {
		return nil, stderrors.New("openai: no model configured")
	}

	opts := model.EngineOptions{MaxTokens: cfg.MaxTokens}
	if lvl := model.ThinkingLevel(strings.ToLower(strings.TrimSpace(cfg.ThinkingLevel))); lvl != "" && lvl != model.ThinkingOff && lvl.IsValid() {
		opts.Thinking = lvl
		// Gateway/custom model IDs are not in the catalog and default to
		// Reasoning=false; an explicit thinking level is an opt-in signal
		// that the endpoint accepts reasoning parameters.
		if !m.Reasoning {
			m.Reasoning = true
		}
	}
	if cfg.Temperature > 0 {
		temperature := float64(cfg.Temperature)
		opts.Temperature = &temperature
	}

	return model.NewEngineProvider(provider, m, opts)
}
