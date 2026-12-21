# Файлы движка видео, встроенные в workcore

| Файл | Что это | Лицензия |
|---|---|---|
| `resvg.wasm` | Растеризатор SVG: [resvg](https://github.com/linebender/resvg) 0.45 и его зависимости (usvg, tiny-skia, fontdb, rustybuzz, ttf-parser), собранные в wasm32-wasip1 из `../resvgwasm` (`build.sh`, rustc 1.100.1, Cargo.lock). SHA-256 `b8bf23a430a976110ba17a746b91ee8994577a806adc068dd5f731a6adc2a89e`. | Apache-2.0 OR MIT для resvg. У зависимостей собственные условия. См. перечень `INVENTORY.json` в разделе wasm публичного клиента и соответствующие уведомления. |
| `fonts/DejaVu*.ttf` | DejaVu 2.37: Sans, Serif, Sans Mono — латиница, кириллица, греческий. | Bitstream Vera / Arev, свободная (`fonts/LICENSE-DejaVu.txt`) |
| `fonts/texgyreschola-*.otf` | TeX Gyre Schola 2.x (GUST e-foundry): гарнитура типа Century Schoolbook для заголовков «учебного фильма». Кириллицы нет: кириллица в ней берётся из DejaVu Serif. | GUST Font License / LPPL 1.3c (`fonts/LICENSE-TeXGyre.txt`) |

Внешние программы движка (ffmpeg, ffprobe, sherpa-onnx, голоса Piper) в workcore **не** встроены и Breans их не распространяет: компьютер скачивает их у авторов по закреплённым адресам и SHA-256 (`../pins.go`).
