# Shared command runners

Both the personal helper and a role in private Work use the same Wordstat runner.
The caller must validate the command and the owner's permission before resolving
the registry entries. The runner checks private reads and reserves the local
quota before launching the isolated client. It never mounts the project or
helper directory. A missing read history or a blocked registry address stops
the call before any phrase can leave the computer.
