"""The installer's actual file-selection loop carries signed CLI and tools metadata."""
import pathlib
import subprocess
import tempfile
import unittest

import isolation_guard  # noqa: F401  (points HOME and the program at a temporary directory before any test)


class CLISelectionTest(unittest.TestCase):
    def test_selection_keeps_legacy_platform_files_and_signed_metadata(self):
        source = pathlib.Path(__file__).with_name("install.sh").read_text()
        loop = source.split("hostworker= ; hostpair= ; wanted=", 1)[1].split('[ -n "$hostworker" ]', 1)[0]
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            names = ["hostworker-darwin-arm64-0123456789abcdef", "hostpair-darwin-arm64-0123456789abcdef",
                     "breans.sh", "shim.sh", "cli-0123456789abcdef", "cli-short",
                     "cli-gggggggggggggggg", "hostworker-linux-arm64-0123456789abcdef", "release.json",
                     "tools-0123456789abcdef", "speech-darwin-arm64-0123456789abcdef",
                     "speech-linux-arm64-0123456789abcdef", "tools-short", "tools-gggggggggggggggg"]
            (root / "files.txt").write_text("".join(f"{name} digest\n" for name in names))
            result = subprocess.run(["/bin/sh", "-c", 'work=$1; os=darwin; arch=arm64; wanted=;' + loop + '\nprintf "%s\\n" "$wanted"', "selection", tmp],
                                    check=True, capture_output=True, text=True)
            selected = {entry.split(":")[0] for entry in result.stdout.split()}
            self.assertEqual(selected, set(names[:5]) | {"tools-0123456789abcdef", "speech-darwin-arm64-0123456789abcdef"})

    def test_cleanup_recognizes_only_the_installed_command_and_its_staging_name(self):
        source = pathlib.Path(__file__).with_name("breans.sh").read_text()
        predicate = source[source.index("release_payload_name() {"):source.index("check_versions() {")]
        partial = ".breans-speech.part-" + "0" * 24
        names = ["breans-speech", partial, partial[:-1], partial + "0", "speech", "breans-speech.old", "breans-speech/data"]
        script = predicate + 'for name do if release_payload_name "$name"; then echo "$name"; fi; done'
        result = subprocess.run(["/bin/sh", "-c", script, "cleanup", *names], check=True, capture_output=True, text=True)
        self.assertEqual(result.stdout.splitlines(), names[:2])


if __name__ == "__main__":
    unittest.main()
