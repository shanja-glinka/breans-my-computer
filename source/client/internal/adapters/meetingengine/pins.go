package meetingengine

import "github.com/shanja-glinka/agent-threads/services/main/internal/adapters/videoengine"

// MeetingToolsetVersion names one pinned set of the browser, the speech programs and the models. A change of any pin is a
// new version, installed into a new directory beside the old one.
const MeetingToolsetVersion = "2026.12.1"

// Files of an installed toolset.
const (
	browserPath = "browser/chrome-headless-shell"
	asrPath     = "bin/sherpa-onnx-vad-with-offline-asr"
	vadPath     = "models/vad/silero.onnx"
	ruDir       = "models/ru"
	multiDir    = "models/multi"
)

// Archive kinds of the pins of this package ("zip" and "tar.bz2" as in videoengine, "file" is one plain download, "app" is
// a zip with the relative links of a macOS application bundle).
const (
	kindApp  = "app"
	kindZip  = "zip"
	kindTar  = "tar.bz2"
	kindFile = "file"
)

const (
	chromeVersion = "159.0.8154.112"
	chromeBase    = "https://storage.googleapis.com/chrome-for-testing-public/" + chromeVersion + "/"
	sherpaBase    = "https://github.com/k2-fsa/sherpa-onnx/releases/download/"
)

// Targets lists the platforms the toolset is pinned for.
func Targets() []string {
	return []string{"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64"}
}

// Pins returns the archives of the toolset for a target, or false for a platform without them.
//
// Licences: chrome-headless-shell 159.0.8154.112 is Chrome for Testing from Google (Chromium, BSD-3-Clause and the licences
// listed in its LICENSE.headless_shell); sherpa-onnx 1.13.8 is Apache-2.0 and its ONNX Runtime is MIT; GigaAM v4 (ru-en,
// with punctuation) is MIT (salute-developers/GigaAM); Parakeet TDT 0.6b v3 int8 is CC-BY-4.0 (NVIDIA, exported by the
// sherpa-onnx project); silero VAD is MIT. The computer downloads each from its authors; Breans does not redistribute them.
func Pins(target string) ([]videoengine.Archive, bool) {
	var out []videoengine.Archive
	switch target {
	case "darwin-arm64":
		out = append(out,
			shellArchive("mac-arm64", "8f64b835cbc04ab0a6f6cf014fcf5b1acd97bc386045e96d5e3d8fddc9714a54", 105866992, ".dylib", [5]string{
				"c01383e99875e796823e462bc00809b55b04d0047abd57f0bfecd5364a7b58d1", "adf7a79ac52d8eeb305025303e15daca695576e0d3845ba324e04ab608d6ef8a",
				"954c5e3bf366d3b546638f0aab3a3a5eb93111a5e4823bc70183322f6fa1120c", "4111e85332af2394084aa5a1c878479107081d3214709fe87bb7c97b5fd1feac",
				"7633e065a17604b1f2f4c5d7a1ce78e6399961a07d83d40e162a0405be242be8",
			}),
			speechArchive("osx-arm64-shared", "b10e5c7e2c30ea03de9c442655d14860d9edc475c6251d58a8f5f06e913a1d56", 20314448, "libonnxruntime.dylib",
				"1838ed536229b968c78ad229f86c3d248545cacb20248c1656cab42bfd2620fb", "3567d114f7299d559993e536d605a6f46d7bc9d2542004accc80ee9bf5457f0b"))
	case "darwin-amd64":
		out = append(out,
			shellArchive("mac-x64", "07deeee4d25bd2e561f7c5c215dd777e0d691f2088956f73d473323a8d3075a8", 112225692, ".dylib", [5]string{
				"d5ae7b966972570078ea0b8d3a0ad49d204453fd1cb72b0b5249692f82856180", "6e9600733cafc99591eca6ee52c87725b1b3d290fb5c4c650aa55b17838ecc0d",
				"05c4d3c5e6a9fac95fad753a59014d64e715f7a59b48cde56dbe860549b3bc2c", "57a68e216334b80d2a6a99ce328681299038006800f9f4b4611c0aebd2a6a8d0",
				"001843f127ae5ffe574720304b7f5b78196249cf86f2bce1d3a3c82259bf3aa1",
			}),
			speechArchive("osx-x64-shared", "54aad64acee9d2d596535a6080d6f22602a720af5460e1d50461b1e1b06bee40", 22846038, "libonnxruntime.dylib",
				"959835bd0615a74d26e5a0a414cedfd8280e89c6fe418ae18208ce51ad55379c", "2bf27180c09e6fd3f407c9ab25205ebf1ff95f2d53bfa35e35409b5849e0ac70"))
	case "linux-amd64":
		out = append(out,
			shellArchive("linux64", "698e182d4e1144476a76e1453057a7cd8b4a5532270ff8813942df620b02a802", 131970436, ".so", [5]string{
				"a8b58fe0879807d121e7e969032a896f890492a4a2ca125918cee67bff6665f9", "c8297f82dd5d33a86f0a2dd780b6d4e9d0b9a65776b4a9cfee73f176d4e8f332",
				"04dcb384c1dd066c61cc37f39842d11109ebf2b320d955cbbe1a77325435f60f", "06a23d4e3abf6cc5c56f9508dfdd4fadb2ea678a03939ae04659ef01548e9c1d",
				"c3860c382c28337175ea13f69fd7a5c94afbe836ea2ad5cfc9ef92d2f3aed7f0",
			}),
			speechArchive("linux-x64-shared", "c0bdb7907d3a74bba1d55d22bf4d9fa75586cf1530614ebe88a27b9118e015c4", 28156791, "libonnxruntime.so",
				"8b82cb179db57edb0dfc686142756f8d99a065155382d264c45b36e068173414", "4b3607aebd1784b26b6f9b20e4bd974c7ab8287043e4d095cb7d2cb40b5e566e"))
	case "linux-arm64":
		out = append(out,
			shellArchive("linux-arm64", "c9133d3f2ab193c266b6b5611e65d30813c8168896e15d00440df4030757bd00", 130065932, ".so", [5]string{
				"0a0ae9cdeed19e69c21ff4a5df6c499531f949a2ee4e514fe26ad8071ccfd19b", "1c63c188b540c6aff8cd78b98161fa80a4a6b34ffea1c472472c88a66c980de6",
				"8f05e4dca81d6a0bf3ec2f72dfc41e26767f2fd3322d6c136a9dbb41e0ce2546", "c307dcbde630b98a879e23b871aeebcf7ac8c29dd31f935e95978fccb5e73c30",
				"9663280b4bbd231514ce7b7b0c2d9674112b9d97cd36aabc9fff5d56e4ab6b25",
			}),
			speechArchive("linux-aarch64-shared-cpu", "4e3734f82bc1379fd91f219f5869c7e9d03b7a4f7561907d8abca4849c51a789", 28091778, "libonnxruntime.so",
				"cd5d1fd4c421dcaa97bf3870c857c9dbbd165859a4c3fdac050acad423aa5378", "cfc800d4438f15e8d9017521326776ca7117d8783cb847ccccc2fc61ac4d540f"))
	default:
		return nil, false
	}
	return append(out, models()...), true
}

// shellArchive is one chrome-headless-shell archive: the whole tree, with the program and its libraries also pinned one by one so
// they are checked again before every run. sums are the program, libEGL, libGLESv2, libvk_swiftshader and libvulkan.
func shellArchive(platform, sum string, size int64, ext string, sums [5]string) videoengine.Archive {
	dir := "chrome-headless-shell-" + platform
	vulkan := "libvulkan" + ext
	if ext == ".so" {
		vulkan += ".1"
	}
	names := [5]string{"chrome-headless-shell", "libEGL" + ext, "libGLESv2" + ext, "libvk_swiftshader" + ext, vulkan}
	a := videoengine.Archive{
		URL: chromeBase + platform + "/" + dir + ".zip", SHA256: sum, Size: size, Kind: kindZip,
		Trees: []videoengine.Tree{{From: dir, To: "browser"}},
	}
	for i, name := range names {
		a.Members = append(a.Members, videoengine.Member{From: dir + "/" + name, To: "browser/" + name, SHA256: sums[i], Exec: true})
	}
	return a
}

// speechArchive takes the VAD-with-recognition program and ONNX Runtime from the sherpa-onnx archive videoengine also pins.
func speechArchive(flavour, sum string, size int64, lib, program, runtime string) videoengine.Archive {
	dir := "sherpa-onnx-v1.13.8-" + flavour
	return videoengine.Archive{
		URL: sherpaBase + "v1.13.8/" + dir + ".tar.bz2", SHA256: sum, Size: size, Kind: kindTar,
		Members: []videoengine.Member{
			{From: dir + "/bin/sherpa-onnx-vad-with-offline-asr", To: asrPath, SHA256: program, Exec: true},
			{From: dir + "/lib/" + lib, To: "lib/" + lib, SHA256: runtime, Exec: true},
		},
	}
}

// models are the recognition and voice-activity models, the same for every target.
func models() []videoengine.Archive {
	model := func(name, sum string, size int64, to string, files [][2]string) videoengine.Archive {
		a := videoengine.Archive{URL: sherpaBase + "asr-models/" + name + ".tar.bz2", SHA256: sum, Size: size, Kind: kindTar}
		for _, f := range files {
			a.Members = append(a.Members, videoengine.Member{From: name + "/" + f[0], To: to + "/" + f[0], SHA256: f[1]})
		}
		return a
	}
	return []videoengine.Archive{
		model("sherpa-onnx-nemo-transducer-punct-giga-am-v4-ru-en-2026-11-28", "e4221f872c942dd8b552df3c855eb7a7a01ab11893a0aceae7578bef2b5b2b23", 166999918, ruDir,
			[][2]string{
				{"encoder.int8.onnx", "fb46dc31e87e4984dae9a2505dceb2cb9bf7b45dc12992dd09425dc0a773ce9d"},
				{"decoder.onnx", "af4b2b18119edd8886f7f1707e425fdf6d33b04fecee10694946c097b75073d2"},
				{"joiner.onnx", "5dd00da87105cefba92ee239a04d6e1fdb8b22c3e8240223aa435da732828aee"},
				{"tokens.txt", "4af4f59269ff664ea6a55838b12fa0cb5e07bd5e019202b4d38b3fbc9275e923"},
				{"LICENSE", "d02ed0afc408cb4ed5eb34b233096ad8c3db8b6751cd9385276a6725dbf92925"},
			}),
		model("sherpa-onnx-nemo-parakeet-tdt-0.6b-v3-int8", "a2bc508667e1016024d4a335627c1f3d866a0b9e70a2279fed299b18e756e3d1", 488251891, multiDir,
			[][2]string{
				{"encoder.int8.onnx", "269c3819b33395c9a85b68afa6378d76cb52ccb2f38cb9e657285c23e0a1ebe8"},
				{"decoder.int8.onnx", "0222a86147299d4dee90edf95b6d13827edb42ad8b7c9cf0b2582f030937c0b5"},
				{"joiner.int8.onnx", "cbd02f3696e9944970111fb439d9c3fd365a80374565f13f2b9c7007d253fc98"},
				{"tokens.txt", "d58544679ea4bc6ac563d1f545eb7d474bd6cfa467f0a6e2c1dc1c7d37e3c35d"},
				{"README.md", "701a3375e3fe77308d280c673d34146162d2f1602b44f97d99086e3f537a1119"},
			}),
		{
			URL: sherpaBase + "asr-models/silero_vad.onnx", SHA256: "9e2449e1087496d8d4caba907f23e0bd3f78d91fa552479bb9c23ac09cbb1fd6", Size: 643854,
			Kind:    kindFile,
			Members: []videoengine.Member{{To: vadPath, SHA256: "9e2449e1087496d8d4caba907f23e0bd3f78d91fa552479bb9c23ac09cbb1fd6"}},
		},
	}
}
