package wire

// Key providers of users' own API keys (IMPL-050 D-B).
const (
	KeyProviderOpenAI    = "openai"
	KeyProviderAnthropic = "anthropic"
	KeyProviderGemini    = "gemini"
	KeyProviderDeepSeek  = "deepseek"
)

// KeyProviderForExecutor is the single owner of the runtime to key
// provider mapping, shared by Core and host workers through this contract:
// the codex CLI takes an OpenAI key and the claude CLI an Anthropic key.
func KeyProviderForExecutor(executor string) (string, bool) {
	switch executor {
	case "codex":
		return KeyProviderOpenAI, true
	case "claude":
		return KeyProviderAnthropic, true
	case KeyProviderGemini, KeyProviderDeepSeek:
		return executor, true
	}
	return "", false
}

// APIExecutor identifies a host adapter that runs in process without a CLI login.
func APIExecutor(name string) bool { return name == KeyProviderGemini || name == KeyProviderDeepSeek }

// RelayOnlyVersion marks an API adapter that can only accept an attempt-bound key.
// It has no host credential and must never be selected for platform funding.
const RelayOnlyVersion = "byok-only-v1"

// RuntimeExecutor admits a configured runtime independently of whether it is a CLI or a provider SDK.
func RuntimeExecutor(name string) bool {
	_, ok := KeyProviderForExecutor(name)
	return ok
}

// RuntimeExecutors lists the names a host can serve, in display order.
func RuntimeExecutors() []string {
	return []string{"codex", "claude", KeyProviderGemini, KeyProviderDeepSeek}
}
