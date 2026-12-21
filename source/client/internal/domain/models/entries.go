package models

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"

const (
	codex         = "codex"
	claude        = "claude"
	gemini        = "gemini"
	deepseek      = "deepseek"
	carbon        = "gemini-4-carbon"
	neon          = "gemini-4-neon"
	deepseekPro   = "deepseek-v4-pro"
	deepseekFlash = "deepseek-flash"

	sol         = "gpt-6.2-sol"
	terra       = "gpt-6.1-terra"
	astra       = "gpt-6.3-astra"
	astra62     = "gpt-6.2-astra"
	luna        = "gpt-6-luna"
	opus        = "claude-opus-5-5"
	sonnet      = "claude-sonnet-5-5"
	haiku       = "claude-haiku-5-5"
	oldSol      = "gpt-6.1-sol"
	oldAstra    = "gpt-6-astra"
	gpt6Sol     = "gpt-6-sol"
	gpt56Sol    = "gpt-5.6-sol"
	gpt56Terra  = "gpt-5.6-terra"
	gpt56Luna   = "gpt-5.6-luna"
	gpt55       = "gpt-5.5"
	sonnet5     = "claude-sonnet-5"
	haiku45     = "claude-haiku-4-5"
	haiku45Date = "claude-haiku-4-5-20251001"
	fable51     = "claude-fable-5-1"
)

func effortLevels() []string { return []string{"low", "medium", "high", "xhigh", "max", "ultra"} }

// Current rows preserve the runtime catalog's order and effort policy.
// Standard rates for the new Sol and Astra are from
// https://developers.openai.com/api/docs/pricing (2026-11-17, Astra 6.3 on 2026-12-12).
// Other rate rows retain the reviewed historical table as stored by TariffVersion.
var catalog = newCatalog() //nolint:gochecknoglobals // Fixed registry; public accessors return independent copies.

func newCatalog() []Entry {
	fullEfforts := effortLevels()
	cappedEfforts := fullEfforts[:5]
	haikuEfforts := fullEfforts[:3]

	solRoles := []Purpose{ComputerAllowed, ComputerDefault, AmbientAllowed}
	astraRoles := []Purpose{Frontier, ComputerAllowed, AmbientAllowed}
	lunaRoles := []Purpose{ExecutorDefault, AmbientDefault, AmbientAllowed, CooperatorDefault, PersonaExtraction, BundledCatalog}
	opusRoles := []Purpose{Frontier, ComputerAllowed, AmbientAllowed}
	sonnetRoles := []Purpose{ExecutorDefault, ComputerAllowed, ComputerDefault, AmbientAllowed}

	sonnetRate := standard(20000, 2000, 25000, 40000, 100000)
	haiku45Rate := standard(10000, 1000, 12500, 20000, 50000)

	return []Entry{
		active(sol, codex, []string{"GPT-6.2 Sol"}, fullEfforts, "low", standard(20000, 1000, 25000, 0, 100000), solRoles),
		active(terra, codex, []string{"GPT-6.1 Terra"}, fullEfforts, "low", standard(5000, 250, 6250, 0, 25000), []Purpose{AmbientAllowed}),
		active(astra, codex, []string{"GPT-6.3 Astra"}, fullEfforts, "medium", standard(80000, 4000, 100000, 0, 400000), astraRoles),
		active(luna, codex, []string{"GPT-6 Luna"}, cappedEfforts, "medium", standard(500, 50, 625, 0, 2500), lunaRoles),
		active(opus, claude, []string{"Opus 5.5", "opus", "opus[1m]"}, cappedEfforts, "medium", standard(40000, 2000, 50000, 80000, 200000), opusRoles),
		active(sonnet, claude, []string{"Sonnet 5.5", "sonnet"}, cappedEfforts, "high", sonnetRate, sonnetRoles),
		active(haiku, claude, []string{"Haiku 5.5", "haiku"}, haikuEfforts, "low", Tariff{
			Standard: TokenRates{1000, 100, 1250, 2000, 5000},
			Long:     TokenRates{5000, 500, 6250, 10000, 25000}, Threshold: 100_000,
		}, nil),

		// Standard rates per million tokens, including peak DeepSeek rates, 2026-12-19.
		// https://ai.google.dev/gemini-api/docs/pricing and https://api-docs.deepseek.com/quick_start/pricing
		active(carbon, gemini, []string{"Gemini Carbon"}, fullEfforts[:3], "medium", standard(40000, 2000, 0, 0, 200000), []Purpose{Frontier}),
		active(neon, gemini, []string{"Gemini Neon"}, fullEfforts[:4], "medium", standard(30000, 1500, 0, 0, 150000), []Purpose{ExecutorDefault}),
		active(deepseekPro, deepseek, []string{"DeepSeek V4 Pro"}, []string{"low", "high", "max"}, "high", standard(13200, 440, 0, 0, 39600), []Purpose{Frontier}),
		active(deepseekFlash, deepseek, []string{"DeepSeek V4.1 Flash"}, []string{"low", "high", "max"}, "high", standard(3000, 60, 0, 0, 12000), []Purpose{ExecutorDefault}),

		retire(active(oldSol, codex, []string{"GPT-6.1 Sol"}, fullEfforts, "low", standard(10000, 500, 12500, 0, 50000), solRoles), sol),
		retire(active(astra62, codex, []string{"GPT-6.2 Astra"}, fullEfforts, "medium", standard(80000, 4000, 100000, 0, 400000), astraRoles), astra),
		retire(active(oldAstra, codex, []string{"GPT-6 Astra"}, fullEfforts, "medium", standard(50000, 5000, 62500, 0, 250000), astraRoles), astra),
		retire(active(gpt6Sol, codex, []string{"GPT-6 Sol"}, fullEfforts, "low", standard(10000, 1000, 12500, 0, 50000), nil), oldSol),
		retire(active(sonnet5, claude, []string{"Sonnet 5"}, cappedEfforts, "high", sonnetRate, nil), sonnet),
		retire(active(haiku45, claude, []string{"Haiku 4.5"}, haikuEfforts, "low", haiku45Rate, nil), haiku),
		retire(active(fable51, claude, []string{"Fable 5.1"}, cappedEfforts, "medium", standard(100000, 2500, 125000, 200000, 500000), nil), opus),

		historical(gpt56Sol, codex, oldSol),
		historical(gpt56Terra, codex, oldSol),
		historical(gpt56Luna, codex, luna),
		historical(gpt55, codex, luna),
		historical("opus[1m]", claude, opus),
		historical("opus", claude, opus),
		historical("sonnet", claude, sonnet),
		historical("haiku", claude, sonnet),
		historical(haiku45Date, claude, haiku),
	}
}

func active(id, executor string, labels, efforts []string, defaultEffort string, tariff Tariff, roles []Purpose) Entry {
	return Entry{
		ID: id, Executor: executor, Labels: labels, Efforts: efforts,
		DefaultEffort: defaultEffort, MaxEffort: orchv1.MaxEffort, Tariff: tariff, Roles: roles, State: StateCurrent,
	}
}

func retire(m Entry, successor string) Entry {
	m.State, m.Successor = StateRetired, successor
	return m
}

func historical(id, executor, successor string) Entry {
	return Entry{ID: id, Executor: executor, Labels: []string{id}, State: StateRetired, Successor: successor}
}

func standard(input, read, write, write1h, output int64) Tariff {
	return Tariff{Standard: TokenRates{input, read, write, write1h, output}}
}
