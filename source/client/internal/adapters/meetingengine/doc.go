// Package meetingengine takes part in an online meeting from the owner's computer for the meeting skill of the library
// (IMPL-117): it opens the meeting in a pinned headless browser driven over a DevTools pipe (no TCP port), joins as a
// visible participant with the microphone and camera off, takes the incoming sound of the page, and turns it into text on
// the computer with sherpa-onnx. Neither the sound nor the text leaves the computer.
//
// [Ensure] installs the pinned browser, speech programs and models beside the program; [Run] attends one meeting and reports
// to a [Sink]; [TranscribeFile] turns a finished recording into the same segments. A meeting that asks for an account is
// entered with a profile the owner signed in by hand: [EnsureSignIn] installs the full browser, [SignIn] shows its window.
// [Toolset.Check] says whether this computer can run the programs. Everything a page says (speech, names,
// chat) is untrusted data: it is bounded and cleaned here, and it never becomes an instruction.
//
// Parts of the page scripts and the platform selectors are adapted from open projects; see NOTICE.md.
package meetingengine
