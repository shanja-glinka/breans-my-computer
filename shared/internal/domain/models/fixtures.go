package models

// TestSol and the other Test identifiers are fixtures for current and
// historical runtimes. Test-only provider snapshots stay outside the catalog.
const (
	TestCarbon        = carbon
	TestNeon          = neon
	TestDeepSeekPro   = deepseekPro
	TestDeepSeekFlash = deepseekFlash
	TestSol           = sol
	TestTerra         = terra
	TestAstra         = astra
	TestLuna          = luna
	TestOpus          = opus
	TestSonnet        = sonnet
	TestHaiku         = haiku
	TestRetiredSol    = oldSol
	TestRetiredAstra  = oldAstra
	TestAstra62       = astra62
	TestGPT6Sol       = gpt6Sol
	TestGPT56Sol      = gpt56Sol
	TestGPT56Terra    = gpt56Terra
	TestGPT56Luna     = gpt56Luna
	TestGPT55         = gpt55
	TestSonnet5       = sonnet5
	TestHaiku45       = haiku45
	TestHaiku45Date   = haiku45Date
	TestFable51       = fable51
	TestOpus55        = opus55
	TestSonnet55      = sonnet55
	TestGPT4          = "gpt-4"
	TestGPT55Hyphen   = "gpt-5-5"
	TestSpark         = "gpt-5-spark"
	TestGPT61         = "gpt-6.1"
	TestUnknown       = "gpt-9"
	TestUnlisted      = "gpt-9-unlisted"
	TestSonnet4Date   = "claude-sonnet-4-20250514"
	TestOpus5         = "claude-opus-5"
	TestHaiku5        = "claude-haiku-5"
	// TestHaiku55 is the runtime that records made before the next Haiku keep; it has no registry key while it is current.
	TestHaiku55       = "claude-haiku-5-5"
	TestReportedAstra = "gpt-6.1-astra"
	TestFable52       = "claude-fable-5-2"
)

// TestIDs gives non-Go fixtures the same identifiers as the Go suite.
func TestIDs() map[string]string {
	return map[string]string{
		"sol": TestSol, "terra": TestTerra, "astra": TestAstra, "luna": TestLuna,
		"opus": TestOpus, "sonnet": TestSonnet, "haiku": TestHaiku,
		"retiredSol": TestRetiredSol, "retiredAstra": TestRetiredAstra,
		"gpt6Sol": TestGPT6Sol, "gpt56Sol": TestGPT56Sol, "gpt56Terra": TestGPT56Terra,
		"gpt56Luna": TestGPT56Luna, "gpt55": TestGPT55, "gpt55Hyphen": TestGPT55Hyphen,
		"sonnet5": TestSonnet5, "haiku45": TestHaiku45, "haiku45Date": TestHaiku45Date,
		"fable51": TestFable51, "fable52": TestFable52, "gpt4": TestGPT4, "spark": TestSpark,
		"gpt61": TestGPT61, "unknown": TestUnknown, "unlisted": TestUnlisted,
		"sonnet4Date": TestSonnet4Date, "opus5": TestOpus5, "haiku5": TestHaiku5,
		"opus55": TestOpus55, "sonnet55": TestSonnet55,
		"carbon": TestCarbon, "neon": TestNeon, "deepseekPro": TestDeepSeekPro, "deepseekFlash": TestDeepSeekFlash,
	}
}
