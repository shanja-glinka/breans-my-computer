# Files of the video engine embedded in workcore

| File | What it is | License |
|---|---|---|
| `resvg.wasm` | SVG rasterizer: [resvg](https://github.com/linebender/resvg) 0.45 and its dependencies (usvg, tiny-skia, fontdb, rustybuzz, ttf-parser), built for wasm32-wasip1 from `../resvgwasm` (`build.sh`, rustc 1.100.1, Cargo.lock). SHA-256 `b8bf23a430a976110ba17a746b91ee8994577a806adc068dd5f731a6adc2a89e`. | Apache-2.0 OR MIT for resvg. The dependencies have their own terms. See `INVENTORY.json` in the wasm section of the public client and the matching notices. |
| `fonts/DejaVu*.ttf` | DejaVu 2.37: Sans, Serif, Sans Mono. Latin, Cyrillic, Greek. | Bitstream Vera / Arev, free (`fonts/LICENSE-DejaVu.txt`) |
| `fonts/texgyreschola-*.otf` | TeX Gyre Schola 2.x (GUST e-foundry): a Century Schoolbook style typeface for the titles of an educational film. It has no Cyrillic; those letters come from DejaVu Serif. | GUST Font License / LPPL 1.3c (`fonts/LICENSE-TeXGyre.txt`) |

The external programs of the engine (ffmpeg, ffprobe, sherpa-onnx, Piper voices) are **not** embedded in workcore and Breans does not distribute them: the computer downloads them from their authors at pinned addresses and SHA-256 digests (`../pins.go`).
