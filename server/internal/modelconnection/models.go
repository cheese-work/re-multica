package modelconnection

const (
	Sonnet = "claude-sonnet-5-6"
	Opus   = "claude-opus-5-6"
)

type modelProfile struct {
	id                                   string
	inputLimit, outputLimit              int64
	input, output, cacheWrite, cacheRead int64
}

// Anthropic standard pricing and provider limits verified 2026-12-30.
// https://platform.claude.com/docs/en/about-claude/pricing
// https://platform.claude.com/docs/en/models/overview
// Both models support 1M context and 128K output. The pinned gateway profile
// must enforce 200K priced input and 32K output per request. Rates are tenths
// of a microusd per token, with cache writes reserved at the one-hour rate.
var models = map[string]modelProfile{
	Sonnet: {Sonnet, 200_000, 32_000, 20, 100, 40, 1},
	Opus:   {Opus, 200_000, 32_000, 40, 200, 80, 2},
}

func SupportsModel(id string) bool {
	_, ok := models[id]
	return ok
}

func (p modelProfile) reservation() int {
	return int((p.inputLimit*p.cacheWrite + p.outputLimit*p.output) / 10)
}
