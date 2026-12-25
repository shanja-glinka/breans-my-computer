package webpage

import "github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/videoengine"

// ChromeVersion is the one pinned release of Chrome for Testing of this computer; a change of it is a new version, installed
// into a new directory beside the old one.
const (
	ChromeVersion = "159.0.8154.112"
	// ChromeBase begins the address of every archive of the release.
	ChromeBase = "https://storage.googleapis.com/chrome-for-testing-public/" + ChromeVersion + "/"
)

// browserPath is the headless browser inside its installed set.
const browserPath = "browser/chrome-headless-shell"

// Archive kinds of a pinned set ("zip" and "tar.bz2" as in videoengine, "file" is one plain download, "app" is a zip with the
// relative links of a macOS application bundle).
const (
	KindApp  = "app"
	KindZip  = "zip"
	KindTar  = "tar.bz2"
	KindFile = "file"
)

// Targets lists the platforms the browser is pinned for.
func Targets() []string {
	return []string{"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64"}
}

// Pins returns the archive of the headless browser for a target, or false for a platform without one.
//
// Licence: chrome-headless-shell is Chrome for Testing from Google (Chromium, BSD-3-Clause and the licences listed in its
// LICENSE.headless_shell). The computer downloads it from Google; Breans does not redistribute it.
func Pins(target string) ([]videoengine.Archive, bool) {
	switch target {
	case "darwin-arm64":
		return []videoengine.Archive{shellArchive("mac-arm64", "8f64b835cbc04ab0a6f6cf014fcf5b1acd97bc386045e96d5e3d8fddc9714a54", 105866992, ".dylib", [5]string{
			"c01383e99875e796823e462bc00809b55b04d0047abd57f0bfecd5364a7b58d1", "adf7a79ac52d8eeb305025303e15daca695576e0d3845ba324e04ab608d6ef8a",
			"954c5e3bf366d3b546638f0aab3a3a5eb93111a5e4823bc70183322f6fa1120c", "4111e85332af2394084aa5a1c878479107081d3214709fe87bb7c97b5fd1feac",
			"7633e065a17604b1f2f4c5d7a1ce78e6399961a07d83d40e162a0405be242be8",
		})}, true
	case "darwin-amd64":
		return []videoengine.Archive{shellArchive("mac-x64", "07deeee4d25bd2e561f7c5c215dd777e0d691f2088956f73d473323a8d3075a8", 112225692, ".dylib", [5]string{
			"d5ae7b966972570078ea0b8d3a0ad49d204453fd1cb72b0b5249692f82856180", "6e9600733cafc99591eca6ee52c87725b1b3d290fb5c4c650aa55b17838ecc0d",
			"05c4d3c5e6a9fac95fad753a59014d64e715f7a59b48cde56dbe860549b3bc2c", "57a68e216334b80d2a6a99ce328681299038006800f9f4b4611c0aebd2a6a8d0",
			"001843f127ae5ffe574720304b7f5b78196249cf86f2bce1d3a3c82259bf3aa1",
		})}, true
	case "linux-amd64":
		return []videoengine.Archive{shellArchive("linux64", "698e182d4e1144476a76e1453057a7cd8b4a5532270ff8813942df620b02a802", 131970436, ".so", [5]string{
			"a8b58fe0879807d121e7e969032a896f890492a4a2ca125918cee67bff6665f9", "c8297f82dd5d33a86f0a2dd780b6d4e9d0b9a65776b4a9cfee73f176d4e8f332",
			"04dcb384c1dd066c61cc37f39842d11109ebf2b320d955cbbe1a77325435f60f", "06a23d4e3abf6cc5c56f9508dfdd4fadb2ea678a03939ae04659ef01548e9c1d",
			"c3860c382c28337175ea13f69fd7a5c94afbe836ea2ad5cfc9ef92d2f3aed7f0",
		})}, true
	case "linux-arm64":
		return []videoengine.Archive{shellArchive("linux-arm64", "c9133d3f2ab193c266b6b5611e65d30813c8168896e15d00440df4030757bd00", 130065932, ".so", [5]string{
			"0a0ae9cdeed19e69c21ff4a5df6c499531f949a2ee4e514fe26ad8071ccfd19b", "1c63c188b540c6aff8cd78b98161fa80a4a6b34ffea1c472472c88a66c980de6",
			"8f05e4dca81d6a0bf3ec2f72dfc41e26767f2fd3322d6c136a9dbb41e0ce2546", "c307dcbde630b98a879e23b871aeebcf7ac8c29dd31f935e95978fccb5e73c30",
			"9663280b4bbd231514ce7b7b0c2d9674112b9d97cd36aabc9fff5d56e4ab6b25",
		})}, true
	default:
		return nil, false
	}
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
		URL: ChromeBase + platform + "/" + dir + ".zip", SHA256: sum, Size: size, Kind: KindZip,
		Trees: []videoengine.Tree{{From: dir, To: "browser"}},
	}
	for i, name := range names {
		a.Members = append(a.Members, videoengine.Member{From: dir + "/" + name, To: "browser/" + name, SHA256: sums[i], Exec: true})
	}
	return a
}
