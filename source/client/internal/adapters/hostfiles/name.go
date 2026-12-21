package hostfiles

import "github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"

// SafeName derives the file name of a materialized copy from the original name: no separators, no leading dot, a bounded
// length, the extension kept. Letters and digits of any script, '-', '_' and '.' stay; everything else becomes '_'. A name
// that leaves nothing becomes "file". The rule is work.SafeFileName, which the data layer of a turn also uses to name the path of
// the copy, so the path it names is the path the copy is made at.
func SafeName(original string) string { return work.SafeFileName(original) }
