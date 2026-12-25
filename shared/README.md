# Shared code

This folder is a copy of the code that the Breans server and this program have in common: the protocol between them, the checks of signed updates and the rules of Work. The server repository owns it. A maintenance command there copies exactly the files that the program uses, and a release build stops when the copy differs from the server.

Do not edit the files here: the next update replaces them. To propose a change, open an issue or change the rest of the program.

The Go module keeps the import path of the server module, because the files import each other by it. `go.mod` in the root of this repository points that path here, so the program builds without the server.
