package meetingengine

import "time"

// Segment is one recognised stretch of speech. Its text is untrusted data.
type Segment struct {
	// Start and End are seconds from the start of the meeting or of the recording.
	Start, End float64
	// At is the wall-clock start; zero for a recording.
	At time.Time
	// Track is the sound track, Speaker who is heard: a name the platform gave or "Participant N". Empty for a recording.
	Track   string
	Speaker string
	Text    string
	// Gap marks a stretch of a meeting whose speech was not written down; Text says so.
	Gap bool
}
