// Modern Office Practice v4 — a satirical "training film" (owner's kit, ported to the Breans video engine).
// Frames: frame(index) -> SVG. hold(index) draws on twos outside the passages of detailed motion.
// Edit points: makeFrame (shots), efficiencyShot/coffeeScene (close-ups), frankHead/frankPose/officeRig (the hero),
// keyPosition/renderKeyboard/typingHand + events.json (typing), cupFrames/mugProjection/drawMug (the mug).

const W = 960, H = 720, FPS = 24, DURATION = 36.5;
const C = {
  ink: '#292c2b', black: '#212724', paper: '#f0dcb0', white: '#f9e9bd',
  dark: '#243c37', teal: '#4d7970', pale: '#93ad88', green: '#6f987f',
  coral: '#b94f39', red: '#a34436', pink: '#d78562', skin: '#e5aa78',
  gold: '#e0ab53', wood: '#95543f', muted: '#d4af72'
};
const sans = 'DejaVu Sans';
const serif = 'TeX Gyre Schola';
const mono = 'DejaVu Sans Mono';

const n = v => Math.round(v*100)/100;
const clamp = (x, a=0, b=1) => Math.min(b,Math.max(a,x));
const ease = x => 1-(1-clamp(x))**3;
const smooth = x => clamp(x)**2*(3-2*clamp(x));
const lerp = (a,b,t) => a+(b-a)*t;
const bump = x => x<0 || x>1 ? 0 : Math.sin(Math.PI*x);
const esc = s => String(s).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;');
const attr = (fill, stroke='none', sw=1) => `fill="${fill}" stroke="${stroke}" stroke-width="${sw}" stroke-linecap="round" stroke-linejoin="round"`;
const path = (d,fill,stroke,sw) => `<path d="${d}" ${attr(fill,stroke,sw)}/>`;
const poly = (d,fill,stroke,sw) => `<polygon points="${d}" ${attr(fill,stroke,sw)}/>`;
const rect = (x,y,w,h,fill,stroke,sw=1,rx=0) => `<rect x="${x}" y="${y}" width="${w}" height="${h}" rx="${rx}" ${attr(fill,stroke,sw)}/>`;
const ellipse = (x,y,rx,ry,fill,stroke,sw) => `<ellipse cx="${n(x)}" cy="${n(y)}" rx="${n(rx)}" ry="${n(ry)}" ${attr(fill,stroke,sw)}/>`;
const line = (x1,y1,x2,y2,stroke,sw=1) => `<line x1="${n(x1)}" y1="${n(y1)}" x2="${n(x2)}" y2="${n(y2)}" ${attr('none',stroke,sw)}/>`;
const wrap = (transform,html) => `<g transform="${transform}">${html}</g>`;
const move = (x,y,html) => wrap(`translate(${n(x)} ${n(y)})`,html);
const rot = (a,x,y,html) => wrap(`rotate(${n(a)} ${x} ${y})`,html);
const scale = (x,y,html) => wrap(`scale(${n(x)} ${n(y)})`,html);
const opacity = (v,html) => `<g opacity="${n(clamp(v))}">${html}</g>`;
function label(value,x,y,size,options={}) {
  const {color=C.ink,font=sans,weight=700,anchor='middle',spacing=0,italic=false}=options;
  return `<text x="${x}" y="${y}" style="font-family:${font};font-size:${size}px;font-weight:${weight};letter-spacing:${spacing}px;font-style:${italic?'italic':'normal'}" fill="${color}" text-anchor="${anchor}">${esc(value)}</text>`;
}
function star(x,y,r,fill,angle=0) {
  return move(x,y,rot(angle,0,0,path(`M0 ${-r} Q${r*.15} ${-r*.14} ${r} 0 Q${r*.15} ${r*.14} 0 ${r} Q${-r*.15} ${r*.14} ${-r} 0 Q${-r*.15} ${-r*.14} 0 ${-r}Z`,fill)));
}
function rays(x,y,r,s,amount,color,angle=0) {
  return Array.from({length:amount},(_,i)=>{
    const a=angle+i*Math.PI*2/amount;
    return line(x+r*Math.cos(a),y+r*Math.sin(a),x+s*Math.cos(a),y+s*Math.sin(a),color,2.4);
  }).join('');
}
function sparkle(t,start,x,y,color=C.gold) {
  const r=31*bump((t-start)/.64);
  return r>0 ? star(x,y,r,color,-12+(t-start)*53) : '';
}

const defs = `<defs>
<pattern id="dot" width="7" height="7" patternUnits="userSpaceOnUse"><circle cx="2" cy="2" r="0.8" fill="#632e29" opacity=".21"/></pattern>
<pattern id="shade" width="9" height="9" patternUnits="userSpaceOnUse" patternTransform="rotate(36)"><path d="M0 0v9" stroke="#262923" stroke-width="2" opacity=".11"/></pattern>
<radialGradient id="lens"><stop offset=".55" stop-color="#f6db92" stop-opacity="0"/><stop offset="1" stop-color="#2a231b" stop-opacity=".23"/></radialGradient>
<clipPath id="frame"><rect x="7" y="7" width="946" height="706" rx="8"/></clipPath>
</defs>`;

function title(t) {
  const entry=ease(t/.48);
  const a=ease((t-.3)/.55);
  const b=ease((t-.51)/.51);
  const c=ease((t-.73)/.48);
  return rect(0,0,960,720,C.red)
    + poly('0,363 431,0 835,0 0,698','#b4553e')
    + poly('566,720 960,385 960,720','#9b4134')
    + rect(0,0,960,720,'url(#dot)')
    + rect(55,53,850,614,'none',C.paper,2,7)
    + rect(65,63,830,594,'none',C.paper,1,6)
    + move(0,16*(1-entry),opacity(entry,
      label('MODERN OFFICE PRACTICE',480,134,20,{color:C.paper,spacing:4.7})
      + line(321,150,639,150,C.paper,1.3)))
    + opacity(a,move(30*(1-a),0,label('HOW TO',480,260,65,{color:C.paper,spacing:8})))
    + opacity(b,move(-52*(1-b),0,label('WORK FOR',483,399,129,{color:C.white,font:serif,italic:true})))
    + opacity(c,move(48*(1-c),0,label('YOUR A.I.',482,510,107,{color:C.gold,font:serif,italic:true})))
    + opacity(c,
      star(195,528,45+2*Math.sin(t*5),C.paper,-14)
      + star(746,201,40+2*Math.sin(t*5+2),C.gold,20)
      + star(801,254,15,C.paper,21)
      + path('M337 548 Q482 562 623 545','none',C.gold,3));
}

function clock(x,y,t) {
  return move(x,y,ellipse(3,4,43,43,'#66907d')
    + ellipse(0,0,40,40,C.paper,C.dark,4)
    + [0,1,2,3,4,5,6,7,8,9,10,11].map(i=>{
      const a=i*Math.PI/6;
      return line(31*Math.cos(a),31*Math.sin(a),35*Math.cos(a),35*Math.sin(a),C.dark,1.2);
    }).join('')
    + line(0,0,-13,-10,C.dark,3)
    + rot(t*23,0,0,line(0,0,0,-26,C.red,2.3))
    + ellipse(0,0,2.8,2.8,C.dark));
}
function office(t) {
  return rect(0,0,960,720,'#9bb49a')
    + poly('0,0 644,0 444,594 0,658','#aec1a3')
    + poly('606,0 960,0 960,569 455,565','#a7bc9d')
    + rect(0,0,960,720,'url(#dot)')
    + path('M0 581 L960 591','none','#74917c',4)
    + path('M0 582 L960 594 960 720 0 720Z','#7f9272')
    + opacity(.67,move(49,127,
      rect(0,0,147,250,'#688a78',C.dark,3.8,4)
      + rect(18,18,112,214,'#b9bd8f',C.dark,2)
      + poly('19,36 128,18 128,62 19,104','#d0cb98')
      + poly('19,141 129,104 129,130 19,175','#d0cb98')
      + line(74,17,74,234,C.dark,2.8)
      + Array.from({length:9},(_,i)=>line(7,28+i*20,138,33+i*20,C.dark,1.45)).join('')))
    + clock(854,122,t)
    + ellipse(494,654,383,30,'#64775c');
}

const keystrokes=readJSON('events.json');
const keyboardRows=['QWERTYUIOP','ASDFGHJKL↵','ZXCVBNM,./'];
const officeSeat={x:321,y:511,scale:1.2};

function keyPosition(column,row) {
  if(row===3 && column>0) return {x:officeSeat.x,y:469};
  return {x:officeSeat.x+(4.5-column)*(15.5+(3-row)*.16),y:507-row*11.8};
}
function strikePressure(t,at,dwell=.027) {
  return smooth((t-at+.074)/.074)*(1-smooth((t-at-dwell)/.105));
}
function renderKeyboard(t, sequence=[]) {
  let keys='';
  const caps=keyboardRows.flatMap((row,r)=>Array.from(row,(label,c)=>[c,r,label]));
  caps.push([0,3,'Ctrl'],[3,3,'']);
  for(const [column,row,name] of caps) {
    const {x,y}=keyPosition(column,row);
    const press=sequence.reduce((depth,event)=>
      event[2]===column&&event[3]===row?Math.max(depth,strikePressure(t,event[0],event[5])):depth,0);
    const half=row===3?(column===0?7:31):5.7;
    const footprint=`${n(x-half)},${n(y-3.8)} ${n(x+half)},${n(y-3.8)} ${n(x+half+.65)},${n(y+4.4)} ${n(x-half-.65)},${n(y+4.4)}`;
    keys+=move(0,1.8,poly(footprint,'#102821'))
      +move(0,1.65*press,poly(footprint,press>.28?'#c79358':'#e5cca0','#273a30',.80)
       +(name?rot(180,x,y+.2,label(name,x,y+1.6,name==='Ctrl'?4.1:5.2,{font:mono,color:'#524d38'})):''));
  }
  return move(officeSeat.x,462,
    poly('-83,-3 83,-3 93,57 -93,57','#685639',C.ink,1.8)
    +poly('-83,-6 83,-6 93,53 -93,53',C.dark,C.ink,2.5)
    +line(-90,54,90,54,'#607369',1.7)
    +ellipse(-76,7,2.2,2.2,C.gold))+keys;
}
function armFromStage(wristX,wristY,art,elbowX,elbowY) {
  const {x,y,scale:factor}=officeSeat;
  const angle=Math.atan2(wristY-elbowY,wristX-elbowX)*180/Math.PI;
  return [(wristX-x)/factor,(wristY-y)/factor,angle,false,scale(1/factor,1/factor,art),
    [(elbowX-x)/factor,(elbowY-y)/factor]];
}
function finger(sx,sy,ex,ey,lift,width,color=C.skin) {
  const mx=lerp(sx,ex,.52), my=lerp(sy,ey,.52)-lift;
  const d=`M${n(sx)} ${n(sy)} Q${n(mx)} ${n(my)} ${n(ex)} ${n(ey)}`;
  return path(d,'none',C.ink,width+2.18)+path(d,'none',color,width);
}
const handPoses={
  near:{x:273,y:468,sign:-1,elbowX:245,elbowY:448},
  far:{x:369,y:468,sign:1,elbowX:398,elbowY:448},
};
const joints=[[-8,10],[-2,13],[4,12],[9,9]];
const tips=[[-10,27],[-2,30],[5,26],[10,21]];

function typingHand(t,side,sequence,withdraw=0) {
  const shape=handPoses[side], sign=shape.sign;
  const events=sequence.filter(event=>event[1]===side && t>event[0]-.21 && t<event[0]+(event[5]||.027)+.15);
  let wristX=shape.x+sign*withdraw*9;
  let wristY=shape.y-withdraw*11;
  for(const [at,,column,row,digit,dwell=.027] of events) {
    const key=keyPosition(column,row);
    const reach=smooth((t-at+.19)/.148)*(1-smooth((t-at-dwell-.007)/.11));
    const [ex,ey]=tips[digit];
    wristX+=clamp((key.x-shape.x-sign*ex)*.58,-21,21)*reach;
    wristY+=clamp((key.y-shape.y-ey)*.60,-11,11)*reach;
  }
  const fingertips=tips.map(([x,y])=>[x*sign,y-4*withdraw,0]);
  for(const [at,,column,row,digit,dwell=.027] of events) {
    const key=keyPosition(column,row);
    const arrive=smooth((t-at+.155)/.155)*(1-smooth((t-at-dwell-.003)/.112));
    const down=strikePressure(t,at,dwell);
    const raise=pulse(t,at-.166,.17)*3.1;
    fingertips[digit][0]=lerp(fingertips[digit][0],key.x-wristX,arrive);
    fingertips[digit][1]=lerp(fingertips[digit][1],key.y+1.65*down-wristY,arrive)-raise;
    fingertips[digit][2]=raise;
  }
  let art='';
  for(const digit of [3,2,1,0]) {
    const [ex,ey,bend]=fingertips[digit], [sx,sy]=joints[digit];
    art+=finger(sx*sign,sy,ex,ey,bend,[5.8,5.55,5.1,4.55][digit]);
    art+=ellipse(ex-.17*sign,ey-1.6,1.25,1.85,'#f3c093');
  }
  const palm=path('M-7 -5 Q-11 0 -12 7 Q-11 15 -7 16 Q1 19 9 15 Q13 12 12 7 L8 -5Z',C.skin,C.ink,2);
  art+=scale(sign,1,palm+finger(-8,5,-17,15+2*withdraw,-1.7,5.6)
    +path('M-6 10 q1.5 -2 3 -1 m4 4 q1 -2 2.8 -1','none','#ac7053',.95));
  const away=(wristX-shape.x)*.2;
  return armFromStage(wristX,wristY,art,shape.elbowX+away,shape.elbowY-3*withdraw);
}
function officeEnvelope(t) {
  const grip=smooth((t-10.86)/.20)*(1-smooth((t-12.31)/.13));
  const reach=smooth((t-10.50)/.48);
  const raise=smooth((t-11.04)/.59);
  const retreat=smooth((t-12.29)/.48);
  const packetX=lerp(418,601,raise), packetY=lerp(472,390,raise);
  const wristX=lerp(lerp(373,packetX-24,reach),375,retreat);
  const wristY=lerp(lerp(470,packetY+6,reach),474,retreat);
  const throwProgress=smooth((t-12.32)/.39);
  const art=finger(10,4,lerp(27,21,grip),lerp(3,10,grip),3,5.7)
    +finger(10,8,lerp(25,19,grip),lerp(10,13,grip),1.9,5.4)
    +finger(8,10,lerp(20,16,grip),lerp(15,13,grip),1.9,4.7)
    +path('M-6 -7 Q3 -12 13 -8 Q20 -4 17 6 L12 12 Q4 13 -6 8Z',C.skin,C.ink,2.1)
    +finger(8,-5,lerp(16,24,grip),lerp(-8,-2,grip),3,6.1);
  const envelopeArt=t<12.79 ? opacity(1-smooth((t-12.66)/.13),
      envelope(packetX+60*throwProgress,packetY-101*throwProgress,-8-27*raise+15*throwProgress,.78)) : '';
  return {arm:armFromStage(wristX,wristY,art,lerp(402,461,raise*(1-retreat)),lerp(448,410,raise*(1-retreat))),paper:envelopeArt};
}
function pulse(t, at, duration=.20) {
  return bump((t-at)/duration);
}
function blink(t) {
  return Math.max(...[3.51,5.75,8.48,9.82,11.86,13.89,17.33,19.28,21.28,24.21,26.86,28.15,30.58,32.15]
    .map(at=>pulse(t,at,.16)));
}
function shockMarks(x,y,size,color=C.red) {
  return move(x,y,scale(size,size,path('M-13 6 l-19 -16 M-2 0 l-7 -26 M9 0 l8 -23','none',color,3.8)));
}

function frankHead(t, face) {
  const { turn=0, look=.71, mood=0, open=0, hat=0 } = face;
  const eyeOpen=Math.max(.08,1-.94*blink(t)-Math.max(0,-mood)*.23+open*.17);
  const noseBase=lerp(51,26,turn);
  const noseTip=lerp(67,36,turn);
  const near=lerp(13,-18,turn), far=lerp(41,25,turn);
  const span=lerp(14,15,turn);
  const mouthX=lerp(23,0,turn);
  const eyeY=-69;
  const cheek=lerp(-17,-34,turn);
  const chin=lerp(38,28,turn);
  const jaw=lerp(52,42,turn);
  const lipY=-34-open*2;
  const browRise=Math.max(0,-mood)*6+open*6;
  function eye(x,width,y) {
    return ellipse(x,y,width,11*eyeOpen,C.white,C.ink,2.95)
      + (eyeOpen>.23?ellipse(x+clamp(look,-1,1)*(width-5),y+.85,4.0,Math.max(1,5.8*eyeOpen),C.ink):'');
  }
  const neck=path('M-14 -36 Q-10 -26 10 -24 L16 0 Q8 8 -5 7 L-18 1Z',C.skin,C.ink,3.35)
    + path('M-13 -23 Q2 -17 11 -23 L16 -4 Q4 1 -12 -3Z','#c88363');
  const skull=path(`M-50 -86 C-49 -113 -29 -129 -2 -132 C26 -133 ${noseBase-8} -117 ${noseBase-8} -93
    Q${noseBase-3} -84 ${noseBase-3} -69 C${noseBase} -65 ${noseTip-1} -60 ${noseTip} -54
    Q${noseTip+2} -48 ${noseBase+2} -46 Q${jaw+4} -34 ${jaw} -26
    C${chin+4} -12 ${chin-10} -10 ${chin-25} -13 C-15 -13 -35 -24 -41 -36 Q-57 -50 -50 -86Z`,C.skin,C.ink,3.7);
  const hair=path(`M-43 -40 C-56 -41 -66 -59 -65 -80 Q-71 -98 -55 -110
    Q-47 -135 -17 -138 C2 -149 18 -142 25 -136 Q${noseBase-1} -139 ${noseBase+7} -123
    C${noseBase+19} -103 ${noseBase-2} -98 ${noseBase-20} -108
    Q12 -105 4 -113 Q-9 -93 -30 -91 Q-29 -75 -38 -62 L-39 -49Z`,C.dark,C.ink,3.85)
    +path('M-51 -95 C-42 -113 -24 -112 -10 -124 Q1 -134 12 -132 M-56 -80 Q-49 -91 -40 -91','none','#5b7969',2.45);
  const earX=lerp(-42,-51,turn);
  const ear=move(earX,-51,path('M9 -8 Q0 -17 -8 -9 C-19 2 -6 15 3 12 Q7 11 10 8',C.skin,C.ink,3)
    +path('M-6 -3 Q-1 -8 3 0','none','#825743',1.8));
  const eyes=eye(near,span,eyeY)+eye(far,lerp(8,12,turn),eyeY-.75);
  const eyebrows=path(`M${near-11} ${-86-browRise} Q${near} ${-96-browRise} ${near+11} ${-87-browRise*.46}
    M${far-7} ${-88-browRise*.3} Q${far} ${-96-browRise*.52} ${far+7} ${-87-browRise*.40}`,'none',C.ink,3.1);
  let mouth;
  if(open>.36) {
    mouth=path(`M${mouthX-8} ${lipY} Q${mouthX} ${lipY-7} ${mouthX+9} ${lipY}
      C${mouthX+13} ${lipY+14} ${mouthX-11} ${lipY+17} ${mouthX-8} ${lipY}Z`,C.wood,C.ink,2.6);
  } else {
    mouth=path(`M${mouthX-11} ${lipY} Q${mouthX+1} ${lipY+mood*13} ${mouthX+13} ${lipY-2}`,'none',C.ink,2.8);
  }
  return neck+skull+hair+ear
    +ellipse(cheek,-46,8.5,4.2,C.pink)+eyes+eyebrows+mouth
    + (hat>.01?move(-1,-114-38*(1-hat),opacity(hat,
      rot(-8,0,0,path('M-43 -6 Q-37 -29 -28 -32 L28 -31 Q39 -27 43 -5Z',C.coral,C.ink,3.4)
      +path('M-46 -7 Q-7 -10 46 -7 Q49 3 35 6 L-36 4Z',C.wood,C.ink,3.5)
      +rect(-18,-28,36,16,C.paper,C.ink,1.3,2)
      +label('MAIL',0,-16,10.5,{spacing:.55})))):'');
}

function frankPose(t, settings={}) {
  const {turn=.14, look=.72, mood=.33, open=0, hat=0, lean=0, tilt=0, bounce=0,
    far=[121,-31,-10], near=[97,-16,6]}=settings;
  const chestX=lean*12;
  const hy=-121+bounce;
  const head=move(chestX+12,hy+2,rot(tilt,0,0,frankHead(t,{turn,look,mood,open,hat})));
  const body=path(`M-62 13 C-62 -15 ${chestX-63} ${hy+35} ${chestX-42} ${hy+13}
    Q${chestX-24} ${hy+3} ${chestX-3} ${hy+5} L${chestX+25} ${hy+4}
    C${chestX+49} ${hy+11} ${chestX+62} ${hy+39} 56 -41 Q65 -17 52 15 Z`,C.teal,C.ink,4)
    +path(`M${chestX-19} ${hy+8} L${chestX+4} ${hy+3} L${chestX+13} ${hy+11} L${chestX+27} ${hy+4}
      L${chestX+39} ${hy+22} L${chestX+16} ${hy+67} L${chestX-14} ${hy+30}Z`,C.paper,C.ink,2.9)
    +path(`M${chestX-12} ${hy+16} L${chestX+1} ${hy+26} L${chestX+12} ${hy+12}
      L${chestX+24} ${hy+24} L${chestX+32} ${hy+17}`,'none',C.wood,1.5)
    +path(`M${chestX+2} ${hy+25} L${chestX+17} ${hy+22} L${chestX+21} ${hy+30} L${chestX+15} ${hy+39}
      L${chestX+27} ${hy+71} L${chestX+20} ${hy+84} L${chestX+7} ${hy+75} L${chestX+9} ${hy+38}
      L${chestX+1} ${hy+32} Z`,C.red,C.ink,2.3)
    +path(`M${chestX-35} ${hy+20} L${chestX-22} ${hy+36} L${chestX-29} ${hy+44} L${chestX+3} ${hy+77}
      M${chestX+40} ${hy+19} L${chestX+48} ${hy+33} L${chestX+39} ${hy+42} L${chestX+29} ${hy+74}`,'none',C.dark,2.9)
    +path('M-37 -14 Q-11 -7 18 -14','none',C.dark,2.5);
  function arm(target, shoulder, farSide) {
    const [x,y,a=0,grip=false,handArt,elbow]=target;
    const [sx,sy]=shoulder;
    const [elbowX,elbowY]=elbow ?? [lerp(sx,x,.48)-(farSide?6:1),lerp(sy,y,.67)+22];
    const dx=x-elbowX, dy=y-elbowY;
    const shaft=Math.max(1,Math.hypot(dx,dy));
    const ux=dx/shaft, uy=dy/shaft;
    const inLength=Math.max(1,Math.hypot(elbowX-sx,elbowY-sy));
    const radius=Math.min(10,inLength*.35,shaft*.36);
    const inX=elbowX-(elbowX-sx)/inLength*radius;
    const inY=elbowY-(elbowY-sy)/inLength*radius;
    const d=`M${n(sx)} ${n(sy)} L${n(inX)} ${n(inY)} Q${n(elbowX)} ${n(elbowY)} ${n(elbowX+ux*radius)} ${n(elbowY+uy*radius)}
      L${n(x-7*ux)} ${n(y-7*uy)}`;
    const sleeveColor=farSide?'#436b62':C.teal;
    const fingers=grip
      ? path('M-5 -7 Q2 -16 11 -12 L17 -8 Q20 -3 15 0 L12 -1 Q20 9 12 13 Q3 16 -5 7Z',C.skin,C.ink,2.75)
      : path('M-8 -7 Q-3 -12 7 -10 L15 -7 L25 -4 Q31 -1 27 3 L17 2 L23 6 Q25 11 19 11 L9 6 L5 7 Q-3 10 -8 5Z',C.skin,C.ink,2.7)
        +path('M7 -4 Q13 -4 17 2','none','#985e4a',1.45);
    return {
      sleeve:path(d,'none',C.ink,farSide?26:29)+path(d,'none',sleeveColor,farSide?20:22.5),
      hand:move(x,y,rot(a,0,0,rect(-12,-9,10,18,C.paper,C.ink,2.1,2))
         +(handArt ?? rot(a,0,0,fingers)))
    };
  }
  return {body:head+body,far:arm(far,[chestX+38,hy+30],true),near:arm(near,[chestX-38,hy+36],false)};
}

const deskTop=path('M123 450 L842 450 L913 546 L89 557Z','#d4af75',C.ink,4.8)
  +path('M125 453 L842 453 L911 545 L91 554Z','url(#shade)')
  +path('M222 478 Q387 467 522 473 M183 538 Q542 532 857 530','none','#b78356',2.2);
const deskApron=path('M89 557 L913 546 L911 585 L97 597Z',C.wood,C.ink,4.8)
  +path('M110 569 L894 559 M125 581 L728 573','none','#bd7554',2.35);
const deskLegs=path('M97 571 L121 573 L116 698 L99 700Z',C.wood,C.ink,4.5)
  +path('M872 568 L899 565 L900 688 L881 688Z',C.wood,C.ink,4.5);
const chair=path('M267 420 Q252 398 265 369 Q281 352 315 364 L329 491 L315 534 L278 527Z','#985841',C.ink,4.8)
  +path('M275 380 Q261 416 283 497','none','#c6815b',3)
  +path('M274 524 L291 524 L288 665 L276 663Z',C.wood,C.ink,3.5)
  +path('M277 536 L378 537 L366 559 L284 559Z',C.wood,C.ink,4.3);
const legs=path('M289 517 Q334 498 407 518 L419 555 L408 638 L384 638 L383 566 L296 553Z','#364643',C.ink,4)
  +path('M315 528 Q355 522 380 547 L365 650 L338 649 L344 570 L316 553Z','#45605a',C.ink,4)
  +path('M341 644 L365 644 Q387 649 392 661 L390 667 L338 667 Q331 659 341 644Z',C.dark,C.ink,3.5)
  +path('M386 634 L411 634 Q438 641 440 650 Q441 658 430 660 L382 659Z',C.dark,C.ink,3.5)
  +line(339,667,390,668,C.ink,2);
function paper(x,y,angle=0,factor=1,ink=C.wood) {
  return move(x,y,rot(angle,0,0,scale(factor,factor,
    poly('-25,-15 26,-15 26,15 -25,15',C.white,C.ink,1.8)
    +line(-13,-5,15,-5,ink,1.3)+line(-13,0,12,0,ink,1.3)+line(-13,5,7,5,ink,1.3))));
}
function envelope(x,y,angle=0,factor=1) {
  return move(x,y,rot(angle,0,0,scale(factor,factor,rect(-29,-18,58,36,C.paper,C.ink,2.2,2)
   +path('M-27 -16 L0 4 L26 -16 M-27 16 L-7 -1 M27 16 L7 -1','none',C.wood,1.5)
   +ellipse(0,4,4.5,4.5,C.red))));
}
function saucer(x,y){
  return move(x,y,ellipse(0,0,39,10,C.paper,C.ink,2.6)+ellipse(0,-1,23,4,'none','#a87e54',1.4));
}

const machines=[
  {x:644,y:430,color:'#85a287',name:'RESEARCH'},
  {x:677,y:342,color:'#dfab62',name:'WRITER'},
  {x:710,y:254,color:'#d78662',name:'REVIEWER'},
];
function terminal(index,t,state,explicit=''){
  const {x,y,color,name}=machines[index];
  const arrives=4.23+index*.67;
  const live=ease((t-arrives)/.3);
  const spin=pulse(t,arrives,.37)*12;
  const signalColor=state==='WAITING'?C.gold:C.pale;
  return move(x,y-12*(1-live)-spin,opacity(.30+.7*live,
    poly('-82,-42 56,-53 87,-29 76,52 -86,53',C.dark,C.ink,3.4)
    +rect(-99,-43,159,94,color,C.ink,3.6,10)
    +rect(-88,-34,119,63,state==='WAITING'?'#623f31':C.dark,C.ink,3.2,8)
    +label(name,-28,-10,13,{color:C.white,font:mono,spacing:.55})
    +label(explicit||state,-28,11,10.4,{color:signalColor,font:mono,spacing:.55})
    +ellipse(45,15,5,5,live>.2?C.gold:'#7c775d',C.ink,1.2)
    +path('M41 -12 h11 M41 -6 h11','none',C.ink,1.3)
    +path('M-64 39 h70','none',C.ink,3)));
}

function officeRig(t, settings) {
  const {x,y,scale:k}=officeSeat;
  const rig=frankPose(t,settings);
  const drawn=part=>move(x,y,scale(k,k,part));
  return {body:drawn(rig.body),
    far:drawn(rig.far.sleeve+rig.far.hand),near:drawn(rig.near.sleeve+rig.near.hand),
    farSleeve:drawn(rig.far.sleeve),farHand:drawn(rig.far.hand),
    nearSleeve:drawn(rig.near.sleeve),nearHand:drawn(rig.near.hand)
  };
}
function officeShot(t) {
  const ready=t<8.48;
  const mail=t>=10.18;
  const carry1=smooth((t-11.04)/.53);
  const carry2=smooth((t-12.31)/.55);
  const carry=carry1*(1-carry2);
  const rest=smooth((t-7.98)/.33);
  let far=typingHand(t,'far',keystrokes.office,rest*.61);
  let near=typingHand(t,'near',keystrokes.office,rest*.36);
  let dispatch='';
  if(mail) {
    const packet=officeEnvelope(t);
    far=packet.arm;
    dispatch=packet.paper;
    near=typingHand(t,'near',[],.48);
  }
  const glance=smooth((t-8.5)/.43)*(1-smooth((t-10.08)/.25));
  const atCamera=mail ? .63*pulse(t,11.90,.90) : glance;
  const rig=officeRig(t,{far,near,turn:.13+atCamera*.80,look:.72-atCamera*1.12,
    tilt:-7*glance+4*carry-5*(mail?atCamera:0),mood:.48-.81*glance-.65*(mail?1:0),lean:carry*1.7,
    hat:mail?ease((t-10.18)/.21):0,open:.18*pulse(t,10.22,.4),bounce:-6*pulse(t,4.41,.63)});
  const statuses=[
    t>8.16?'WAITING':'READY',
    t>=6.38&&t<7.59?'DRAFTING':t>7.58?'DRAFT READY':'READY',
    t>=7.48&&t<10.76?'WAITING':t>=12.63?'RECEIVED':'READY',
  ];
  const officeArt=office(t)+chair+legs+rig.body+deskLegs+deskTop
    +saucer(saucerX,496)+drawMug(mugReady)+renderKeyboard(t,keystrokes.office)
    +[0,1,2].map(i=>terminal(i,t,statuses[i])).join('')
    +rig.farSleeve+dispatch+rig.farHand+rig.near+deskApron
    +(t>=6.68&&t<11.06?paper(651,391+9*ease((t-6.68)/.31),6,.75):'')
    +(mail ? sparkle(t,12.58,765,276,C.gold) : '')
    +(ready?machines.map((m,i)=>sparkle(t,4.25+i*.67,m.x+87,m.y-34)).join(''):'');
  if(t>8.48&&t<10.18) {
    const zoom=ease((t-8.48)/.25);
    return move(-90*zoom,-81*zoom,wrap(`scale(${n(1+zoom*.33)})`,officeArt));
  }
  return officeArt;
}

function counterRow(x,y,name,amount,color,appears,t) {
  const e=ease((t-appears)/.28);
  return opacity(e,move(x-38*(1-e),y,rect(0,-28,348,57,color,C.ink,2.6,4)
    +label(name,19,8,17,{anchor:'start',color:C.dark,spacing:1.55})
    +label(amount,326,10,24,{anchor:'end',font:mono,color:C.dark})));
}
function efficiencyShot(t){
  const frantic=smooth((t-15.15)/.35)*(1-smooth((t-18.97)/.20));
  const side=smooth((t-18.93)/.22);
  const turn=.32+.57*side;
  const rig=officeRig(t,{turn,tilt:frantic*Math.sin(t*12)*3-6*side,mood:.36-.9*side-.40*frantic,
    look:.7-.97*side,open:.45*frantic,lean:.5*frantic,
    far:typingHand(t,'far',keystrokes.rush,.53*side),
    near:typingHand(t,'near',keystrokes.rush,.39*side),hat:1});
  if(t>=15.33&&t<16.57){
    const stage=rect(0,0,960,720,'#b1b797')+rect(0,0,960,720,'url(#dot)')
      +chair+legs+rig.body+deskLegs+deskTop+renderKeyboard(t,keystrokes.rush)+rig.far+rig.near+deskApron;
    return rect(0,0,960,720,C.paper)+move(-305,-866,wrap('scale(2.42)',stage));
  }
  const first=counterRow(515,259,'RESEARCH','+5 MIN',C.pale,13.35,t);
  const second=counterRow(515,326,'WRITING','+5 MIN',C.gold,13.76,t);
  const third=counterRow(515,393,'REVIEW','+5 MIN',C.pink,14.18,t);
  const spent=clamp(Math.floor((t-15.25)*5.5),0,20);
  const pop=1+.07*pulse(t,18.96,.29);
  return rect(0,0,960,720,'#b1b797')
    +poly('0,0 564,0 411,720 0,720','#90a88b')
    +rect(0,0,960,720,'url(#dot)')
    +clock(316,123,t<15?t:15+(t-15)*9)
    +ellipse(335,671,247,21,'#82977c')
    +move(-43,0,chair+legs+rig.body+deskLegs+deskTop+renderKeyboard(t,keystrokes.rush)+rig.far+rig.near+deskApron)
    +Array.from({length:Math.min(spent,12)},(_,i)=>{
      const flight=bump((t-15.37-i*.20)/.57);
      return paper(384+((i*16)%51)+flight*59,502-i*8-flight*48,-12+i*4+flight*32,.74);
    }).join('')
    +move(54,0,move(5,7,rect(478,136,415,421,'#718876',C.ink,4,11))
    +rect(478,136,415,421,C.paper,C.ink,4,11)
    +label('TIME SAVED',686,196,37,{color:C.dark,font:serif,italic:true})
    +line(515,213,864,213,C.wood,1.65)
    +first+second+third
    +opacity(ease((t-15.11)/.34),rect(513,450,349,70,'#e0c190',C.wood,1.7,4)
       +label('FRANK, COPYING',530,491,17,{anchor:'start',color:C.red,spacing:.9})
       +label(`-${String(spent).padStart(2,'0')} MIN`,846,492,23,{anchor:'end',font:mono,color:C.red}))
    +(t>18.91?move(683,445,scale(pop,pop,rot(-12,0,0,opacity(ease((t-18.91)/.16),
       rect(-137,-30,274,60,C.white,C.red,5,6)
       +label('OVERTIME',0,13,35,{color:C.red,spacing:3.1}))))):''))
    +opacity(side,shockMarks(280,209,.85,C.red));
}

function threadPanel(t) {
  const panel=move(0,-12*(1-ease((t-20.52)/.38)),
    rect(8,10,394,371,'#aa7955',C.ink,3.8,14)
    +rect(0,0,394,371,C.dark,C.ink,4.2,14)
    +label('Breans',24,39,29,{color:C.paper,font:serif,italic:true,anchor:'start'})
    +ellipse(329,28,4,4,C.pink)+ellipse(345,28,4,4,C.gold)+ellipse(361,28,4,4,C.pale)
    +line(9,53,385,53,'#658379',2)
    +label('WEEKLY PROJECT UPDATE',23,83,12,{color:C.pale,anchor:'start',spacing:1.55})
    +rect(21,101,352,48,'#3a574e','#64857d',1.8,7)
    +label('Prepare the weekly project update.',36,130,14,{color:C.white,anchor:'start',weight:400})
    +opacity(ease((t-22.46)/.28),path('M347 122 l5 6 l10 -12','none',C.gold,2.4))
    +threadRow(t,22.58,185,'RESEARCH','Here are the changes.',0,C.pale)
    +threadRow(t,23.63,248,'WRITER','Draft ready. Can you review it?',1,C.gold)
    +threadRow(t,24.69,311,'REVIEWER','Checked and ready to send.',2,C.pink)
    +opacity(ease((t-25.10)/.30),path('M45 336 h132','none','#77988a',1.2)));
  return move(510,145,opacity(ease((t-20.56)/.38),panel));
}
function threadRow(t,at,y,name,comment,index,color){
  const show=ease((t-at)/.24);
  if(!show) return '';
  const shape=[
    path('M-6 -1 a5 5 0 1 1 10 0 a5 5 0 1 1 -10 0 M3 3 l5 5','none',C.dark,1.8),
    path('M-5 7 L-4 2 l9 -9 l3 3 l-9 10Z','none',C.dark,1.7),
    path('M-6 0 l4 4 l8 -9','none',C.dark,2.2),
  ][index];
  return move(0,13*(1-show),opacity(show,move(36,y-6,ellipse(0,0,13.3,13.3,color)+shape)
    +label(name,58,y-4,12,{color:C.gold,anchor:'start',spacing:.7})
    +label(comment,58,y+16,15,{color:C.white,anchor:'start',weight:400})
    +(index<2?line(36,y+11,36,y+38,'#718f83',1.5):'')));
}
function breansShot(t) {
  const relax=smooth((t-22.58)/.51);
  const rig=officeRig(t,{tilt:-4*relax,look:.72,mood:.12+.5*relax,lean:-.7*relax,
    far:typingHand(t,'far',keystrokes.breans,.74*relax),
    near:typingHand(t,'near',keystrokes.breans,.8*relax),turn:.23});
  return office(t)+chair+legs+rig.body+deskLegs+deskTop+saucer(saucerX,496)+drawMug(mugReady)
    +renderKeyboard(t,keystrokes.breans)+rig.far+rig.near+deskApron+move(161,23,scale(.85,.85,threadPanel(t)))
    +sparkle(t,23.64,931,367,C.gold)+sparkle(t,24.69,931,428,C.paper);
}

function coffeeBlock(x,y,angle,factor){
  return move(x,y,rot(angle,0,0,scale(factor,factor,
    path('M-17 -12 L-3 -19 L22 -15 L24 9 L13 16 L-18 10Z','#65462f',C.ink,2.7)
    +poly('-17,-12 13,-8 22,-15 -3,-19','#865e3a',C.ink,1.6)
    +poly('13,-8 22,-15 24,9 13,16','#513a2b',C.ink,1.7)
    +path('M-11 -7 l4 4 l-2 2 m13 -4 l4 4 m-11 0 l3 3','none','#ae8252',1.15))));
}
function makeFrame(frame) {
  const t=frame/FPS;
  const cuts=[2.84,8.48,10.18,13.01,20.54,26.24,28.44,30.66,33.41];
  let picture;
  if(t<cuts[0]) picture=title(t);
  else if(t<cuts[3]) picture=officeShot(t);
  else if(t<cuts[4]) picture=efficiencyShot(t);
  else if(t<cuts[5]) picture=breansShot(t);
  else if(t<cuts[6]) picture=coffeeScene(t);
  else if(t<cuts[7]) picture=coffeeScene(t,true);
  else if(t<cuts[8]) picture=coffeeScene(t);
  else picture=endCard(t);
  const flash=cuts.some(at=>t>=at && t<at+.09)?.09:0;
  const exposure=Math.min(clamp(t/.18),clamp((DURATION-t)/.41));
  const jx=Math.sin(frame*11.219)*.65, jy=Math.sin(frame*9.711)*.57;
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${W}" height="${H}" viewBox="0 0 960 720">${defs}`
    +rect(0,0,960,720,'#242420')+`<g clip-path="url(#frame)">`
    +move(jx,jy,picture)+rect(0,0,960,720,'url(#lens)')+dirt(frame)
    +opacity(flash,rect(0,0,960,720,C.paper))
    +opacity(1-exposure,rect(0,0,960,720,'#23241f'))
    +'</g></svg>';
}
const mugScale=.91;
const mugElev=24*Math.PI/180;
const mugRimY=15, mugFootY=-27, mugRimR=25.3, mugFootR=18.8;
const mugTableY=496-mugScale*(-mugFootY*Math.cos(mugElev)+mugFootR*Math.sin(mugElev));
const saucerX=182;
const mugReady={x:saucerX,y:mugTableY,pitch:0};
const mugLanded={x:168,y:mugTableY-29,pitch:0};
const cupFrames=[
  [26.83,saucerX,mugTableY,0],[27.16,253,412,-4],[27.64,354,343,-8],
  [27.95,354,343,-14],[28.17,320,354,-7],[28.49,208,368,0],
  [28.68,195,367,9],[29.10,saucerX,362,145],[29.44,saucerX,361,150],
  [29.70,173,381,100],[29.96,167,415,20],[30.13,168,432,0],
  [30.31,mugLanded.x,mugLanded.y,0]
];
function mugPose(t) {
  for(let i=1;i<cupFrames.length;i++) {
    const [at,x,y,pitch]=cupFrames[i];
    if(t>at) continue;
    const [before,x0,y0,pitch0]=cupFrames[i-1];
    const travel=smooth((t-before)/(at-before));
    return {x:lerp(x0,x,travel),y:lerp(y0,y,travel),pitch:lerp(pitch0,pitch,travel)};
  }
  return mugLanded;
}
function mugProjection(pose) {
  const projection=mugElev+pose.pitch*Math.PI/180;
  const cosine=Math.cos(projection), sine=Math.sin(projection);
  const local=(x,y,z)=>[x,-y*cosine+z*sine,y*sine+z*cosine];
  const world=(x,y,z)=>{
    const [px,py]=local(x,y,z);
    return [pose.x+px*mugScale,pose.y+py*mugScale];
  };
  return {local,world,cosine,sine};
}
function hull(points) {
  const order=points.toSorted((a,b)=>a[0]-b[0]||a[1]-b[1]);
  const turn=(a,b,c)=>(b[0]-a[0])*(c[1]-a[1])-(b[1]-a[1])*(c[0]-a[0]);
  const edges=sequence=>{
    const out=[];
    for(const point of sequence){
      while(out.length>=2&&turn(out.at(-2),out.at(-1),point)<=.001) out.pop();
      out.push(point);
    }
    return out.slice(0,-1);
  };
  return [...edges(order),...edges(order.toReversed())];
}
const coordinates=points=>points.map(([x,y])=>`${n(x)},${n(y)}`).join(' ');
const pair=([x,y])=>`${n(x)} ${n(y)}`;
function drawMug(pose,filled=true,factor=mugScale) {
  const {local,cosine,sine}=mugProjection(pose);
  const ring=(radius,y)=>Array.from({length:28},(_,index)=>{
    const theta=index*Math.PI*2/28;
    return local(radius*Math.cos(theta),y,radius*Math.sin(theta));
  });
  const a=ring(mugRimR,mugRimY), b=ring(mugFootR,mugFootY);
  const handlePath=`M${pair(local(-22,8,0))}
    C${pair(local(-48,16,0))} ${pair(local(-54,-10,0))} ${pair(local(-21,-14,0))}`;
  const silhouette=hull([...a,...b]);
  const zones=['#a74331','#b95139','#c15b3e','#c76244','#ce6948'];
  const strips=a.map((point,index)=>{
    const next=(index+1)%a.length;
    return {corners:[point,a[next],b[next],b[index]],light:Math.cos((index+.5)*Math.PI*2/a.length-.68)*.5+.5};
  }).sort((a,b)=>a.corners.reduce((sum,p)=>sum+p[2],0)-b.corners.reduce((sum,p)=>sum+p[2],0));
  const top=-mugRimY*cosine, bottom=-mugFootY*cosine;
  const opening=Math.abs(sine)*mugRimR;
  return move(pose.x,pose.y,scale(factor,factor,
    path(handlePath,'none',C.ink,11.3)+path(handlePath,'none','#ad5139',7.4)
    +path(`M${pair(local(-30,9,1))} Q${pair(local(-39,12,1))} ${pair(local(-42,6,1))}`,'none','#cc7253',1.8)
    +poly(coordinates(silhouette),C.coral,C.ink,2.85)
    +strips.map(({corners,light})=>poly(coordinates(corners),zones[Math.round(light*4)])).join('')
    +poly(coordinates(silhouette),'none',C.ink,2.85)
    +(sine<-.04?ellipse(0,bottom,mugFootR,Math.abs(sine)*mugFootR,'#9b4432',C.ink,2.25):'')
    +path(`M${pair(local(-9,6,22))} L${pair(local(-7,-17,17))}`,'none','#e2855a',2.2)
    +(sine>0
       ?ellipse(0,top,mugRimR,Math.max(1.05,opening),C.paper,C.ink,2.5)
          +ellipse(0,top+.15,mugRimR-4.1,Math.max(.43,opening-sine*4.5-1.0),filled?'#774731':'#b4845d')
          +(filled?'':path(`M-12 ${n(top+opening*.2)} Q0 ${n(top+opening*.88)} 12 ${n(top+opening*.2)}`,'none','#dfb67c',1.15))
       :path(`M-24 ${n(top)} Q0 ${n(top+2)} 24 ${n(top)}`,'none',C.ink,2))));
}
function coffeeCup(x,y,angle=0,factor=1,filled=true) {
  return drawMug({x,y,pitch:angle},filled,factor);
}
const mugWrist=[-57,0,4];
function gripFingers(pose,close) {
  const {local}=mugProjection(pose);
  const [wx,wy]=local(...mugWrist);
  const offset=(point)=>{
    const [x,y]=local(...point);
    return [mugScale*(x-wx),mugScale*(y-wy)];
  };
  const palmShape=[[-57,7,3],[-49,9,7],[-42,6,9],[-40,-2,11],[-42,-8,8],[-51,-10,5],[-58,-6,4]];
  const palmPoints=palmShape.map(offset);
  const palm=path(`M${pair(palmPoints[0])} Q${pair(palmPoints[1])} ${pair(palmPoints[2])}
   Q${pair(palmPoints[3])} ${pair(palmPoints[4])} Q${pair(palmPoints[5])} ${pair(palmPoints[6])}Z`,C.skin,C.ink,2.3);
  const digits=[
    {start:[-46,-5,9],open:[-34,-13,4],curl:[-41,-9,4],bend:[-39,-11,11],w:4.15},
    {start:[-43,-3,10],open:[-31,-8,1],curl:[-37,-8,4],bend:[-33,-10,11],w:4.55},
    {start:[-42,0,10],open:[-28,-3,3],curl:[-33,-5,3.8],bend:[-29,-5,10],w:5.0},
    {start:[-43,3,9],open:[-28,2,2],curl:[-32,2,2],bend:[-30,5,10],w:5.3},
    {start:[-49,6,8],open:[-38,15,4],curl:[-33,10,5],bend:[-40,11,11],w:6.1},
  ];
  const fingerPaths=digits.map(({start,open,curl,bend,w})=>{
    const end=open.map((value,i)=>lerp(value,curl[i],close));
    const joint=start.map((value,i)=>lerp((value+open[i])/2,bend[i],close));
    const d=`M${pair(offset(start))} Q${pair(offset(joint))} ${pair(offset(end))}`;
    return path(d,'none',C.ink,w+2.25)+path(d,'none',C.skin,w);
  }).join('');
  return palm+fingerPaths;
}
function coffeeHand(t,pose) {
  const reach=smooth((t-26.28)/.36);
  const close=smooth((t-26.55)/.27)*(1-smooth((t-30.38)/.23));
  const withdraw=smooth((t-30.40)/.19);
  const liftAway=smooth((t-30.52)/.29);
  const returnIn=smooth((t-30.81)/.26);
  const returnDown=smooth((t-31.04)/.28);
  const [contactX,contactY]=mugProjection(pose).world(...mugWrist);
  const wristX=lerp(lerp(266,contactX,reach)-9*withdraw,266,returnIn);
  const wristY=lerp(lerp(461,contactY,reach)-9*pulse(t,26.28,.36)-34*liftAway,461,returnDown);
  const elbowX=lerp(lerp(248,Math.max(157,Math.min(263,contactX+43)),reach)
     -7*pulse(t,28.6,.79),246,returnIn);
  const elbowY=lerp(lerp(447,lerp(437,417,clamp((447-contactY)/105)),reach),448,returnDown);
  const wristTurn=-74*returnIn+74*returnDown;
  let art=rot(wristTurn,0,0,gripFingers(pose,close));
  if(reach<.04||returnDown>.83){
    const support=typingHand(t,'near',[],.77);
    const blend=reach<.04?0:smooth((returnDown-.83)/.17);
    art=opacity(1-blend,art)+opacity(blend,scale(officeSeat.scale,officeSeat.scale,support[4]));
  }
  return armFromStage(wristX,wristY,art,elbowX,elbowY);
}
function hardenedCoffee(t) {
  const releaseAt=29.108, impactAt=29.435;
  if(t<releaseAt) return '';
  const [rimX,rimY]=mugProjection(mugPose(releaseAt)).world(0,mugRimY,0);
  const fall=clamp((t-releaseAt)/(impactAt-releaseAt));
  const settled=ease((t-impactAt)/.32);
  const rebound=5.1*pulse(t,impactAt,.19);
  const x=lerp(rimX,saucerX+1,fall)+4*settled;
  const y=lerp(rimY+5,484,fall**1.67)-rebound;
  return coffeeBlock(x,y,lerp(70,-7,fall)-7*settled,.72);
}
function coffeeScene(t,close=false) {
  const pose=mugPose(t);
  const appraise=smooth((t-27.95)/.22);
  const glare=smooth((t-30.60)/.52);
  const sip=pulse(t,27.54,.48);
  const rig=officeRig(t,{near:coffeeHand(t,pose),far:typingHand(t,'far',[],.92),
    mood:.62-.85*appraise-.37*glare,open:.47*sip,lean:-.22*sip,turn:.20+.70*glare,look:.6-1.05*glare,
    tilt:3*sip+7*appraise-10*glare,bounce:3*sip-3*pulse(t,29.415,.22)});
  const height=Math.max(0,mugTableY-pose.y);
  const jitter=1.5*Math.sin(t*91)*pulse(t,29.43,.22);
  const tableItems=opacity(.45-height*.0026,ellipse(pose.x+4,496,18+height*.09,4+height*.015,'#9b7955'))
    +saucer(saucerX,496+jitter)+hardenedCoffee(t)+drawMug(pose,t<29.108);
  if(close){
    const jolt=pulse(t,29.433,.27);
    const stage=rect(0,0,960,720,'#b4b597')+rect(0,0,960,720,'url(#dot)')
      +chair+legs+rig.body+deskLegs+deskTop+renderKeyboard(t)+rig.far+rig.nearSleeve+tableItems+rig.nearHand+deskApron;
    return rect(0,0,960,720,C.paper)
      +move(-118,-749,wrap('scale(2.62)',stage))
      +opacity(jolt,shockMarks(299,521,.77,C.red)+shockMarks(413,524,.66,C.red));
  }
  const room=office(t)+chair+legs+rig.body+deskLegs+deskTop+renderKeyboard(t)+rig.far+rig.nearSleeve+tableItems+rig.nearHand+deskApron
    +move(259,124,scale(.63,.63,threadPanel(25.28)));
  if(t>=30.66) return move(-118,-92,wrap('scale(1.41)',room));
  return room;
}
function endCard(t) {
  const elapsed=t-33.41;
  const e=ease(elapsed/.51);
  const s=ease((elapsed-.56)/.42);
  return rect(0,0,960,720,C.dark)
    + poly('0,0 393,0 960,637 960,720 0,720','#345249')
    + rect(0,0,960,720,'url(#shade)')
    + rect(54,53,852,614,'none',C.pale,2,8)
    + rect(63,62,834,596,'none',C.pale,1,7)
    + opacity(e,move(0,22*(1-e),
      label('Breans',484,379,189,{color:C.white,font:serif,italic:true})
      + path('M281 398 Q476 423 672 390','none',C.gold,4)))
    + opacity(s,label('GIVE YOUR AGENTS THE WORK',482,488,23,{color:C.paper,spacing:3.3}))
    + opacity(e,star(173,226,40,C.gold,-16)+star(214,191,15,C.pale,12)
      + star(794,405,41,C.gold,13)+star(754,447,17,C.pale,-9))
    + sparkle(t,33.5,173,226,C.paper)+sparkle(t,33.72,795,405,C.paper);
}

function dirt(frame) {
  let bits='';
  let seed=(frame+501)*49243;
  function rand() { seed=(Math.imul(seed,1664525)+1013904223)|0; return (seed>>>0)/4294967296; }
  for(let j=0;j<52;j++) {
    const x=rand()*960, y=rand()*720, r=rand(), wide=rand();
    bits+=opacity(rand()*.23,ellipse(x,y,.35+wide*1.55,.29+r*.65,j%3?C.ink:C.paper));
  }
  if(frame%53<3) bits+=opacity(.17,path('M827 -10 Q822 371 828 729','none',C.paper,1.1));
  if(frame%101<2) bits+=opacity(.21,path('M108 -5 L110 722','none',C.ink,.8));
  return bits;
}

const scene = {width: W, height: H, fps: FPS, duration: DURATION, background: '#f0dcb0'};
const detailedMotion=[[5.70,8.21],[10.45,12.88],[14.88,19.12],[21,23.33],[26.24,31.33]];
function hold(index) { const t=index/FPS; return detailedMotion.some(([s,e])=>t>=s&&t<e)?index:index-index%2; }
function frame(index) { return makeFrame(index); }
