// Vertical short (9:16, 1080x1920): a hook in the first two seconds, one idea per beat, words that land one by one,
// a progress bar, a call to action. Words and timing are in beats.json. Text stays inside the safe zone of the feeds:
// 220 px free at the top, 420 px at the bottom and 140 px on the right (the buttons of TikTok, Reels and Shorts).
const B = readJSON('beats.json');
const P = Object.assign({bg:'#111015', ink:'#ffffff', accent:'#ffcf3f', second:'#ff5d73', muted:'#a7a3b5'}, B.palette || {});
const W = 1080, H = 1920, FPS = 30;
const beats = B.beats || [];
const DURATION = B.duration || 15;
const scene = {width: W, height: H, fps: FPS, duration: DURATION, background: P.bg};
const SAFE = {top: 220, bottom: H - 420, left: 90, right: W - 140};

const clamp = (x,a=0,b=1) => Math.min(b,Math.max(a,x));
const ease = x => 1-Math.pow(1-clamp(x),3);
const back = x => { x = clamp(x); const c = 2.2; return 1 + (c+1)*Math.pow(x-1,3) + c*Math.pow(x-1,2); };
const n = v => Math.round(v*100)/100;
const esc = s => String(s).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;');
// the width of a word in DejaVu Sans Bold, measured by the engine
const widthOf = (w, size) => measureText(w, size, 'DejaVu Sans', 'bold');

// layout places words in centred lines that fit the safe zone.
function layout(words, size) {
  const max = SAFE.right - SAFE.left;
  const lines = [[]]; let lw = 0;
  for (const w of words) {
    const ww = widthOf(w, size) + size*0.28;
    if (lw + ww > max && lines[lines.length-1].length) { lines.push([]); lw = 0; }
    lines[lines.length-1].push({w, ww}); lw += ww;
  }
  const lh = size * 1.18, top = (SAFE.top + SAFE.bottom)/2 - (lines.length-1)*lh/2;
  const out = [];
  lines.forEach((line, i) => {
    const total = line.reduce((a, b) => a + b.ww, 0);
    let x = (SAFE.left + SAFE.right)/2 - total/2;
    for (const it of line) { out.push({w: it.w, x: x + it.ww/2, y: top + i*lh}); x += it.ww; }
  });
  return out;
}

function beatAt(t) {
  let k = -1;
  beats.forEach((b, i) => { if (t >= b.at) k = i; });
  return k;
}

function words(b, t, next) {
  const size = b.size || (b.text.length > 40 ? 92 : 118);
  const ws = b.text.split(/\s+/);
  const per = Math.min(0.22, (b.wordTime || 0.18));
  const leave = next !== undefined ? clamp((t - (next - b.at - 0.18))/0.18) : 0;
  const emph = (b.emphasis || '').toLowerCase();
  let s = '';
  layout(ws, size).forEach((p, i) => {
    const k = back((t - i*per)/0.32);
    if (k <= 0) return;
    const hot = emph && p.w.toLowerCase().replace(/[^\p{L}\p{N}]/gu,'') === emph.replace(/[^\p{L}\p{N}]/gu,'');
    const sc = 0.6 + 0.4*k, y = p.y + 40*(1-k) - 60*leave;
    if (hot) s += '<rect x="'+n(p.x - widthOf(p.w,size)/2 - 14)+'" y="'+n(y - size*0.86)+'" width="'+n(widthOf(p.w,size)+28)+'" height="'+n(size*1.08)+'" rx="18" fill="'+P.accent+'" opacity="'+n(clamp(k)*(1-leave))+'"/>';
    s += '<text x="'+n(p.x)+'" y="'+n(y)+'" text-anchor="middle" fill="'+(hot ? P.bg : P.ink)+'" opacity="'+n(clamp(k)*(1-leave))+'" '+
      'transform="translate('+n(p.x)+' '+n(y)+') scale('+n(sc)+') translate('+n(-p.x)+' '+n(-y)+')" '+
      'style="font-family:DejaVu Sans;font-weight:700;font-size:'+size+'px">'+esc(p.w)+'</text>';
  });
  return s;
}

function frame(index) {
  const t = index / FPS;
  const k = beatAt(t);
  const pulse = k >= 0 ? ease((t - beats[k].at)/0.25) : 0;
  let s = '<svg xmlns="http://www.w3.org/2000/svg" width="'+W+'" height="'+H+'" viewBox="0 0 '+W+' '+H+'">';
  s += '<defs><linearGradient id="bg" x1="0" y1="0" x2="0.3" y2="1"><stop offset="0" stop-color="'+P.bg+'"/><stop offset="1" stop-color="#1d1830"/></linearGradient></defs>';
  s += '<rect width="'+W+'" height="'+H+'" fill="url(#bg)"/>';
  // two slow shapes; each new beat nudges them, so a cut is felt even without a camera
  s += '<circle cx="'+n(880 - 60*pulse + 30*Math.sin(t))+'" cy="'+n(520 + 40*Math.cos(t*0.7))+'" r="360" fill="'+P.second+'" opacity="0.13"/>';
  s += '<circle cx="'+n(180 + 50*pulse)+'" cy="'+n(1420 + 30*Math.sin(t*0.8))+'" r="300" fill="'+P.accent+'" opacity="0.10"/>';
  // progress: the viewer sees how short it is
  s += '<rect x="'+SAFE.left+'" y="140" width="'+(W-2*SAFE.left)+'" height="10" rx="5" fill="#ffffff" opacity="0.15"/>';
  s += '<rect x="'+SAFE.left+'" y="140" width="'+n((W-2*SAFE.left)*clamp(t/DURATION))+'" height="10" rx="5" fill="'+P.accent+'"/>';
  if (B.tag) s += '<text x="'+SAFE.left+'" y="'+(SAFE.top+20)+'" fill="'+P.muted+'" style="font-family:DejaVu Sans Mono;font-size:34px">'+esc(B.tag)+'</text>';
  if (k >= 0) s += words(beats[k], t - beats[k].at, beats[k+1] ? beats[k+1].at : undefined);
  if (B.cta && k === beats.length - 1) {
    const c = back((t - beats[k].at - 0.8)/0.4);
    if (c > 0) s += '<g opacity="'+n(clamp(c))+'"><rect x="'+n(W/2-330)+'" y="'+n(SAFE.bottom-150+30*(1-c))+'" width="660" height="110" rx="55" fill="'+P.accent+'"/>'+
      '<text x="'+W/2+'" y="'+n(SAFE.bottom-78+30*(1-c))+'" text-anchor="middle" fill="'+P.bg+'" style="font-family:DejaVu Sans;font-weight:700;font-size:46px">'+esc(B.cta)+'</text></g>';
  }
  return s + '</svg>';
}
