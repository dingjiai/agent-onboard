package ui

import (
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/redact"
)

var (
	globalSecrets        = redact.NewSecretRegistry()
	defaultSecretEnvVars = []string{"AGENT_ONBOARD_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"}
)

func RegisterSecret(secrets ...string)                    { globalSecrets.Register(secrets...) }
func MaskSecret(secret string) string                     { return redact.MaskSecret(secret) }
func Redact(text string, secrets ...string) string        { return redact.Redact(text, secrets...) }
func RedactSecrets(text string, secrets ...string) string { return ScrubLogText(text, secrets...) }
func IsSensitiveKey(key string) bool                      { return redact.IsSensitiveKey(key) }
func ScrubLogText(text string, secrets ...string) string {
	return redact.ScrubText(text, collectSecrets(secrets)...)
}

func ScrubJSONBytes(raw []byte, indent bool, secrets ...string) ([]byte, bool, error) {
	return redact.ScrubJSONWithTransform(raw, indent, nil, collectSecrets(secrets)...)
}

func collectSecrets(explicit []string) []string {
	reg := globalSecrets.Secrets()
	all := make([]string, 0, len(explicit)+len(reg)+len(defaultSecretEnvVars))
	for _, s := range explicit {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			all = append(all, trimmed)
		}
	}
	all = append(all, reg...)
	for _, envKey := range defaultSecretEnvVars {
		if v := strings.TrimSpace(os.Getenv(envKey)); len(v) >= 6 {
			all = append(all, v)
		}
	}
	return all
}
