// Explainer: a title, numbered steps that build a diagram, an end card. Content and timing are in content.json.
// Change the words there first; change this file for a new look. Frames are SVG strings; fonts: 'DejaVu Sans',
// 'DejaVu Serif', 'DejaVu Sans Mono', 'TeX Gyre Schola' (Latin only; Cyrillic falls back to DejaVu Serif).
const C = readJSON('content.json');
const P = Object.assign({bg:'#0f1b2d', panel:'#172840', ink:'#f4efe6', accent:'#f2b84b', muted:'#8b9bb2', line:'#2c4363'}, C.palette || {});
const T = Object.assign({intro:4, step:5, outro:4}, C.timing || {});
const W = 1280, H = 720, FPS = 30;
const steps = C.steps || [];
const DURATION = T.intro + steps.length*T.step + T.outro;
const scene = {width: W, height: H, fps: FPS, duration: DURATION, background: P.bg};

const clamp = (x,a=0,b=1) => Math.min(b,Math.max(a,x));
const ease = x => 1-Math.pow(1-clamp(x),3);
const back = x => { x = clamp(x); const c = 1.70158; return 1 + (c+1)*Math.pow(x-1,3) + c*Math.pow(x-1,2); };
const n = v => Math.round(v*100)/100;
const esc = s => String(s).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;');
function text(s, x, y, size, o = {}) {
  const {color=P.ink, weight=400, anchor='start', font='DejaVu Sans', opacity=1, spacing=0} = o;
  return '<text x="'+n(x)+'" y="'+n(y)+'" fill="'+color+'" opacity="'+n(clamp(opacity))+'" text-anchor="'+anchor+'" '+
    'style="font-family:'+font+';font-size:'+size+'px;font-weight:'+weight+';letter-spacing:'+spacing+'px">'+esc(s)+'</text>';
}
// wrap splits a sentence into lines of at most max characters.
function wrap(s, max) {
  const out = []; let cur = '';
  for (const w of String(s).split(/\s+/)) {
    if (!cur) cur = w; else if ((cur+' '+w).length <= max) cur += ' '+w; else { out.push(cur); cur = w; }
  }
  if (cur) out.push(cur);
  return out;
}
const g = (attrs, inner) => '<g '+attrs+'>'+inner+'</g>';

// The diagram: one node per step along the bottom, lit up to the current step.
function diagram(t, active, appear) {
  const y = 590, left = 170, right = W-170;
  const gap = steps.length > 1 ? (right-left)/(steps.length-1) : 0;
  let out = '<line x1="'+left+'" y1="'+y+'" x2="'+right+'" y2="'+y+'" stroke="'+P.line+'" stroke-width="4" stroke-linecap="round"/>';
  if (active > 0) {
    const x2 = left + gap*Math.max(0, active-1+appear);
    out += '<line x1="'+left+'" y1="'+y+'" x2="'+n(Math.min(right,x2))+'" y2="'+y+'" stroke="'+P.accent+'" stroke-width="4" stroke-linecap="round"/>';
  }
  steps.forEach((s, i) => {
    const x = left + gap*i;
    const on = i < active || (i === active && appear > 0);
    const r = i === active ? 14 + 6*back(appear) : 14;
    out += '<circle cx="'+n(x)+'" cy="'+y+'" r="'+n(r)+'" fill="'+(on ? P.accent : P.panel)+'" stroke="'+(on ? P.accent : P.line)+'" stroke-width="3"/>';
    out += text(String(i+1), x, y+6, 16, {anchor:'middle', weight:700, color: on ? P.bg : P.muted});
    out += text(s.short || s.title, x, y+48, 18, {anchor:'middle', color: on ? P.ink : P.muted, opacity: 0.4 + 0.6*(on?1:0)});
  });
  return out;
}

function intro(t) {
  const a = ease(t/0.8), b = ease((t-0.5)/0.8), u = ease((t-0.9)/0.7);
  const out = 1 - ease((t-(T.intro-0.5))/0.5);
  const lines = wrap(C.title || 'Title', 26);
  let s = '';
  lines.forEach((l, i) => { s += text(l, W/2, 300 + i*66 - (lines.length-1)*33 + 30*(1-a), 58, {anchor:'middle', weight:700, opacity:a}); });
  const uw = 260*u;
  s += '<rect x="'+n(W/2-uw/2)+'" y="'+n(338+(lines.length-1)*33)+'" width="'+n(uw)+'" height="6" rx="3" fill="'+P.accent+'"/>';
  if (C.subtitle) s += text(C.subtitle, W/2, 400+(lines.length-1)*33, 26, {anchor:'middle', color:P.muted, opacity:b});
  return g('opacity="'+n(out)+'"', s);
}

function step(i, t) {
  const st = steps[i];
  const a = ease(t/0.6), b = ease((t-0.35)/0.6), c = ease((t-0.8)/0.8);
  const out = 1 - ease((t-(T.step-0.45))/0.45);
  let s = '';
  // big number in a ring
  const r = 58*back(t/0.7);
  s += '<circle cx="190" cy="250" r="'+n(Math.max(0,r))+'" fill="none" stroke="'+P.accent+'" stroke-width="6"/>';
  s += text(String(i+1), 190, 274, 66, {anchor:'middle', weight:700, color:P.accent, opacity:a});
  s += text(st.title, 300 + 40*(1-a), 238, 46, {weight:700, opacity:a});
  wrap(st.text || '', 48).forEach((l, k) => { s += text(l, 300 + 30*(1-b), 292 + k*38, 28, {color:P.muted, opacity:b}); });
  if (st.note) s += text(st.note, 300, 292 + wrap(st.text||'',48).length*38 + 26, 20, {font:'DejaVu Sans Mono', color:P.accent, opacity:c});
  return g('opacity="'+n(out)+'"', s) + diagram(t, i, ease(t/0.9));
}

function outro(t) {
  const a = ease(t/0.7), b = ease((t-0.5)/0.7);
  const fade = 1 - ease((t-(T.outro-0.6))/0.6);
  let s = text(C.outro || 'Breans', W/2, 330 + 24*(1-a), 96, {anchor:'middle', font:'TeX Gyre Schola', weight:700, opacity:a});
  if (C.cta) s += text(C.cta, W/2, 410, 28, {anchor:'middle', color:P.accent, opacity:b, spacing:1});
  return g('opacity="'+n(fade)+'"', s);
}

function frame(index) {
  const t = index / FPS;
  let body;
  if (t < T.intro) body = intro(t);
  else if (t < T.intro + steps.length*T.step) {
    const k = Math.floor((t - T.intro) / T.step);
    body = step(k, t - T.intro - k*T.step);
  } else body = outro(t - T.intro - steps.length*T.step);
  // a soft vignette and a slow drifting accent shape keep the background alive
  const drift = 40*Math.sin(t*0.35);
  return '<svg xmlns="http://www.w3.org/2000/svg" width="'+W+'" height="'+H+'" viewBox="0 0 '+W+' '+H+'">'+
    '<defs><radialGradient id="v" cx="50%" cy="45%" r="75%"><stop offset="0" stop-color="'+P.panel+'"/><stop offset="1" stop-color="'+P.bg+'"/></radialGradient></defs>'+
    '<rect width="'+W+'" height="'+H+'" fill="url(#v)"/>'+
    '<circle cx="'+n(1110+drift)+'" cy="'+n(120-drift/2)+'" r="180" fill="'+P.accent+'" opacity="0.05"/>'+
    body + '</svg>';
}
