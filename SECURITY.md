# Security reports

Use [private vulnerability reporting](https://github.com/shanja-glinka/breans-my-computer/security/advisories/new). Include the OS, architecture, release serial, and expected and observed behavior. Keep connection codes, keys, session files and private messages out of the report.

If you notice unexpected access, stop the program with `"$HOME/.local/share/breans-my-computer/bin/breans" autostart off` (standard installation) or with the path the installer printed, revoke the computer in Breans and check the access of external services. If signature verification fails, keep the label and serial and do not run the installer.

## Computer variables

Use `breans variables set NAME` to enter a value locally. The program reads it from standard input. Never put a value in command arguments, a name, a description or an address. The latter three are public to your own agents. The server keeps registry metadata. Account exports contain variable names only.

An approved device encrypts each value to a separate P-256 key and signs additions, replacements and removals over a single-use challenge. The computer checks the signature and revision. Removing a device prevents future writes from it. The private key uses the same local protection as activation credentials. There is no separate human check of the encryption key. An actively compromised server could substitute the key or the web page. Use local entry if you cannot trust the page.

Disconnecting or revoking a computer waits for an outstanding registry change to finish or be cancelled. The server keeps a request identifier until the outcome is known. If the connection drops before acknowledgement, reconnect a registry-capable version of the program to settle the pending change. A command using variables stops when its access expires or is withdrawn. A renewal cannot extend a running command.

The host passes the requested values through a pipe to the isolated supervisor. It puts them in the selected command's environment. Child processes can inherit them. A shell can also expand a value into a child's arguments, which may be visible to local process monitors. Use a client that reads credentials directly from the environment. Keep values out of command lines, debug output and files.

With no destinations the command has no network access. Named destinations require HTTPS through the proxy on port 443. Multiple variables restrict access to their common destinations. Choosing `*` explicitly allows any destination, including private networks. The program refuses to start the command if isolation fails. It filters values and common encodings from output before truncation. A failed command returns its exit code, its filtered output and the reason.

The command can use system tools, Homebrew and version managers such as nvm, including through a shell. It writes to a private folder. The supervisor stops background processes when the command ends and the host removes the folder. A timeout withholds all output because even complete lines can contain part of a credential.

Closing access or removing an approved device cancels running commands. During a command the host also checks for revocation from the terminal every 250 milliseconds. If shutdown cannot be confirmed, further runs in that session stay blocked. Check the effect of the command before retrying. Restarting the program alone does not clear a pending shutdown. Recovery requires a confirmed change of the operating system's boot identifier. If the identifier is unavailable, the block remains in place.

On macOS a live test with an agent confirmed a run by button and received HTTP 200 without showing the key. With named destinations, Go programs that rely on macOS system trust fail certificate verification. The system trust service could make connections outside the gateway, so it stays blocked. Use a client that loads the supplied CA bundle directly. The built-in Wordstat client loads it into a separate certificate pool. The live test did not verify a paid Wordstat request.

On Linux the guard uses bubblewrap with the supervisor as PID 1 in a private PID namespace. The Linux path has been reviewed in code but has not been tested live for this release.

A command can deliberately transmit a value to an allowed recipient or encode it in a way the filter cannot detect. A computer agent with full access runs as the same operating system user and could obtain a secret through that user's privileges. Use narrowly scoped credentials and revoke them at the issuing service if exposure is suspected. Removing a variable or disconnecting the computer cannot revoke a credential already used elsewhere.

For a named destination the gateway checks the outer CONNECT authority, the public IP address and the TLS ClientHello server name. It rejects a nested plaintext CONNECT and a mismatched TLS name. It does not replace certificates or inspect requests inside TLS. A shared CDN endpoint may serve another hostname when the encrypted Host or :authority differs from the approved name. Only allow endpoints you trust with the value.
