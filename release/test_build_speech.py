"""Keep source builds and the signed distribution on the same speech module."""

import importlib.util
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("source_build", ROOT / "build.py")
build = importlib.util.module_from_spec(spec)
spec.loader.exec_module(build)


class SpeechBuildTest(unittest.TestCase):
    def test_build_uses_the_module_version_for_every_speech_binary(self):
        with tempfile.TemporaryDirectory() as work, \
                patch.object(build, "go_version", return_value="go1"), \
                patch.object(build, "source_commit", return_value=(None, None)), \
                patch.object(build.subprocess, "check_output", return_value="v1.2.3\n") as listing, \
                patch.object(build.subprocess, "run") as run:
            build.build(Path(work) / "build", build.TARGETS, True)
        self.assertEqual(listing.call_args.args[0][-1], "github.com/shanja-glinka/breans-speech")
        commands = [call.args[0] for call in run.call_args_list if call.args[0][0] == "go"]
        self.assertEqual(len(commands), 16)
        speech = [cmd for cmd in commands if cmd[-1] == "github.com/shanja-glinka/breans-speech/cmd/breans-speech"]
        self.assertCountEqual([Path(cmd[-2]).name for cmd in speech],
                              ["speech-" + target.replace("/", "-") for target in build.TARGETS])
        for cmd in speech:
            self.assertIn("-w -X main.version=v1.2.3", cmd)

    def test_missing_module_version_stops_the_build(self):
        with patch.object(build.subprocess, "check_output", return_value="\n"):
            with self.assertRaises(ValueError):
                build.speech_version(True)
