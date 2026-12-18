// Package ai writes commit messages from diffs with an OpenAI-compatible
// chat-completions API or the Codex CLI.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// DefaultBaseURL is used when ai_base_url / openrouter_base_url is unset.
const DefaultBaseURL = "https://openrouter.ai/api/v1"

// DefaultModel is used when ai_model / openrouter_model is unset.
const DefaultModel = "anthropic/claude-sonnet-4"

// Settings selects and configures the provider. Provider is "api" (also when
// empty) or "codex". An empty Model uses Codex's own default for codex and
// DefaultModel for the API.
type Settings struct {
	Provider     string
	APIKey       string
	BaseURL      string
	Model        string
	CommitPrompt string
}

// aiHTTPClient is shared across AI describe calls so connections are pooled,
// and carries a timeout so a wedged endpoint can't hang a generation request
// (and its spinner) forever.
var aiHTTPClient = &http.Client{Timeout: 90 * time.Second}

const defaultCommitPrompt = "Write a clear, concise commit message (subject line only, no body) for this diff. Reply with ONLY the commit message text, nothing else:\n\n"

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model     string        `json:"model"`
	Messages  []chatMessage `json:"messages"`
	MaxTokens int           `json:"max_tokens"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content   string `json:"content"`
			Reasoning string `json:"reasoning"`
		} `json:"message"`
	} `json:"choices"`
}

// Describe generates a commit message for the diff loadDiff returns, using
// the configured provider. The settings are validated before the diff loads.
// Applying the message remains the caller's responsibility.
func Describe(s Settings, loadDiff func() (string, error)) (string, error) {
	switch s.Provider {
	case "", "api":
		if s.APIKey == "" {
			return "", errors.New("No AI API key configured. Add ai_api_key or set ai_provider = \"codex\" in ~/.config/gojo/gojo.toml")
		}
	case "codex":
	default:
		return "", fmt.Errorf("Unknown AI provider %q: use api or codex", s.Provider)
	}

	diffText, err := loadDiff()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(diffText) == "" {
		return "", errors.New("No diff available for this commit")
	}
	prompt := s.CommitPrompt
	if prompt == "" {
		prompt = defaultCommitPrompt
	}
	prompt += diffText

	if s.Provider == "codex" {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		return codexDescribe(ctx, s.Model, prompt)
	}
	return apiDescribe(s, prompt)
}

func apiDescribe(s Settings, prompt string) (string, error) {
	baseURL := s.BaseURL
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	model := s.Model
	if model == "" {
		model = DefaultModel
	}
	reqBody, err := json.Marshal(chatRequest{
		Model:     model,
		Messages:  []chatMessage{{Role: "user", Content: prompt}},
		MaxTokens: 2048,
	})
	if err != nil {
		return "", err
	}

	endpoint := strings.TrimRight(baseURL, "/") + "/chat/completions"
	req, err := http.NewRequest("POST", endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.APIKey)

	resp, err := aiHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := string(body)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return "", fmt.Errorf("AI API error (%d): %s", resp.StatusCode, snippet)
	}

	var parsed chatResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("Empty response from AI")
	}
	msg := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if msg == "" {
		msg = strings.TrimSpace(parsed.Choices[0].Message.Reasoning)
	}
	if msg == "" {
		return "", errors.New("Empty response from AI")
	}
	return msg, nil
}
