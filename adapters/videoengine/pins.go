package videoengine

// ToolsetVersion names one pinned set of the programs and voices of the video engine. A change of any pin is a new version,
// installed into a new directory beside the old one, so a running command never sees a half-replaced set.
const ToolsetVersion = "2026.12.1"

// Pin is one archive of the toolset: where it is downloaded from, its SHA-256 and its exact size. The archive is refused when
// either differs.
type Pin struct {
	URL    string
	SHA256 string
	Size   int64
}

// Member is one file the installation takes out of an archive: its path in the archive, its path in the toolset directory and
// its SHA-256. An executable or a library is checked again before every run.
type Member struct {
	From   string
	To     string
	SHA256 string
	Exec   bool
}

// Archive is one pinned download with the files taken from it. Kind is "zip" or "tar.bz2". Tree names directories of data copied
// whole (their content is covered by the digest of the archive); a tree is the phoneme data of a voice.
type Archive struct {
	Pin
	Kind    string
	Members []Member
	Trees   []Tree
}

// Tree is a directory of an archive copied whole into the toolset.
type Tree struct {
	From string
	To   string
}

// Voice is one narrator voice of the toolset: a Piper model run by sherpa-onnx.
type Voice struct {
	ID       string
	Language string
	Title    string
	Model    string
	Tokens   string
	Data     string
}

// Targets lists the platforms the toolset is pinned for: the platforms of the host program (IMPL-074: no Windows host yet).
func Targets() []string {
	return []string{"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64"}
}

// Voices lists the narrator voices every toolset carries.
func Voices() []Voice {
	return []Voice{
		{ID: "en-ryan", Language: "en", Title: "English, US, male (Piper ryan, medium)", Model: "voices/en-ryan/model.onnx", Tokens: "voices/en-ryan/tokens.txt", Data: "voices/en-ryan/espeak-ng-data"},          //nolint:gosec // Tokens is the file of phoneme tokens of the voice, not a credential
		{ID: "ru-dmitri", Language: "ru", Title: "Русский, мужской (Piper dmitri, medium)", Model: "voices/ru-dmitri/model.onnx", Tokens: "voices/ru-dmitri/tokens.txt", Data: "voices/ru-dmitri/espeak-ng-data"}, //nolint:gosec // Tokens is the file of phoneme tokens of the voice, not a credential
	}
}

const (
	riedl  = "https://ffmpeg.martin-riedl.de/download/"
	sherpa = "https://github.com/k2-fsa/sherpa-onnx/releases/download/"
)

// Pins returns the archives of the toolset for a target ("darwin-arm64" ...), or false for a platform without them.
//
// FFmpeg 9.1 is the static GPL build of Martin Riedl (macOS: signed with his Developer ID); the computer downloads it from its
// author, Breans does not redistribute it. Speech is sherpa-onnx 1.13.8 (Apache-2.0; the last line with the built-in eSpeak NG
// phonemizer Piper voices need) and two Piper voices (MIT models; eSpeak NG data GPL-3).
func Pins(target string) ([]Archive, bool) {
	var out []Archive
	switch target {
	case "darwin-arm64":
		out = append(out,
			ffmpegZip(riedl+"macos/arm64/1795207104_9.1/ffmpeg.zip", "1f66e9a690a7f1c9e60b012379f8869c11818d1797f45b21dbb2f2564ba61ae1", 28623086, "ffmpeg", "bc18dd239c4e699e080f0d92d3707004a160da54e12f8d4946e4145080143d40"),
			ffmpegZip(riedl+"macos/arm64/1795207104_9.1/ffprobe.zip", "6ef2df5f575042923a28537ab37adf936f28bf3e7b85de23a1447ed447ec1dbd", 28541295, "ffprobe", "9f0f5582b5d59c26279309b71fa8d7e2cec23910a2dfb0212e6724f2e18a521d"),
			speech("osx-arm64-shared", "b10e5c7e2c30ea03de9c442655d14860d9edc475c6251d58a8f5f06e913a1d56", 20314448, "libonnxruntime.dylib",
				"947a31ca98559ec8e97d35543f43324110514bfe4940d64567b2b54fde6de74c", "3567d114f7299d559993e536d605a6f46d7bc9d2542004accc80ee9bf5457f0b"))
	case "darwin-amd64":
		out = append(out,
			ffmpegZip(riedl+"macos/amd64/1795212433_9.1/ffmpeg.zip", "35b3d82cccc2c1d644d49d15f5e57eb913a08ef68f798042c90eecec62c51f1e", 34064287, "ffmpeg", "1d6e304464619a50c36dfc9a6a2f08bc124cef7f7901fa66158b9d5df1da9be2"),
			ffmpegZip(riedl+"macos/amd64/1795212433_9.1/ffprobe.zip", "41ca7b7cba7992e33f1da3f1bf54db8ec103a4d387b1bfac3162062e8b1074ad", 33959464, "ffprobe", "08628babfba2b69c83f5071586d75207feb698594304e4bee0c5c134a258f1d1"),
			speech("osx-x64-shared", "54aad64acee9d2d596535a6080d6f22602a720af5460e1d50461b1e1b06bee40", 22846038, "libonnxruntime.dylib",
				"4051803ec560a11953c2ecb5c0388ecd3f9655a029ad16742430c6bebcb93b83", "2bf27180c09e6fd3f407c9ab25205ebf1ff95f2d53bfa35e35409b5849e0ac70"))
	case "linux-amd64":
		out = append(out,
			ffmpegZip(riedl+"linux/amd64/1795205506_9.1/ffmpeg.zip", "707d4fa675932cc310e39e1506ac9224049786119689e345fed1c453a8a0896e", 33573944, "ffmpeg", "25b41f7a182aa9d84e25533f9f70ce659e2ce04d3141e047950af2a7e4b0abdb"),
			ffmpegZip(riedl+"linux/amd64/1795205506_9.1/ffprobe.zip", "5e4c53c9c86d6371027efa83d62c2cea00e02ded0234d8cc952d06c9259e4b33", 33467313, "ffprobe", "fb678926ed8cc43d59814d481c0b64cc69cb0a4c13225741ce99494ebbedf55e"),
			speech("linux-x64-shared", "c0bdb7907d3a74bba1d55d22bf4d9fa75586cf1530614ebe88a27b9118e015c4", 28156791, "libonnxruntime.so",
				"dde4fbd93181de356d9dc32cd734407be0da64c10ad5883a5a1a1328e9fbc879", "4b3607aebd1784b26b6f9b20e4bd974c7ab8287043e4d095cb7d2cb40b5e566e"))
	case "linux-arm64":
		out = append(out,
			ffmpegZip(riedl+"linux/arm64/1795204341_9.1/ffmpeg.zip", "e42242dd20b01cf9fe6cff1902b6e5e72be07c2b551d95abc8f332cdb0ff7d86", 29002466, "ffmpeg", "4bb126041ff5609dd3486fc2cf1d7f1f02b0b09918d44fc36a90a3a49ed4aa01"),
			ffmpegZip(riedl+"linux/arm64/1795204341_9.1/ffprobe.zip", "a1561aa2136bce9f51dac9b13be4480466a3031f82907d551619dcdc3b867ccc", 28892361, "ffprobe", "fe0fc3c62078f2242b9cf14bd761c75fc9d4e3e3dbbd2af825f0793bb691dacd"),
			speech("linux-aarch64-shared-cpu", "4e3734f82bc1379fd91f219f5869c7e9d03b7a4f7561907d8abca4849c51a789", 28091778, "libonnxruntime.so",
				"f7d47b865e321dfc0d0b34159d7ab7ca8eccd58293b5aa07fa9c4a5719267736", "cfc800d4438f15e8d9017521326776ca7117d8783cb847ccccc2fc61ac4d540f"))
	default:
		return nil, false
	}
	out = append(out,
		voice("vits-piper-en_US-ryan-medium", "en_US-ryan-medium", "en-ryan", "c546af78b6395b4e7c4ce1ed899438b64426a362f5d4ec5fecd090ded9ad7505", 67213100,
			"7194c57359c49aaa1abb9c66d6d30d376475859f4ffdfd9c0415be8e032565f9", "87c8ef66eae5473ed0cc0366b3964c736ca6c5f676c979522ea31234e47430b9"),
		voice("vits-piper-ru_RU-dmitri-medium", "ru_RU-dmitri-medium", "ru-dmitri", "c86d0803737de13d441923ff3b3f309482fab8d7af3ec85949942809eb9a3660", 67188551,
			"f98e751ed00b34b3e1b09ff8c3a7cfbd620fc24777e500e1605e10e7bbb86ea2", "2619c1a9de1bcf928162f40c583caf39368cfd6b2340c7bcad51dc634411ec36"))
	return out, true
}

func ffmpegZip(url, sum string, size int64, name, member string) Archive {
	return Archive{URL: url, SHA256: sum, Size: size, Kind: "zip", Members: []Member{{From: name, To: "bin/" + name, SHA256: member, Exec: true}}}
}

func speech(flavour, sum string, size int64, lib, tts, runtime string) Archive {
	dir := "sherpa-onnx-v1.13.8-" + flavour
	return Archive{
		URL: sherpa + "v1.13.8/" + dir + ".tar.bz2", SHA256: sum, Size: size,
		Kind: "tar.bz2",
		Members: []Member{
			{From: dir + "/bin/sherpa-onnx-offline-tts", To: "bin/sherpa-onnx-offline-tts", SHA256: tts, Exec: true},
			{From: dir + "/lib/" + lib, To: "lib/" + lib, SHA256: runtime, Exec: true},
		},
	}
}

func voice(dir, model, id, sum string, size int64, modelSum, tokensSum string) Archive {
	return Archive{
		URL: sherpa + "tts-models/" + dir + ".tar.bz2", SHA256: sum, Size: size,
		Kind: "tar.bz2",
		Members: []Member{
			{From: dir + "/" + model + ".onnx", To: "voices/" + id + "/model.onnx", SHA256: modelSum},
			{From: dir + "/tokens.txt", To: "voices/" + id + "/tokens.txt", SHA256: tokensSum},
		},
		Trees: []Tree{{From: dir + "/espeak-ng-data", To: "voices/" + id + "/espeak-ng-data"}},
	}
}
