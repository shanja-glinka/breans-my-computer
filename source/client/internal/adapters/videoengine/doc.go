// Package videoengine makes films on the owner's computer for the video skills of the library (D-196): scenes written in
// JavaScript run in a QuickJS sandbox and return SVG frames, an embedded resvg compiled to WebAssembly draws them, and ffmpeg
// encodes, cuts, joins, fits and mixes. ffmpeg, ffprobe and the narrator voices (sherpa-onnx with Piper models) are not
// shipped: [Ensure] downloads each pinned archive from its authors over HTTPS, checks its size and SHA-256, and installs the
// pinned files of it beside the program; every executable is checked by its SHA-256 again before each run.
package videoengine
