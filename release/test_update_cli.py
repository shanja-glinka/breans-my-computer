"""Manual provider refresh uses the version selected by the signed updater."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

import isolation_guard  # noqa: F401


class UpdateCLITest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for version in ('before', 'after'):
            folder = self.root / version
            folder.mkdir()
            worker = folder / 'hostworker'
            worker.write_text("""#!/bin/sh
set -eu
[ "$1" = -action ]
case "$2" in
  update)
    if [ "$ANSWER" = installed ]; then
      rm "$BREANS_HOME/current"
      ln -s after "$BREANS_HOME/current"
    fi
    case "$ANSWER" in
      installed) echo "installed after" ;;
      stale) echo "current " ;;
      mismatch) echo "current after" ;;
      *) echo "$ANSWER before" ;;
    esac
    ;;
  cli-copy)
    [ "$3" = -executor ] && [ "$5" = -home ] && [ "$6" = "$BREANS_HOME" ]
    echo "$(basename "$(dirname "$0")") $4" >> "$BREANS_HOME/calls"
    [ "$4" != "$FAIL" ] || exit 1
    echo "$BREANS_HOME/version"
    ;;
  *) exit 2 ;;
esac
""")
            worker.chmod(0o700)
        (self.root / 'current').symlink_to('before')
        exe = self.root / 'version'
        exe.write_text('#!/bin/sh\n[ "$1" = --version ] && echo verified\n')
        exe.chmod(0o700)
        self.calls = self.root / 'calls'

    def invoke(self, *args, answer='current', fail=''):
        return subprocess.run(['sh', str(Path(__file__).with_name('breans.sh')), 'update', *args],
                              env=dict(os.environ, BREANS_HOME=str(self.root), ANSWER=answer, FAIL=fail),
                              capture_output=True, text=True, timeout=5)

    def test_selects_both_copies_from_the_activated_release(self):
        out = self.invoke('--cli', answer='installed')
        self.assertEqual(out.returncode, 0, out.stderr)
        self.assertEqual(self.calls.read_text().splitlines(), ['after codex', 'after claude'])
        self.assertEqual(out.stdout.count('verified'), 2)

    def test_does_not_run_on_disabled_deferred_or_normal_update(self):
        self.assertEqual(self.invoke().returncode, 0)
        self.assertNotEqual(self.invoke('--bad-option').returncode, 0)
        for kind in ('disabled:', 'deferred', 'requested', 'stale', 'mismatch'):
            self.assertNotEqual(self.invoke('--cli', answer=kind).returncode, 0)
        self.assertFalse(self.calls.exists())

    def test_reports_partial_failure_and_still_attempts_second_copy(self):
        out = self.invoke('--cli', answer='waiting', fail='codex')
        self.assertNotEqual(out.returncode, 0)
        self.assertEqual(self.calls.read_text().splitlines(), ['before codex', 'before claude'])
        self.assertEqual(out.stdout.count('verified'), 1)
