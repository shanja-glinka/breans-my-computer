"""Keeps the tests of this directory out of the owner's real home (IMPL-084).

Importing this module before any test runs:

1. records the real home directory, from os.path.expanduser and from the account database, before anything is patched;
2. points HOME, the XDG directories and BREANS_HOME at a fresh temporary directory, drops the variables that name
   the owner's provider folders and the work core folder, and puts refusing stand-ins for launchctl and systemctl first
   on PATH (a test that needs them puts its own stand-ins in front);
3. refuses, in this process, every file write, creation, rename, link or removal under the real home: such a call stops
   the whole run with exit status 3 before it reaches the disk.

Shell scripts take their paths from HOME and BREANS_HOME, so point 2 keeps them out. Paths that a test passes to
a program it starts are not seen by point 3.
"""

import atexit
import builtins
import io
import os
import pwd
import shutil
import sys
import tempfile


def _real_homes():
    """Returns the real home directories of the account, resolved before anything is patched."""
    homes = {os.path.realpath(os.path.expanduser("~"))}
    try:
        homes.add(os.path.realpath(pwd.getpwuid(os.getuid()).pw_dir))
    except KeyError:
        pass
    return frozenset(homes)


REAL_HOMES = _real_homes()
_WRITE_MODES = frozenset("wax+")
_WRITE_FLAGS = os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC | os.O_APPEND


def under_real_home(path):
    """Reports whether a path resolves to the real home directory or to a path below it."""
    real = os.path.realpath(os.path.abspath(os.fsdecode(path)))
    return any(real == home or real.startswith(home + os.sep) for home in REAL_HOMES)


def _abort(path, action):
    """Stops the run at once, because a test is about to act under the real home."""
    shutil.rmtree(ROOT, ignore_errors=True)
    sys.stderr.write(f"isolation: a test would {action} {os.fsdecode(path)}, which is under the real home. The run stops.\n")
    sys.stderr.flush()
    os._exit(3)


def _check(path, action):
    """Stops the run when path resolves under the real home; a file descriptor is not a path and passes."""
    if isinstance(path, int):
        return
    if under_real_home(path):
        _abort(path, action)


ROOT = tempfile.mkdtemp(prefix="breans-personal-tests-")
if under_real_home(ROOT):
    shutil.rmtree(ROOT, ignore_errors=True)
    sys.stderr.write("isolation: the temporary directory lies under the real home; set TMPDIR elsewhere and run again.\n")
    sys.stderr.flush()
    os._exit(3)
atexit.register(shutil.rmtree, ROOT, True)

HOME = os.path.join(ROOT, "home")
PROGRAM = os.path.join(ROOT, "program")
STUBS = os.path.join(ROOT, "stubs")
for _path in (HOME, PROGRAM, STUBS):
    os.makedirs(_path)

_REFUSING = (
    "#!/bin/sh\n"
    'echo "{name}: the personal tests do not run the real service manager; a test that needs it puts a stand-in first" >&2\n'
    "exit 97\n"
)
for _name in ("launchctl", "systemctl"):
    _stub = os.path.join(STUBS, _name)
    with open(_stub, "w") as _f:
        _f.write(_REFUSING.format(name=_name))
    os.chmod(_stub, 0o755)

for _name in ("CODEX_HOME", "CLAUDE_CONFIG_DIR", "HOST_CLAUDE_BIN", "WORKCORE_DATA_DIR"):
    os.environ.pop(_name, None)
os.environ.update({
    "HOME": HOME,
    "XDG_DATA_HOME": os.path.join(ROOT, "xdg", "data"),
    "XDG_CONFIG_HOME": os.path.join(ROOT, "xdg", "config"),
    "XDG_STATE_HOME": os.path.join(ROOT, "xdg", "state"),
    "XDG_CACHE_HOME": os.path.join(ROOT, "xdg", "cache"),
    "BREANS_HOME": PROGRAM,
    "PATH": STUBS + os.pathsep + os.environ.get("PATH", ""),
})

_real_io_open = io.open


def _open(file, mode="r", *args, **kwargs):
    if isinstance(mode, str) and _WRITE_MODES & set(mode):
        _check(file, "open for writing")
    return _real_io_open(file, mode, *args, **kwargs)


io.open = _open
builtins.open = _open

_real_os_open = os.open


def _os_open(path, flags, *args, **kwargs):
    if kwargs.get("dir_fd") is None and flags & _WRITE_FLAGS:
        _check(path, "open for writing")
    return _real_os_open(path, flags, *args, **kwargs)


os.open = _os_open


def _guard(name, positions, action):
    """Wraps os.<name> so that the path arguments at positions are checked first; calls relative to dir_fd are left to their top-level call."""
    real = getattr(os, name)

    def guarded(*args, **kwargs):
        if kwargs.get("dir_fd") is None:
            for i in positions:
                if i < len(args):
                    _check(args[i], action)
        return real(*args, **kwargs)

    guarded.__name__ = name
    setattr(os, name, guarded)


for _name in ("mkdir", "makedirs", "remove", "unlink", "rmdir", "chmod", "truncate"):
    _guard(_name, (0,), "change")
_guard("rename", (0, 1), "move")
_guard("replace", (0, 1), "move")
_guard("link", (1,), "link")
_guard("symlink", (1,), "link")

_real_rmtree = shutil.rmtree


def _rmtree(path, *args, **kwargs):
    _check(path, "remove")
    return _real_rmtree(path, *args, **kwargs)


shutil.rmtree = _rmtree
