package main

import (
	"strings"
	"testing"
)

func TestProviderSettingsFromEnv(t *testing.T) {
	tests := []struct {
		name        string
		openAIKey   string
		arkKey      string
		baseURL     string
		model       string
		wantAPIKey  string
		wantBaseURL string
		wantModel   string
		wantErr     string
	}{
		{
			name:        "openai env overrides defaults",
			openAIKey:   "sk-test",
			baseURL:     "https://gateway.example/v1",
			model:       "custom-model",
			wantAPIKey:  "sk-test",
			wantBaseURL: "https://gateway.example/v1",
			wantModel:   "custom-model",
		},
		{
			name:        "ark key falls back to volcengine defaults",
			arkKey:      "ark-test",
			wantAPIKey:  "ark-test",
			wantBaseURL: defaultBaseURL,
			wantModel:   defaultModel,
		},
		{
			name:        "openai key wins over ark key",
			openAIKey:   "sk-test",
			arkKey:      "ark-test",
			wantAPIKey:  "sk-test",
			wantBaseURL: defaultBaseURL,
			wantModel:   defaultModel,
		},
		{
			name:    "no key",
			wantErr: "OPENAI_API_KEY",
		},
		{
			name:      "blank keys",
			openAIKey: " ",
			arkKey:    " ",
			wantErr:   "ARK_API_KEY",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OPENAI_API_KEY", tt.openAIKey)
			t.Setenv("ARK_API_KEY", tt.arkKey)
			t.Setenv("OPENAI_BASE_URL", tt.baseURL)
			t.Setenv("OPENAI_MODEL", tt.model)

			apiKey, baseURL, modelID, err := providerSettingsFromEnv()
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %q, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if apiKey != tt.wantAPIKey || baseURL != tt.wantBaseURL || modelID != tt.wantModel {
				t.Fatalf("got (%q, %q, %q), want (%q, %q, %q)",
					apiKey, baseURL, modelID, tt.wantAPIKey, tt.wantBaseURL, tt.wantModel)
			}
		})
	}
}
