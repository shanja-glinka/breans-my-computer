#!/usr/bin/env bash
# Rebuilds assets/resvg.wasm, the SVG rasterizer of the video engine (resvg compiled to wasm32-wasip1 with SIMD).
# The result is committed; this script exists so anyone can rebuild it and compare the SHA-256 printed at the end with the
# one in ../assets/NOTICE.md. Built with rustc 1.100.1; Cargo.lock pins every crate.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
cd "$here"
rustup target add wasm32-wasip1 >/dev/null
RUSTFLAGS="-C target-feature=+simd128" cargo build --locked --release --target wasm32-wasip1
cp target/wasm32-wasip1/release/breans_resvg.wasm ../assets/resvg.wasm
shasum -a 256 ../assets/resvg.wasm
