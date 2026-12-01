package model_test

import (
	"context"
	"fmt"

	"github.com/xichan96/cortex/agent/model"
)

// catalogProvider is a minimal model.Provider: it exposes a static catalog and
// intentionally does not implement Stream (the example only resolves metadata).
type catalogProvider struct {
	models []model.Model
}

func (p catalogProvider) ID() string            { return "demo" }
func (p catalogProvider) Models() []model.Model { return p.models }

func (p catalogProvider) Stream(context.Context, *model.Request) (model.Stream, error) {
	return nil, fmt.Errorf("stream is not used in this example")
}

// ExampleModelFor resolves a concrete model from a provider's catalog and
// prices a representative request with the catalog rates.
func ExampleModelFor() {
	provider := catalogProvider{models: []model.Model{{
		ID:            "demo-large",
		Provider:      "demo",
		API:           model.APIAnthropicMessages,
		Input:         []model.Modality{model.ModalityText},
		ContextWindow: 200_000,
		MaxTokens:     8_192,
		Cost: model.Cost{
			InputPerMillion:  3,
			OutputPerMillion: 15,
		},
	}}}

	m := model.ModelFor(provider, "demo-large", model.APIAnthropicMessages, []model.Modality{model.ModalityText})
	fmt.Println(m.Key(), m.Validate() == nil)

	cost := m.Cost.EstimateUsage(model.Usage{Input: 1_000_000, Output: 1_000_000})
	fmt.Printf("%.2f\n", cost.Total)
	// Output:
	// demo/demo-large true
	// 18.00
}
