// Kinetic typography (16:9, 1920x1080): phrases land on the beat of the voice. Each phrase in phrases.json has a time,
// its text and a move: "slam" (drops in big), "slide" (words slide in from the side), "type" (letters appear),
// "stack" (lines pile up). Use it for a manifesto, a quote, a launch teaser or a lyric video.
const K = readJSON('phrases.json');
const P = Object.assign({bg:'#f4f0e6', ink:'#141414', accent:'#e4572e', muted:'#8a857a'}, K.palette || {});
const W = 1920, H = 1080, FPS = 30;
const phrases = K.phrases || [];
const DURATION = K.duration || 12;
const scene = {width: W, height: H, fps: FPS, duration: DURATION, background: P.bg, grain: K.grain || 0};
const clamp = (x,a=0,b=1) => Math.min(b,Math.max(a,x));
const ease = x => 1-Math.pow(1-clamp(x),3);
const back = x => { x = clamp(x); const c = 1.9; return 1 + (c+1)*Math.pow(x-1,3) + c*Math.pow(x-1,2); };
const n = v => Math.round(v*100)/100;
const esc = s => String(s).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;');
const font = K.font || 'DejaVu Sans';
const txt = (s, x, y, size, o={}) => '<text x="'+n(x)+'" y="'+n(y)+'" text-anchor="'+(o.anchor||'middle')+'" fill="'+(o.color||P.ink)+'" opacity="'+n(clamp(o.opacity===undefined?1:o.opacity))+'"'+
  (o.transform ? ' transform="'+o.transform+'"' : '')+' style="font-family:'+(o.font||font)+';font-weight:'+(o.weight||700)+';font-size:'+size+'px;letter-spacing:'+(o.spacing||0)+'px">'+esc(s)+'</text>';

function slam(p, t) {
  const k = back(t/0.35), size = p.size || 150;
  const sc = 1.8 - 0.8*k;
  return txt(p.text, W/2, H/2+size*0.35, size, {color: p.accent ? P.accent : P.ink, opacity: clamp(t/0.12), transform: 'translate('+W/2+' '+H/2+') scale('+n(sc)+') translate('+(-W/2)+' '+(-H/2)+')'});
}
function slide(p, t) {
  const ws = p.text.split(/\s+/), size = p.size || 110;
  const gap = measureText(' ', size, font, 'bold');
  let x = W/2 - measureText(p.text, size, font, 'bold')/2, s = '';
  ws.forEach((w, i) => {
    const k = ease((t - i*0.12)/0.4);
    const ww = measureText(w, size, font, 'bold');
    s += txt(w, x + ww/2 + 160*(1-k), H/2+size*0.35, size, {opacity: k, color: (p.accent && i === ws.length-1) ? P.accent : P.ink});
    x += ww + gap;
  });
  return s;
}
function type(p, t) {
  const size = p.size || 90, count = Math.floor(t / (p.letterTime || 0.045));
  const shown = p.text.slice(0, count);
  const caret = (Math.floor(t*2) % 2 === 0) ? '|' : '';
  return txt(shown + caret, W/2 - measureText(p.text, size, 'DejaVu Sans Mono')/2, H/2+size*0.35, size, {anchor:'start', font:'DejaVu Sans Mono', weight:400});
}
function stack(p, t) {
  const lines = p.text.split(' / '), size = p.size || 100, lh = size*1.15;
  let s = '';
  lines.forEach((l, i) => {
    const k = back((t - i*0.28)/0.4);
    const y = H/2 - (lines.length-1)*lh/2 + i*lh + size*0.35;
    s += txt(l, W/2, y - 80*(1-k), size, {opacity: clamp(k), color: (p.accent && i === lines.length-1) ? P.accent : P.ink});
  });
  return s;
}
const moves = {slam, slide, type, stack};

function frame(index) {
  const t = index / FPS;
  let k = -1;
  phrases.forEach((p, i) => { if (t >= p.at) k = i; });
  let s = '<svg xmlns="http://www.w3.org/2000/svg" width="'+W+'" height="'+H+'" viewBox="0 0 '+W+' '+H+'"><rect width="'+W+'" height="'+H+'" fill="'+P.bg+'"/>';
  // a thin frame and a counter give the page a printed feel
  s += '<rect x="48" y="48" width="'+(W-96)+'" height="'+(H-96)+'" fill="none" stroke="'+P.ink+'" stroke-width="2" opacity="0.18"/>';
  if (k >= 0) {
    const p = phrases[k];
    const end = phrases[k+1] ? phrases[k+1].at : DURATION;
    const out = 1 - ease((t - (end - 0.15))/0.15);
    s += '<g opacity="'+n(out)+'">' + (moves[p.move] || slam)(p, t - p.at) + '</g>';
    s += txt(String(k+1).padStart(2,'0')+' / '+String(phrases.length).padStart(2,'0'), W-90, H-80, 26, {anchor:'end', color:P.muted, weight:400, font:'DejaVu Sans Mono'});
  }
  return s + '</svg>';
}
