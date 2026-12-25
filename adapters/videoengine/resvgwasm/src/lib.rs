//! breans-resvg: the SVG rasterizer of the Breans video engine, resvg compiled to wasm32-wasip1.
//!
//! The host (Go, wazero) loads fonts with rv_font, names the generic families with rv_generic, then calls rv_render
//! once per frame. The module reads no file, no clock and no network: an SVG names images only as data: URLs.
//! Every call returns 0 on success; otherwise the text of the error is in the output buffer (rv_out_ptr, rv_out_len).

use resvg::{tiny_skia, usvg};
use std::cell::RefCell;
use std::sync::Arc;

thread_local! {
    static DB: RefCell<usvg::fontdb::Database> = RefCell::new(usvg::fontdb::Database::new());
    static SHARED: RefCell<Option<Arc<usvg::fontdb::Database>>> = const { RefCell::new(None) };
    static OUT: RefCell<Vec<u8>> = const { RefCell::new(Vec::new()) };
}

fn set_out(bytes: &[u8]) {
    OUT.with(|o| {
        let mut o = o.borrow_mut();
        o.clear();
        o.extend_from_slice(bytes);
    });
}

/// rv_alloc reserves len bytes the host writes its input into.
#[no_mangle]
pub extern "C" fn rv_alloc(len: u32) -> *mut u8 {
    let mut v = Vec::<u8>::with_capacity(len as usize);
    let p = v.as_mut_ptr();
    std::mem::forget(v);
    p
}

/// rv_free releases a block of rv_alloc.
///
/// # Safety
/// ptr and len must be those of one rv_alloc call.
#[no_mangle]
pub unsafe extern "C" fn rv_free(ptr: *mut u8, len: u32) {
    drop(Vec::from_raw_parts(ptr, 0, len as usize));
}

/// rv_font adds the faces of one font file (TTF, OTF or a collection) and returns how many were added.
///
/// # Safety
/// ptr and len must describe bytes written by the host into a block of rv_alloc.
#[no_mangle]
pub unsafe extern "C" fn rv_font(ptr: *const u8, len: u32) -> u32 {
    let data = std::slice::from_raw_parts(ptr, len as usize).to_vec();
    DB.with(|db| {
        let mut db = db.borrow_mut();
        let before = db.len();
        db.load_font_data(data);
        SHARED.with(|s| *s.borrow_mut() = None);
        (db.len() - before) as u32
    })
}

/// rv_generic names the family a generic CSS family resolves to: 0 serif, 1 sans-serif, 2 monospace, 3 cursive, 4 fantasy.
///
/// # Safety
/// ptr and len must describe UTF-8 bytes written by the host into a block of rv_alloc.
#[no_mangle]
pub unsafe extern "C" fn rv_generic(kind: u32, ptr: *const u8, len: u32) -> u32 {
    let name = match std::str::from_utf8(std::slice::from_raw_parts(ptr, len as usize)) {
        Ok(s) => s.to_string(),
        Err(_) => return 1,
    };
    DB.with(|db| {
        let mut db = db.borrow_mut();
        match kind {
            0 => db.set_serif_family(name),
            1 => db.set_sans_serif_family(name),
            2 => db.set_monospace_family(name),
            3 => db.set_cursive_family(name),
            4 => db.set_fantasy_family(name),
            _ => return 1,
        }
        SHARED.with(|s| *s.borrow_mut() = None);
        0
    })
}

fn fonts() -> Arc<usvg::fontdb::Database> {
    SHARED.with(|s| {
        let mut s = s.borrow_mut();
        if s.is_none() {
            *s = Some(Arc::new(DB.with(|db| db.borrow().clone())));
        }
        s.as_ref().unwrap().clone()
    })
}

/// rv_render draws one SVG document scaled to width x height over the opaque colour bg (0xRRGGBB) and leaves the
/// premultiplied RGBA pixels (width*height*4 bytes) in the output buffer.
///
/// # Safety
/// ptr and len must describe bytes written by the host into a block of rv_alloc.
#[no_mangle]
pub unsafe extern "C" fn rv_render(ptr: *const u8, len: u32, width: u32, height: u32, bg: u32) -> u32 {
    let data = std::slice::from_raw_parts(ptr, len as usize);
    let mut opt = usvg::Options::default();
    opt.fontdb = fonts();
    opt.resources_dir = None;
    let tree = match usvg::Tree::from_data(data, &opt) {
        Ok(t) => t,
        Err(e) => {
            set_out(format!("svg: {e}").as_bytes());
            return 1;
        }
    };
    let Some(mut pixmap) = tiny_skia::Pixmap::new(width, height) else {
        set_out(b"size: width and height must be positive");
        return 2;
    };
    pixmap.fill(tiny_skia::Color::from_rgba8((bg >> 16) as u8, (bg >> 8) as u8, bg as u8, 255));
    let size = tree.size();
    let transform = tiny_skia::Transform::from_scale(width as f32 / size.width(), height as f32 / size.height());
    resvg::render(&tree, transform, &mut pixmap.as_mut());
    set_out(pixmap.data());
    0
}

/// rv_out_ptr is the address of the output buffer of the last call.
#[no_mangle]
pub extern "C" fn rv_out_ptr() -> *const u8 {
    OUT.with(|o| o.borrow().as_ptr())
}

/// rv_out_len is the length of the output buffer of the last call.
#[no_mangle]
pub extern "C" fn rv_out_len() -> u32 {
    OUT.with(|o| o.borrow().len() as u32)
}
