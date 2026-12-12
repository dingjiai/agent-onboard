package ui

import (
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/redact"
)

var defaultSecretEnvVars = []string{"AGENT_ONBOARD_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "GEMINI_API_KEY"}

func MaskSecret(secret string) string { return redact.MaskSecret(secret) }
func ScrubLogText(text string, secrets ...string) string {
	return redact.ScrubText(text, collectSecrets(secrets)...)
}

func ScrubJSONBytes(raw []byte, indent bool, secrets ...string) ([]byte, bool, error) {
	return redact.ScrubJSONWithTransform(raw, indent, nil, collectSecrets(secrets)...)
}

func collectSecrets(explicit []string) []string {
	all := make([]string, 0, len(explicit)+len(defaultSecretEnvVars))
	for _, s := range explicit {
		if trimmed := strings.TrimSpace(s); len(trimmed) >= redact.MinRegisteredSecretLen {
			all = append(all, trimmed)
		}
	}
	for _, envKey := range defaultSecretEnvVars {
		if v := strings.TrimSpace(os.Getenv(envKey)); len(v) >= redact.MinRegisteredSecretLen {
			all = append(all, v)
		}
	}
	return all
}
