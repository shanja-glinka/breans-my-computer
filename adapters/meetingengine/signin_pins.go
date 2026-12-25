package meetingengine

import (
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/videoengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

// SignInToolsetVersion names the full browser of the same release as the headless one. It is a set of its own: it is
// downloaded only when the owner asks to sign in.
const SignInToolsetVersion = "signin-" + webpage.ChromeVersion

// Parts of the macOS application bundle.
const (
	app = "Google Chrome for Testing.app/Contents"
	fw  = app + "/Frameworks/Google Chrome for Testing Framework.framework/Versions/" + webpage.ChromeVersion
)

// SignInPins returns the archives of the full browser for a target, or false for a platform without one. The licence is
// the one of Chrome for Testing (Chromium, BSD-3-Clause, and Google's terms of the builds); the computer downloads it from
// Google. Every program and library of the archive is pinned and checked again before every run.
func SignInPins(target string) ([]videoengine.Archive, bool) {
	switch target {
	case "darwin-arm64":
		return chromeArchive("mac-arm64", "5e17989f49537c43cc79c976d395f59fdae24d3e5c819922fd7ead662d9ad743", 201509367, webpage.KindApp, [][2]string{
			{fw + "/Google Chrome for Testing Framework", "72cbcd66f3ede56e07523183c115c1219d6b373f771f297721c4cb6ca17e8865"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Alerts).app/Contents/MacOS/Google Chrome for Testing Helper (Alerts)", "dac85c4e41f0993f9249e45872605ce81515b7cced97aee20f84c0bb95f15e55"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Aperitif Alerts).app/Contents/MacOS/Google Chrome for Testing Helper (Aperitif Alerts)", "5c21628acfe636b7eeba2a3ccec623f3abea08d38c9acd0de29e5c72ccc1eeaa"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Aperitif GPU).app/Contents/MacOS/Google Chrome for Testing Helper (Aperitif GPU)", "b6d629c256715b9b352b148be215376716982554bd49cdc25932974f241c6968"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Aperitif Renderer).app/Contents/MacOS/Google Chrome for Testing Helper (Aperitif Renderer)", "613dfd3128c91f4531557328a7af95ce41cfd383eb877f21b349783e8b9d6059"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Aperitif).app/Contents/MacOS/Google Chrome for Testing Helper (Aperitif)", "c0dd0eb3e5ae98e79bce7f7d1568fb6419be86914b3e53dfe9299b59a7a40aa9"},
			{fw + "/Helpers/Google Chrome for Testing Helper (GPU).app/Contents/MacOS/Google Chrome for Testing Helper (GPU)", "22cd457c63327b3f0228a92197f34a5ae01998c39c035a8fae75a721d4ad1317"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Renderer).app/Contents/MacOS/Google Chrome for Testing Helper (Renderer)", "2d7d5bece2cc1e8dd2f4345bf20b9484ef94761bee617280cc8d27c058fb14a1"},
			{fw + "/Helpers/Google Chrome for Testing Helper.app/Contents/MacOS/Google Chrome for Testing Helper", "dc6dac5cbe364c18686cde8e5ee7f7741318d250bf6df64ea3bed66613c5e566"},
			{fw + "/Helpers/app_mode_loader", "96fd0187a7ee43e6ef1360861cdde96e84550e4bb65ec5c8d1e3e700f3e157ca"},
			{fw + "/Helpers/chrome_crashpad_handler", "e796a8d6f91531f2858bc9c570e15a8dd1a9cc794af4160553831d66db8aebd3"},
			{fw + "/Helpers/web_app_shortcut_copier", "07ae541ec8f14758b0e6573eab7e3d7b55bf8a87741b9fe243d4493017b21451"},
			{fw + "/Libraries/WidevineCdm/_platform_specific/mac_arm64/libwidevinecdm.dylib", "e1e9f6b0c77f4251542a2f49dda419c85eda88c5d9ef2721d5d594dc195a6e5f"},
			{fw + "/Libraries/libaperitif.dylib", "b9fdf29e7d59b8d213e9a5ac83edba9907bd19e9429c1c668e25eed9d3c20002"},
			{fw + "/Libraries/libvk_swiftshader.dylib", "4111e85332af2394084aa5a1c878479107081d3214709fe87bb7c97b5fd1feac"},
			{fw + "/Libraries/libvulkan.dylib", "7633e065a17604b1f2f4c5d7a1ce78e6399961a07d83d40e162a0405be242be8"},
			{app + "/MacOS/Google Chrome for Testing", "52ceb7e3755e2e27cfbf1ae0d21c8f78432cca48e3bd89d18f8a527ec7e77b78"},
		}), true
	case "darwin-amd64":
		return chromeArchive("mac-x64", "01d22a50096e9d46979845ec0b71ae54c2bc13334a474575ef7c7bd3f6c3a2dd", 213195981, webpage.KindApp, [][2]string{
			{fw + "/Google Chrome for Testing Framework", "a2788114fc42155a0a63baf722404c7ac925d29bcfdffd366be2e28ee4845382"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Alerts).app/Contents/MacOS/Google Chrome for Testing Helper (Alerts)", "7c63ab849a22251b6ff98fefeadeca515ef5537577b285e4f43cc42a40eff128"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Aperitif Alerts).app/Contents/MacOS/Google Chrome for Testing Helper (Aperitif Alerts)", "c65bb076b19aed65b9cef037b5a5aa0789498caff9408ef58a0faea25e28940e"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Aperitif GPU).app/Contents/MacOS/Google Chrome for Testing Helper (Aperitif GPU)", "f05066e5089510948b9033486742670e425e9c112c2ce04dda8fc250daa58453"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Aperitif Renderer).app/Contents/MacOS/Google Chrome for Testing Helper (Aperitif Renderer)", "1b65a806b2e66433309df7c44816311d2cfa8733d9a1f4d425622918b18422a6"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Aperitif).app/Contents/MacOS/Google Chrome for Testing Helper (Aperitif)", "c3076291658588ecbc33aa417d98a49c0217d645c83920d16a87684b47ab413d"},
			{fw + "/Helpers/Google Chrome for Testing Helper (GPU).app/Contents/MacOS/Google Chrome for Testing Helper (GPU)", "23aebe3c86ad3136d37fbf672b47481f7cd8b39aed9bdc14790638b71bce2805"},
			{fw + "/Helpers/Google Chrome for Testing Helper (Renderer).app/Contents/MacOS/Google Chrome for Testing Helper (Renderer)", "9d0d0209e4ae8d7a53c4c5c2edbd0855d2eb676b373ec28754fad45aa8b40b15"},
			{fw + "/Helpers/Google Chrome for Testing Helper.app/Contents/MacOS/Google Chrome for Testing Helper", "71839ea929557dd3a48d8c95b03aa492aef1f41d6ba3f7fcf9362e53608a0738"},
			{fw + "/Helpers/app_mode_loader", "fb4f01dfa2cc2abd64bb54489925bd2042a00ab767d749f287aa4d26e52ad7f4"},
			{fw + "/Helpers/chrome_crashpad_handler", "83ab703b3c36467a32b0f3ddd266538be3e8ef7e74cb10a9121a13bc66be9df1"},
			{fw + "/Helpers/web_app_shortcut_copier", "7c49cd49c8148256c2ecd9018d6736f359184a6a340f379c76fd2cb89acc4b3c"},
			{fw + "/Libraries/WidevineCdm/_platform_specific/mac_x64/libwidevinecdm.dylib", "5aa6ed51df00f3bea04af125b53a5f4d95502f164bfbaaf26c1dd9be91d2920c"},
			{fw + "/Libraries/libaperitif.dylib", "17b159fa5bc8db5960e83abd9c5e35400e0d832165db5f9a29d6d9e20205519e"},
			{fw + "/Libraries/libvk_swiftshader.dylib", "57a68e216334b80d2a6a99ce328681299038006800f9f4b4611c0aebd2a6a8d0"},
			{fw + "/Libraries/libvulkan.dylib", "001843f127ae5ffe574720304b7f5b78196249cf86f2bce1d3a3c82259bf3aa1"},
			{app + "/MacOS/Google Chrome for Testing", "541230621b8acef9b9697b387801cec3662ac9b7afaf23151f7b146d7e207c9b"},
		}), true
	case "linux-amd64":
		return chromeArchive("linux64", "6b10f4a9d82f26bff4c2ad4884f3ff955245de7cd8c9ec0745eee485fdd2f4eb", 209036698, webpage.KindZip, [][2]string{
			{"WidevineCdm/_platform_specific/linux_x64/libwidevinecdm.so", "cd250e8177183add7029ccc3057217b978779f9c7af800c45083f3cc0139020e"},
			{"chrome", "24768d3628534b47574b567b2c08b74ccf8ee00a13c60bc1ad5937a47e609467"},
			{"chrome_crashpad_handler", "5aa7e36306d4a6fcb933842b2ecc8c08e633d4a01920a9319bfcc4b2fadefd43"},
			{"chrome_sandbox", "7d623d855628ce7b83b23cd1e9274ae29ab8033fb02dfeaf5a55e60f101d88e1"},
			{"libEGL.so", "c8297f82dd5d33a86f0a2dd780b6d4e9d0b9a65776b4a9cfee73f176d4e8f332"},
			{"libGLESv2.so", "04dcb384c1dd066c61cc37f39842d11109ebf2b320d955cbbe1a77325435f60f"},
			{"libvk_swiftshader.so", "06a23d4e3abf6cc5c56f9508dfdd4fadb2ea678a03939ae04659ef01548e9c1d"},
			{"libvulkan.so.1", "c3860c382c28337175ea13f69fd7a5c94afbe836ea2ad5cfc9ef92d2f3aed7f0"},
		}), true
	case "linux-arm64":
		return chromeArchive("linux-arm64", "e843c235a8544e90d5db31d8113d49b3cffc40e57e3701280791a455c2994b5d", 207265436, webpage.KindZip, [][2]string{
			{"WidevineCdm/_platform_specific/linux_arm64/libwidevinecdm.so", "46a70f3a5e37423327c3fb2e3c2b468ddd89bf28470437158ffb51af4ea4da3c"},
			{"chrome", "a02c543ffb87158244bd003075a46158e148f21c6c84ae05e85f0bff14ccd965"},
			{"chrome_crashpad_handler", "b14bfa3dbe87f96920473870e5fb32fd5bc439ca4701b28c62531548dc9c0d68"},
			{"chrome_sandbox", "ae879b76cae0679e97cd02592b8f58bc2f08a2bbf4355c530004d93cbc60dc72"},
			{"libEGL.so", "1c63c188b540c6aff8cd78b98161fa80a4a6b34ffea1c472472c88a66c980de6"},
			{"libGLESv2.so", "8f05e4dca81d6a0bf3ec2f72dfc41e26767f2fd3322d6c136a9dbb41e0ce2546"},
			{"libvk_swiftshader.so", "c307dcbde630b98a879e23b871aeebcf7ac8c29dd31f935e95978fccb5e73c30"},
			{"libvulkan.so.1", "9663280b4bbd231514ce7b7b0c2d9674112b9d97cd36aabc9fff5d56e4ab6b25"},
		}), true
	default:
		return nil, false
	}
}

// chromeArchive is one full browser archive: the whole tree, with the programs also pinned one by one.
func chromeArchive(platform, sum string, size int64, kind string, programs [][2]string) []videoengine.Archive {
	dir := "chrome-" + platform
	a := videoengine.Archive{
		URL: webpage.ChromeBase + platform + "/" + dir + ".zip", SHA256: sum, Size: size, Kind: kind,
		Trees: []videoengine.Tree{{From: dir, To: "browser"}},
	}
	for _, p := range programs {
		a.Members = append(a.Members, videoengine.Member{From: dir + "/" + p[0], To: "browser/" + p[0], SHA256: p[1], Exec: true})
	}
	return []videoengine.Archive{a}
}
