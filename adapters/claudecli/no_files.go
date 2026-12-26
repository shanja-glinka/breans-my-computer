package claudecli

// noFiles is the deny rule of a turn that may not read files. Leaving the file tools out is not enough: before the model is asked,
// Claude Code attaches the file or folder that the text of the input names after an "@" (@/etc/hosts, @../notes, @"a b.txt"), whatever
// --tools and --permission-mode say, and only a deny rule stops it. The text of a turn is not the owner's alone: a group, a forwarded
// message or a letter could name a file of this computer and read it in the answer. Checked on 2.1.355 (no_files_cli_test.go).
func noFiles() []string { return []string{"Read"} }

// noFilesSettings is the --settings value of a turn without file tools and without a settings file of its own.
const noFilesSettings = `{"permissions":{"deny":["Read"]}}`
