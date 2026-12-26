# Local file changes

WorkCore prepares a set from the exact version the assistant read. Preparation
records the original bytes, the proposed bytes, the numbered edits, and the
identities of the folder and file in the private desk journal. Nothing in that
journal needs to leave the computer except the public views returned by
`Pending`.

The owner grants write access separately from read access. Both WorkCore and
the host worker should use the current desk grant, the desk folder policy, and
`ownerdesk.CheckDeskFileName` for every operation. Supply the local permission
dialog through `Options.AskWrite` and share the invitation quota through
`ownerdesk.Desk.TakeWriteWindow`. `Options.OnWorking` announces an explicit
order before its dialog opens.

A host worker calls `Recover` before polling. It sends `Pending.Shown`,
`Pending.Held` and `Pending.Results`, then acknowledges accepted sets with
`MarkShown` and accepted outcomes with `MarkResults`. It can retrieve the same
outcome again with the same order ID. `Drop` stops publication and `Sweep` frees
expired snapshots. Order IDs are scoped to a set.

Existing files are exchanged by descriptor on macOS and Linux. A disk without
exchange receives a corrected copy under a free name next to the original.
The journal keeps any foreign versions displaced by a race. Opaque foreign
entries, such as symlinks, are never opened as document data. These conflicts
are retained for manual recovery and count against the journal limit.

Ordinary undo rebuilds from the original bytes and the remaining edits. Undo
in the current table first verifies that the selected cells still contain the
values installed by the assistant. Undo of a created file moves it to a
temporary name, checks that the moved file is the recorded version, then
removes it.
