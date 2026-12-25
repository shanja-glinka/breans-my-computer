package hostworker

import "os"

func readFileForTest(path string) ([]byte, error) { return os.ReadFile(path) }

func writeFileForTest(path string, raw []byte) error { return os.WriteFile(path, raw, 0o600) }
