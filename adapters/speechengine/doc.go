// Package speechengine turns speech into text on the computer it runs on, with sherpa-onnx: GigaAM for Russian and English, Parakeet
// for the other languages, silero for the pauses. It is the one owner of the pinned speech programs and models, of their
// installation and of a recognition run; the meetings (package meetingengine), recordings and dictation (D-225) use it. One
// recognition runs on the computer at a time, whoever asks. Nothing of the sound or of the text leaves the computer or is logged
// here.
package speechengine
