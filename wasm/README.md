# SVG rasterizer source and third-party notices

The client embeds `resvg.wasm`. The Rust wrapper and its locked build inputs
are in `resvgwasm/`. `INVENTORY.json` records SHA-256 digests of the exported
source files, every registry package in the lockfile and each copied notice.

The original build used Rust 1.100.1, the `wasm32-wasip1` target and SIMD.
To rebuild, install that toolchain and add the target, then run:

```sh
rustup target add --toolchain 1.100.1 wasm32-wasip1
cd resvgwasm
RUSTFLAGS="-C target-feature=+simd128" cargo +1.100.1 build --locked --release --target wasm32-wasip1
shasum -a 256 target/wasm32-wasip1/release/breans_resvg.wasm
```

The original `resvgwasm/build.sh` expects a sibling `assets` directory in
the source layout. The commands above leave the rebuilt file in Cargo's
output directory so it can be compared with the embedded asset.

Each package's Cargo license declaration is recorded verbatim. License,
copyright and attribution files from its crates.io release archive are
copied verbatim after checking the archive against the lockfile checksum.
The zune-core and zune-jpeg source archives identify ecosystem revisions
whose workspace notices are copied separately. The SPDX reference texts
accompany the upstream attribution, which includes the original copyright
notice. License declarations and notices can also cover files in the
crate's source distribution that the WASM build does not use, such as tests.

This inventory covers the Cargo lockfile and the exported rebuild inputs.
Rust toolchain and target runtime components have their own provenance and
notices outside the Cargo lockfile.
