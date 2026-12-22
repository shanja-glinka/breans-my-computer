// Package meetings keeps the meetings and the recordings the owner's computer transcribes (IMPL-117): the jobs and their state
// on disk, who may see them, the one supervisor of the work core and the process that runs one job. It knows no browser and no
// speech recognition: those are the [Engine] port, implemented outside this package.
//
// A job belongs to one scope, the Work or the personal conversation whose tool call created it, and a meeting job rests on a
// link the owner wrote there. Everything said, written or named at a meeting is data of its participants: the package bounds
// and cleans it and never acts on it.
package meetings
