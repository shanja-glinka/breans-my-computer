# Third-party notices of the SVG rasterizer

The program embeds `resvg.wasm`. The Rust wrapper and its locked build inputs
are in [`adapters/videoengine/resvgwasm`](../adapters/videoengine/resvgwasm).
`INVENTORY.json` records SHA-256 digests of these files, every registry package
in the lockfile and each copied notice.

The committed file was built with Rust 1.100.1, the `wasm32-wasip1` target and
SIMD. To rebuild it for comparison, install that toolchain and run:

```sh
rustup target add --toolchain 1.100.1 wasm32-wasip1
cd adapters/videoengine/resvgwasm
RUSTFLAGS="-C target-feature=+simd128" cargo +1.100.1 build --locked --release --target wasm32-wasip1
shasum -a 256 target/wasm32-wasip1/release/breans_resvg.wasm ../assets/resvg.wasm
```

Each package's Cargo license declaration is recorded verbatim. License,
copyright and attribution files from its crates.io release archive are
copied verbatim after checking the archive against the lockfile checksum.
The zune-core and zune-jpeg source archives identify ecosystem revisions
whose workspace notices are copied separately. The SPDX reference texts
accompany the upstream attribution, which includes the original copyright
notice. License declarations and notices can also cover files in the
crate's source distribution that the WASM build does not use, such as tests.

This inventory covers the Cargo lockfile and the build inputs. Rust toolchain
and target runtime components have their own provenance and notices outside
the Cargo lockfile.
