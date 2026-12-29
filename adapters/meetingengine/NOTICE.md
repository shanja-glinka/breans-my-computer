# Sources of the meeting engine

The package is written in Go and plain JavaScript of its own. From the projects below it takes approaches and page
selectors, rewritten; no file is copied as it is. Attendee (Elastic License) was not opened and not used. Vexa's
imitation of a person's hands in Google Meet and any disguise of an automated browser are deliberately not taken.

## Vexa

https://github.com/Vexa-ai/vexa, commit 6b26f7b921756d6db128d42cd70b4b7046381407, Apache License 2.0
(https://www.apache.org/licenses/LICENSE-2.0). Its NOTICE: "Vexa. Copyright 2025-2026 Vexa.ai Inc. and the Vexa
contributors".

- `webrtc-audio-hook.ts`: taking incoming sound by wrapping RTCPeerConnection (`hook.js`).
- <code>join/src/googlemeet</code>, `gmeet-capture`: selectors of Google Meet (`meet.go`).
- <code>join/src/msteams</code>, `teams-capture`: selectors of Microsoft Teams (`teams.go`).
- <code>join/src/zoom</code>, `zoom-capture`: selectors of the Zoom web client and the address that leads to it (`zoom.go`,
  `platform.go`).
- <code>join/src/jitsi</code>: selectors and address options of Jitsi Meet (`jitsi.go`).

## vexa-audio-run

https://github.com/CHex0K/vexa-audio-run, commit f2a114099290557bab89caa4c95b36c1111d1b83, Apache License 2.0.

- <code>join/src/telemost</code>: selectors of Yandex Telemost (`telemost.go`).

## telemost-rec-bot

https://github.com/Seikatsuma/telemost-rec-bot, commit 03f997ce3bf60de9a52ab4556dcb35dbe26c34ff, MIT.

- `inject.js`: wrapping RTCPeerConnection and reading who speaks from Telemost signalling (`hook.js`).
- `telemost.py`: selectors of Telemost (`telemost.go`).

MIT License

Copyright (c) 2026 telemost-rec-bot authors

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

## Downloaded at run time

The browser is downloaded separately. See the browser pins in `webpage` and `signin_pins.go`.
The bundled breans-speech command manages its own engine and model packs.
