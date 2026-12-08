
const DASH = "\u2014";
const LOADER_MS = 2800; /* keep in sync with the 2.8s loader animations in the CSS (cake / Sharingan loaders) */
const reduceMotion = !!(window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches);
const rankNames = [
  "Unranked",
  "Bronze I","Bronze II","Bronze III",
  "Silver I","Silver II","Silver III",
  "Gold I","Gold II","Gold III",
  "Platinum I","Platinum II","Platinum III",
  "Diamond I","Diamond II","Diamond III",
  "Champion I","Champion II","Champion III",
  "Grand Champion I","Grand Champion II","Grand Champion III",
  "Supersonic Legend"
];
const rankBadgeFiles = [
  "unranked.png",
  "B1.png","B2.png","B3.png",
  "S1.png","S2.png","S3.png",
  "G1.png","G2.png","G3.png",
  "P1.png","P2.png","P3.png",
  "D1.png","D2.png","D3.png",
  "C1.png","C2.png","C3.png",
  "GC1.png","GC2.png","GC3.png",
  "SSL.png"
];
const playlistNames = {10:"1v1 Duel",11:"2v2 Doubles",13:"3v3 Standard"};
const mainPlaylistIDs = [10,11,13];

/* ---------- Themes: Black & White (bw) plus two hidden themes ---------- */
const SESSION_UNLOCK_KEY = "rlUnlockedThemes";
const SESSION_THEME_KEY = "rlTheme";
const SECRET_THEMES = ["kaoruko","naruto"];
const THEME_COLORS = {bw:"#050505", kaoruko:"#e6d0d6", naruto:"#030303"};

function sessionGet(key) { try { return sessionStorage.getItem(key); } catch (_) { return null; } }
function sessionSet(key,value) { try { sessionStorage.setItem(key,value); } catch (_) {} }
function unlockedThemes() {
  const raw=sessionGet(SESSION_UNLOCK_KEY);
  const list=raw?raw.split(","):[];
  if(sessionGet("rlThemeUnlocked")==="1" && list.indexOf("kaoruko")<0) list.push("kaoruko");
  return list.filter(t=>SECRET_THEMES.indexOf(t)>=0);
}
function unlockTheme(name) {
  const list=unlockedThemes();
  if(list.indexOf(name)<0) list.push(name);
  sessionSet(SESSION_UNLOCK_KEY,list.join(","));
}
function isUnlocked(name) {
  const list=unlockedThemes();
  return name?list.indexOf(name)>=0:list.length>0;
}
function allUnlocked() { return unlockedThemes().length===SECRET_THEMES.length; }
function currentTheme() { return document.documentElement.getAttribute("data-theme")||"bw"; }

function updatePicker() {
  const current=currentTheme();
  document.querySelectorAll("[data-theme-choice]").forEach(btn=>{
    const name=btn.getAttribute("data-theme-choice");
    btn.hidden=name!=="bw" && !isUnlocked(name);
    btn.setAttribute("aria-pressed",name===current?"true":"false");
  });
  const more=document.getElementById("pickMore");
  if(more) more.hidden=allUnlocked();
}
function applyTheme(name) {
  const next=SECRET_THEMES.indexOf(name)>=0 && isUnlocked(name) ? name : "bw";
  document.documentElement.setAttribute("data-theme",next);
  sessionSet(SESSION_THEME_KEY,next);
  const meta=document.querySelector('meta[name="theme-color"]');
  if(meta) meta.setAttribute("content",THEME_COLORS[next]);
  updatePicker();
  syncEmbers();
}

/* ---------- Chakra particles (hidden dark theme only) ---------- */
const embersCanvas=document.getElementById("embers");
const embersCtx=embersCanvas.getContext("2d");
let chakra=[],embersRAF=0,embersLast=0,embersStop=null,ew=0,eh=0;
const chakraSprites={};
/* Glow is pre-rendered once per colour, so no per-frame shadowBlur. */
function chakraSprite(rgb) {
  if(chakraSprites[rgb]) return chakraSprites[rgb];
  const s=64,c=document.createElement("canvas");
  c.width=s; c.height=s;
  const x=c.getContext("2d"),g=x.createRadialGradient(s/2,s/2,0,s/2,s/2,s/2);
  g.addColorStop(0,"rgba("+rgb+",1)");
  g.addColorStop(.18,"rgba("+rgb+",.85)");
  g.addColorStop(.45,"rgba("+rgb+",.28)");
  g.addColorStop(1,"rgba("+rgb+",0)");
  x.fillStyle=g; x.fillRect(0,0,s,s);
  chakraSprites[rgb]=c;
  return c;
}
function sizeEmbers() {
  const dpr=Math.min(window.devicePixelRatio||1,1.5);
  ew=window.innerWidth; eh=window.innerHeight;
  embersCanvas.width=Math.round(ew*dpr); embersCanvas.height=Math.round(eh*dpr);
  embersCtx.setTransform(dpr,0,0,dpr,0,0);
}
/* Picks a new drift direction; the particle eases toward it, so turns are gentle. */
function chakraHeading(p) {
  const a=Math.random()*6.2832;
  p.tvx=Math.cos(a)*p.speed;
  p.tvy=Math.sin(a)*p.speed-p.speed*.35; /* slight upward bias */
  p.turn=2.5+Math.random()*5;
}
function newChakra() {
  const size=1.6+Math.random()*4.2; /* bigger = closer = faster */
  const p={x:Math.random()*ew,y:Math.random()*eh,vx:0,vy:0,size:size,speed:5+size*4,
    white:Math.random()<.32,life:Math.random()*8,span:7+Math.random()*9,turn:0,tvx:0,tvy:0};
  chakraHeading(p);
  p.vx=p.tvx; p.vy=p.tvy;
  return p;
}
function emberFrame(ts) {
  const dt=Math.min(.05,(ts-embersLast)/1000)||.016;
  embersLast=ts;
  embersCtx.clearRect(0,0,ew,eh);
  const red=chakraSprite("225,28,40"),white=chakraSprite("255,238,238");
  for(let i=0;i<chakra.length;i++) {
    const p=chakra[i];
    p.life+=dt; p.turn-=dt;
    if(p.life>=p.span) { chakra[i]=newChakra(); chakra[i].life=0; continue; }
    if(p.turn<=0) chakraHeading(p);
    const k=Math.min(1,dt*.7);
    p.vx+=(p.tvx-p.vx)*k; p.vy+=(p.tvy-p.vy)*k;
    p.x+=p.vx*dt; p.y+=p.vy*dt;
    if(p.x<-20) p.x=ew+20; else if(p.x>ew+20) p.x=-20;
    if(p.y<-20) p.y=eh+20; else if(p.y>eh+20) p.y=-20;
    embersCtx.globalAlpha=Math.sin(Math.PI*p.life/p.span)*(p.white?.55:.8); /* fade in, then out */
    const d=p.size*6;
    embersCtx.drawImage(p.white?white:red,p.x-d/2,p.y-d/2,d,d);
  }
  embersCtx.globalAlpha=1;
  embersRAF=requestAnimationFrame(emberFrame);
}
function syncEmbers() {
  const on=currentTheme()==="naruto" && !reduceMotion && !document.hidden;
  clearTimeout(embersStop);
  if(on) {
    embersCanvas.classList.add("on");
    if(!embersRAF) {
      sizeEmbers();
      chakra=[];
      const count=Math.round(Math.min(44,Math.max(22,ew/32)));
      for(let i=0;i<count;i++) chakra.push(newChakra());
      embersLast=performance.now();
      embersRAF=requestAnimationFrame(emberFrame);
    }
  } else if(embersRAF) {
    embersCanvas.classList.remove("on");
    embersStop=setTimeout(()=>{ cancelAnimationFrame(embersRAF); embersRAF=0; },900);
  }
}
document.addEventListener("visibilitychange",syncEmbers);
window.addEventListener("resize",()=>{ if(embersRAF) sizeEmbers(); });

/* ---------- Theme-switch effects: ninja scroll (Naruto) / pink ribbon (Kaoruko) ---------- */
function fxSetup() {
  const canvas=document.getElementById("fxCanvas");
  const ctx=canvas.getContext("2d");
  const dpr=Math.min(window.devicePixelRatio||1,1.5);
  const w=window.innerWidth,h=window.innerHeight;
  canvas.width=Math.round(w*dpr); canvas.height=Math.round(h*dpr);
  canvas.style.display="block";
  ctx.setTransform(dpr,0,0,dpr,0,0);
  ctx.lineJoin="round"; ctx.lineCap="round";
  return {canvas,ctx,w,h};
}
const clamp01=v=>Math.max(0,Math.min(1,v));
const easeOut=(u,p)=>1-Math.pow(1-clamp01(u),p||3);
const easeIn=(u,p)=>Math.pow(clamp01(u),p||3);
const easeInOut=u=>{u=clamp01(u);return u<.5?4*u*u*u:1-Math.pow(-2*u+2,3)/2;};

/* Generic runner: calls render(ctx,w,h,t,state) every frame, fires onPeak at SWAP ms. */
function runFx(render,SWAP,DUR,onPeak) {
  return new Promise(resolve=>{
    const {canvas,ctx,w,h}=fxSetup();
    const state={};
    let start=null,fired=false,finished=false;
    const finish=()=>{
      if(finished) return;
      finished=true;
      if(!fired) { fired=true; onPeak(); }
      canvas.style.display="none";
      ctx.clearRect(0,0,w,h);
      resolve();
    };
    setTimeout(finish,DUR+1500);
    function frame(ts) {
      if(finished) return;
      if(start===null) start=ts;
      const t=ts-start;
      ctx.clearRect(0,0,w,h);
      render(ctx,w,h,Math.min(t,DUR),state);
      if(!fired&&t>=SWAP) { fired=true; onPeak(); }
      if(t<DUR) requestAnimationFrame(frame); else finish();
    }
    requestAnimationFrame(frame);
  });
}

/* ===== Naruto: ninja-scroll transition =====
   Order: black fades in > scroll appears > unrolls (ink appears) > theme is applied while the
   scroll is fully open > wait until every theme transition has finished > scroll rolls up >
   black fades away. The theme is never changed after the scroll has gone. */
const SC_FADE_IN=350,SC_APPEAR=550,SC_UNROLL=2800,SC_HOLD=1500,SC_ROLLUP=1900,SC_FADE_OUT=500;
const SC_CY=345; /* vertical centre of the 400x690 parchment artwork */
const SC_INK="#0c0b0b",SC_RED="#9d1019";

function scrollArtMarkup() {
  let s="";
  const txt=(ch,x,y,size,fill,extra)=>'<text class="ink-fade" data-y="'+y+'" x="'+x+'" y="'+y+'" font-size="'+size+'" text-anchor="middle" fill="'+fill+'"'+(extra||"")+'>'+ch+'</text>';
  const brush=(d,w,color,y)=>'<path class="ink-stroke" data-y="'+y+'" pathLength="1" d="'+d+'" fill="none" stroke="'+color+'" stroke-width="'+w+'" stroke-linecap="round" stroke-linejoin="round"/>';
  const ring=(r,w,color)=>'<circle class="ink-stroke" data-y="345" pathLength="1" cx="200" cy="345" r="'+r+'" fill="none" stroke="'+color+'" stroke-width="'+w+'"/>';
  const star=(x,y)=>'<path class="ink-fade" data-y="'+y+'" transform="translate('+x+' '+y+') scale(.38)" fill="'+SC_INK+'" fill-rule="evenodd" d="M0 -40L9 -9L40 0L9 9L0 40L-9 9L-40 0L-9 -9ZM5 0A5 5 0 1 0 -5 0A5 5 0 1 0 5 0Z"/>';

  /* parchment: base, stains, grain, aged edges, shade where the paper meets the rollers */
  s+='<defs>'+
    '<linearGradient id="scBase" x1="0" x2="1" y1="0" y2="0"><stop offset="0" stop-color="#a99e88"/><stop offset=".07" stop-color="#d8d0bc"/><stop offset=".5" stop-color="#ebe5d5"/><stop offset=".93" stop-color="#d3cbb6"/><stop offset="1" stop-color="#a0957f"/></linearGradient>'+
    '<linearGradient id="scShade" x1="0" x2="0" y1="0" y2="1"><stop offset="0" stop-color="#000" stop-opacity=".42"/><stop offset=".07" stop-color="#000" stop-opacity=".1"/><stop offset=".12" stop-color="#000" stop-opacity="0"/><stop offset=".88" stop-color="#000" stop-opacity="0"/><stop offset=".93" stop-color="#000" stop-opacity=".1"/><stop offset="1" stop-color="#000" stop-opacity=".42"/></linearGradient>'+
    '<radialGradient id="scAge" cx=".5" cy=".5" r=".75"><stop offset=".55" stop-color="#3a2210" stop-opacity="0"/><stop offset="1" stop-color="#3a2210" stop-opacity=".38"/></radialGradient>'+
    '<filter id="scGrain" x="0" y="0" width="100%" height="100%" color-interpolation-filters="sRGB"><feTurbulence type="fractalNoise" baseFrequency=".85" numOctaves="3" seed="7"/><feColorMatrix values="0 0 0 0 .28  0 0 0 0 .22  0 0 0 0 .15  1.1 0 0 0 -.38"/></filter>'+
    '<filter id="scStain" x="0" y="0" width="100%" height="100%" color-interpolation-filters="sRGB"><feTurbulence type="fractalNoise" baseFrequency=".007 .012" numOctaves="3" seed="23"/><feColorMatrix values="0 0 0 0 .36  0 0 0 0 .25  0 0 0 0 .14  1.5 0 0 0 -.62"/></filter>'+
    '</defs>';
  s+='<rect width="400" height="690" fill="url(#scBase)"/>';
  s+='<rect width="400" height="690" filter="url(#scStain)" opacity=".55"/>';
  s+='<rect width="400" height="690" filter="url(#scGrain)" opacity=".7"/>';
  s+='<rect width="400" height="690" fill="url(#scAge)"/>';
  s+='<rect width="400" height="690" fill="url(#scShade)"/>';

  /* header: brush lines, red enso, shinobi */
  s+=brush("M62 40C140 33 262 46 338 38",5,SC_INK,40);
  s+=brush("M90 50C160 46 250 54 312 49",2,SC_INK,50);
  s+=brush("M243 71A58 58 0 1 0 256 99",5,SC_RED,112);
  s+=txt("\u5FCD",200,138,86,SC_INK);

  /* side columns: Rasengan (left), Hidden Leaf Village (right) */
  const left="\u87BA\u65CB\u4E38",right="\u6728\u30CE\u8449\u9690\u308C\u306E\u91CC";
  for(let i=0;i<left.length;i++) s+=txt(left.charAt(i),50,185+i*36,28,SC_INK);
  for(let i=0;i<right.length;i++) s+=txt(right.charAt(i),350,172+i*31,24,i===right.length-1?SC_RED:SC_INK);

  /* seal circle with the twelve zodiac characters and a leaf spiral */
  s+=ring(112,2.6,SC_INK)+ring(106,1.4,SC_RED)+ring(76,2,SC_INK)+ring(70,1.2,SC_RED);
  const zodiac="\u5B50\u4E11\u5BC5\u536F\u8FB0\u5DF3\u5348\u672A\u7533\u9149\u620C\u4EA5";
  for(let i=0;i<12;i++) {
    const a=i*Math.PI/6,x=200+91*Math.sin(a),y=345-91*Math.cos(a);
    s+=txt(zodiac.charAt(i),x.toFixed(1),y.toFixed(1),17,SC_INK,' dy=".35em" transform="rotate('+(i*30)+' '+x.toFixed(1)+' '+y.toFixed(1)+')"');
  }
  let d="";
  for(let t=0;t<=14.45;t+=.15) {
    const r=4+t*2.8;
    d+=(d?"L":"M")+(200+r*Math.cos(t)).toFixed(1)+" "+(345+r*Math.sin(t)).toFixed(1);
  }
  s+=brush(d,6,SC_INK,345);

  /* red hanko stamp (animated separately once the scroll is fully open) */
  s+='<g id="scHanko" style="transform-box:fill-box;transform-origin:center" opacity="0">'+
     '<rect x="168" y="508" width="64" height="64" rx="5" fill="'+SC_RED+'"/>'+
     '<rect x="173" y="513" width="54" height="54" rx="3" fill="none" stroke="#f3e7e1" stroke-width="1.6"/>'+
     '<text x="200" y="540" font-size="24" text-anchor="middle" fill="#f3e7e1">\u706B</text>'+
     '<text x="200" y="563" font-size="24" text-anchor="middle" fill="#f3e7e1">\u5F71</text></g>';

  /* footer: brush strokes, Shadow Clone Jutsu, shuriken, ink splatter */
  s+=brush("M58 600C130 588 270 612 342 596",6,SC_INK,600);
  s+=brush("M80 610C160 602 250 618 320 608",2,SC_INK,610);
  s+=txt("\u5F71\u5206\u8EAB\u306E\u8853",200,652,24,SC_INK,' letter-spacing="7"');
  s+=star(62,652)+star(338,652);
  const dots=[[132,96,2.2],[300,150,1.6],[96,300,1.8],[318,418,2.4],[150,488,1.5],[255,584,2],[48,420,1.6],[352,500,2]];
  for(let i=0;i<dots.length;i++) s+='<circle class="ink-fade" data-y="'+dots[i][1]+'" cx="'+dots[i][0]+'" cy="'+dots[i][1]+'" r="'+dots[i][2]+'" fill="'+SC_INK+'"/>';
  return s;
}

let scrollFx=null;
function buildScrollFx() {
  if(scrollFx) return scrollFx;
  const root=document.getElementById("scrollFx");
  const paper=root.querySelector(".scroll-paper");
  paper.innerHTML='<svg viewBox="0 0 400 690" xmlns="http://www.w3.org/2000/svg" focusable="false">'+scrollArtMarkup()+'</svg>';
  const marks=[];
  paper.querySelectorAll("[data-y]").forEach(el=>{
    /* d = how far from the scroll centre the mark sits (0..1); it inks in when the paper reaches it */
    const d=Math.min(.86,Math.abs(Number(el.getAttribute("data-y"))-SC_CY)/SC_CY);
    const stroke=el.classList.contains("ink-stroke");
    if(stroke) { el.style.strokeDasharray="1"; el.style.strokeDashoffset="1"; }
    el.style.opacity="0";
    marks.push({el:el,d:d,stroke:stroke,r:-1});
  });
  scrollFx={root:root,scroll:root.querySelector(".scroll"),paper:paper,glow:root.querySelector(".scroll-glow"),
    top:root.querySelector(".end-top"),bot:root.querySelector(".end-bot"),
    hanko:paper.querySelector("#scHanko"),marks:marks,paperH:0,stampT:null};
  return scrollFx;
}

/* p = 0 closed, 1 fully open. The scroll opens outward from the centre; the ink stays put on the paper. */
function renderScroll(fx,p,now) {
  const half=((1-p)*50).toFixed(3)+"%";
  fx.paper.style.clipPath="inset("+half+" 0 "+half+" 0)";
  const off=(1-p)*fx.paperH/2;
  fx.top.style.transform="translate3d(0,"+off.toFixed(2)+"px,0)";
  fx.bot.style.transform="translate3d(0,"+(-off).toFixed(2)+"px,0)";
  fx.glow.style.opacity=(.2+.8*p).toFixed(3);
  for(let i=0;i<fx.marks.length;i++) {
    const m=fx.marks[i],r=Math.round(clamp01((p-m.d)/.14)*200)/200;
    if(r===m.r) continue;
    m.r=r;
    if(m.stroke) { m.el.style.strokeDashoffset=String(1-r); m.el.style.opacity=String(Math.min(1,r*4)); }
    else m.el.style.opacity=String(r);
  }
  const s=fx.stampT===null?0:clamp01((now-fx.stampT)/380);
  fx.hanko.style.opacity=String(s);
  fx.hanko.style.transform="scale("+(1.3-.3*easeOut(s,3)).toFixed(3)+")";
}
function tween(ms,fn) {
  return new Promise(resolve=>{
    let start=null;
    function step(ts) {
      if(start===null) start=ts;
      const u=clamp01((ts-start)/ms);
      fn(u,ts);
      if(u<1) requestAnimationFrame(step); else resolve();
    }
    requestAnimationFrame(step);
  });
}
/* Resolves once the freshly applied theme has really finished: two frames, all CSS transitions
   (the palette animates for 800 ms), artwork decoded, fonts ready. 3 s safety cap. */
function themeSettled() {
  return new Promise(resolve=>{
    let done=false;
    const fin=()=>{ if(!done) { done=true; resolve(); } };
    setTimeout(fin,3000);
    requestAnimationFrame(()=>requestAnimationFrame(async()=>{
      try {
        const waits=[];
        document.querySelectorAll(".peak-art-naruto").forEach(img=>{ if(img.decode) waits.push(img.decode().catch(()=>{})); });
        if(document.getAnimations && typeof CSSTransition!=="undefined") {
          document.getAnimations().forEach(a=>{ if(a instanceof CSSTransition) waits.push(a.finished.catch(()=>{})); });
        }
        if(document.fonts && document.fonts.ready) waits.push(document.fonts.ready);
        await Promise.all(waits);
      } catch (_) {}
      setTimeout(fin,120);
    }));
  });
}
async function playScroll(onPeak) {
  const fx=buildScrollFx();
  let applied=false;
  const apply=()=>{ if(!applied) { applied=true; onPeak(); } };

  try {
    fx.stampT=null;
    fx.root.style.display="flex";
    fx.root.style.opacity="0";
    fx.scroll.style.opacity="0";
    fx.paperH=fx.paper.offsetHeight;
    renderScroll(fx,0,performance.now());
    await tween(SC_FADE_IN,u=>{ fx.root.style.opacity=String(u); });
    await tween(SC_APPEAR,u=>{
      const e=easeOut(u,2);
      fx.scroll.style.opacity=String(e);
      fx.scroll.style.transform="scale("+(.94+.06*e).toFixed(3)+")";
    });
    await tween(SC_UNROLL,(u,ts)=>renderScroll(fx,easeInOut(u),ts));
    fx.stampT=performance.now();
    apply(); /* theme is applied underneath the fully open scroll */
    await Promise.all([tween(SC_HOLD,(u,ts)=>renderScroll(fx,1,ts)),themeSettled()]);
    await tween(SC_ROLLUP,(u,ts)=>renderScroll(fx,1-easeInOut(u),ts));
    await tween(SC_FADE_OUT,u=>{ fx.root.style.opacity=String(1-u); });
  } finally {
    apply(); /* only reached early if something threw */
    fx.root.style.display="none";
    fx.root.style.opacity="0";
    fx.scroll.style.transform="";
  }
}

/* ===== Kaoruko: pink ribbon circles the cake, then wipes into the site ===== */
const fxCake=new Image();
fxCake.src="/assets/loader-cake.png";
const RB_HEAD=1600,RB_RETRACT=2050,RB_EXPAND=2700,RB_DUR=3500,RB_SPLIT=.6;
function ribbonGeom(w,h) {
  const m=Math.min(w,h);
  return {cx:w/2,cy:h/2,R:m*.25,R0:Math.hypot(w,h)*.64,W:Math.max(18,Math.min(42,m*.05)),A:m*.07,th0:Math.PI,
    maxR:Math.hypot(w,h)/2+60};
}
function ribbonPoint(g,s,t,scale) {
  const th=g.th0+s*5*Math.PI;
  let r=g.R;
  if(s<RB_SPLIT) {
    const u=1-s/RB_SPLIT;
    r=g.R+(g.R0-g.R)*Math.pow(u,1.8)+g.A*Math.pow(u,1.1)*Math.sin(s*30-t*.005);
  }
  r*=scale;
  return [g.cx+Math.cos(th)*r,g.cy+Math.sin(th)*r];
}
function drawRibbon(ctx,g,sa,sb,t,scale,taperHead,taperTail) {
  if(sb-sa<.004) return;
  const N=Math.max(8,Math.ceil(300*(sb-sa))),pts=[];
  for(let i=0;i<=N;i++) {
    const s=sa+(sb-sa)*i/N,e=.002;
    const p=ribbonPoint(g,s,t,scale);
    const p1=ribbonPoint(g,Math.max(0,s-e),t,scale),p2=ribbonPoint(g,Math.min(1,s+e),t,scale);
    let nx=-(p2[1]-p1[1]),ny=p2[0]-p1[0];
    const nl=Math.hypot(nx,ny)||1; nx/=nl; ny/=nl;
    const tw=s*5*Math.PI+t*.0035,cs=Math.cos(tw);
    let k=.38+.62*Math.abs(cs);
    if(taperHead) k*=clamp01((sb-s)/.05);
    if(taperTail) k*=clamp01((s-sa)/.05);
    const hw=g.W/2*k;
    pts.push({x:p[0],y:p[1],lx:p[0]+nx*hw,ly:p[1]+ny*hw,rx:p[0]-nx*hw,ry:p[1]-ny*hw,front:cs>0,f:Math.abs(cs)});
  }
  for(let i=0;i<N;i++) {
    const a=pts[i],b=pts[i+1],f=(a.f+b.f)/2;
    const col=a.front?"rgb(255,"+Math.round(150+f*62)+","+Math.round(186+f*46)+")"
                     :"rgb(212,"+Math.round(80+f*34)+","+Math.round(118+f*26)+")";
    ctx.beginPath();
    ctx.moveTo(a.lx,a.ly); ctx.lineTo(b.lx,b.ly); ctx.lineTo(b.rx,b.ry); ctx.lineTo(a.rx,a.ry); ctx.closePath();
    ctx.fillStyle=col; ctx.fill();
    ctx.lineWidth=1; ctx.strokeStyle=col; ctx.stroke();
  }
  ctx.lineWidth=1.4; ctx.strokeStyle="rgba(150,50,80,.75)";
  for(const side of ["l","r"]) {
    ctx.beginPath();
    pts.forEach((p,i)=>{ const x=p[side+"x"],y=p[side+"y"]; if(i) ctx.lineTo(x,y); else ctx.moveTo(x,y); });
    ctx.stroke();
  }
}
function drawCakeIcon(ctx,g,t,a,scale) {
  if(a<=0) return;
  const r=g.R-g.W*.55;
  ctx.save(); ctx.globalAlpha=a;
  ctx.translate(g.cx,g.cy+Math.sin(t*.003)*4); ctx.scale(scale,scale);
  const bg=ctx.createRadialGradient(0,-r*.2,r*.1,0,0,r);
  bg.addColorStop(0,"#fff1f5"); bg.addColorStop(1,"#f6c9d7");
  ctx.fillStyle=bg; ctx.beginPath(); ctx.arc(0,0,r,0,6.2832); ctx.fill();
  if(fxCake.complete&&fxCake.naturalWidth) {
    const iw=r*1.45,ih=iw*fxCake.naturalHeight/fxCake.naturalWidth;
    ctx.drawImage(fxCake,-iw/2,-ih/2,iw,ih);
  }
  ctx.restore();
}
function renderRibbon(ctx,w,h,t,st) {
  const g=ribbonGeom(w,h);
  const head=easeOut(t/RB_HEAD,2.2);
  const tail=RB_SPLIT*easeInOut((t-RB_HEAD)/(RB_RETRACT-RB_HEAD));
  const exp=t<RB_EXPAND?easeIn((t-RB_RETRACT)/(RB_EXPAND-RB_RETRACT),2.6):1;
  const rev=easeInOut((t-RB_EXPAND)/(RB_DUR-RB_EXPAND));
  const ringR=g.R+(g.maxR-g.R)*exp;
  const wash=.5*easeOut(t/900,2)*(1-easeIn((t-RB_RETRACT)/300,1));

  if(t<RB_EXPAND) {
    ctx.fillStyle="rgba(44,14,26,"+Math.max(0,wash).toFixed(3)+")";
    ctx.fillRect(0,0,w,h);
  }
  const cakeA=clamp01((head-.35)/.3)*(1-clamp01((t-RB_EXPAND+120)/260));
  if(t>=RB_RETRACT&&t<RB_EXPAND) {
    /* the ring becomes a pink disc that swallows the screen */
    const grd=ctx.createRadialGradient(g.cx,g.cy,0,g.cx,g.cy,ringR);
    grd.addColorStop(0,"#fde6ed"); grd.addColorStop(1,"#f2bccd");
    ctx.fillStyle=grd; ctx.beginPath(); ctx.arc(g.cx,g.cy,ringR,0,6.2832); ctx.fill();
  }
  if(t>=RB_EXPAND) {
    /* full pink screen with a growing hole that reveals the new theme */
    const hole=g.R*.2+(g.maxR-g.R*.2)*rev;
    ctx.fillStyle="#f2bccd"; ctx.fillRect(0,0,w,h);
    ctx.globalCompositeOperation="destination-out";
    ctx.beginPath(); ctx.arc(g.cx,g.cy,hole,0,6.2832); ctx.fill();
    ctx.globalCompositeOperation="source-over";
    if(rev<.98) drawRibbon(ctx,g,RB_SPLIT,1,t,hole/g.R,false,false);
    return;
  }
  const iconScale=t<RB_RETRACT?.82+.18*easeOut((head-.35)/.4,3):1+.04*exp;
  drawCakeIcon(ctx,g,t,cakeA,iconScale);
  if(t<RB_RETRACT) drawRibbon(ctx,g,tail,head,t,1,head<.999,tail>.002);
  else drawRibbon(ctx,g,RB_SPLIT,1,t,ringR/g.R,false,false);
}
function playRibbon(onPeak) { return runFx(renderRibbon,RB_EXPAND,RB_DUR,onPeak); }
let fxBusy=false;
function switchTheme(name) {
  if(name===currentTheme()||fxBusy) return;
  if(reduceMotion || SECRET_THEMES.indexOf(name)<0) { applyTheme(name); return; }
  fxBusy=true;
  const effect=name==="naruto"?playScroll:playRibbon;
  effect(()=>applyTheme(name)).then(()=>{ fxBusy=false; },()=>{ fxBusy=false; });
}

/* ---------- Theme popup ---------- */
const themeModal=document.getElementById("themeModal");
const unlockView=document.getElementById("unlockView");
const pickView=document.getElementById("pickView");
const unlockForm=document.getElementById("unlockForm");
const secretKey=document.getElementById("secretKey");
const unlockMessage=document.getElementById("unlockMessage");
const unlockSubmit=document.getElementById("unlockSubmit");
let lastFocus=null;

function showUnlockMessage(text,ok) {
  unlockMessage.textContent=text;
  unlockMessage.classList.toggle("ok",!!ok);
  unlockMessage.hidden=false;
  if(!ok && !reduceMotion) {
    secretKey.classList.remove("shake");
    void secretKey.offsetWidth;
    secretKey.classList.add("shake");
  }
}
function showThemeView(view) {
  unlockView.hidden=view!=="unlock";
  pickView.hidden=view!=="pick";
  unlockMessage.hidden=true;
  secretKey.value="";
  if(view==="pick") updatePicker();
  setTimeout(()=>{
    const target=view==="pick"?pickView.querySelector("[data-theme-choice]:not([hidden])"):secretKey;
    if(target) target.focus();
  },60);
}
function openThemeModal() {
  lastFocus=document.activeElement;
  themeModal.classList.add("open");
  themeModal.setAttribute("aria-hidden","false");
  document.body.classList.add("modal-open");
  showThemeView(isUnlocked()?"pick":"unlock");
}
function closeThemeModal() {
  themeModal.classList.remove("open");
  themeModal.setAttribute("aria-hidden","true");
  document.body.classList.remove("modal-open");
  secretKey.value="";
  if(lastFocus && lastFocus.focus) lastFocus.focus();
}
function setUnlockBusy(busy) {
  unlockSubmit.disabled=busy;
  unlockSubmit.textContent=busy?"Checking...":"Unlock";
}
async function submitSecret(event) {
  event.preventDefault();
  const code=secretKey.value.trim();
  if(!code) { showUnlockMessage("Enter the secret key.",false); return; }
  setUnlockBusy(true);
  try {
    const response=await fetch("/unlock-theme",{
      method:"POST",
      headers:{"Content-Type":"application/json"},
      body:JSON.stringify({code:code}),
      cache:"no-store"
    });
    if(response.ok) {
      let data={};
      try { data=await response.json(); } catch (_) {}
      const theme=SECRET_THEMES.indexOf(data.theme)>=0?data.theme:"kaoruko";
      unlockTheme(theme);
      closeThemeModal();
      switchTheme(theme);
      return;
    }
    let message="Incorrect secret key. Please try again.";
    if(response.status===429) {
      const seconds=Number(response.headers.get("Retry-After"))||60;
      message="Too many attempts. Try again in "+Math.max(1,Math.ceil(seconds/60))+" min.";
    } else if(response.status===503) {
      message="Theme unlocking is not configured on the server.";
    } else if(response.status!==401) {
      message="Could not verify the key (HTTP "+response.status+").";
    }
    showUnlockMessage(message,false);
    secretKey.select();
  } catch (_) {
    showUnlockMessage("Could not reach the server. Check your connection.",false);
  } finally {
    setUnlockBusy(false);
  }
}
function modalFocusables() {
  const view=unlockView.hidden?pickView:unlockView;
  return Array.prototype.slice.call(view.querySelectorAll("button,input")).filter(el=>!el.disabled&&el.offsetParent!==null);
}
function initAppearance() {
  try { localStorage.removeItem("rlStatsAppearance"); } catch (_) {}
  applyTheme(currentTheme());

  document.getElementById("themeToggle").addEventListener("click",openThemeModal);
  document.getElementById("unlockCancel").addEventListener("click",()=>{
    if(isUnlocked()) showThemeView("pick"); else closeThemeModal();
  });
  document.getElementById("pickMore").addEventListener("click",()=>showThemeView("unlock"));
  document.getElementById("pickClose").addEventListener("click",closeThemeModal);
  unlockForm.addEventListener("submit",submitSecret);
  document.querySelectorAll("[data-theme-choice]").forEach(btn=>{
    btn.addEventListener("click",()=>{
      const name=btn.getAttribute("data-theme-choice");
      closeThemeModal();
      switchTheme(name);
    });
  });
  themeModal.addEventListener("mousedown",e=>{ if(e.target===themeModal) closeThemeModal(); });
  themeModal.addEventListener("keydown",e=>{
    if(e.key==="Escape") { e.preventDefault(); closeThemeModal(); return; }
    if(e.key!=="Tab") return;
    const items=modalFocusables();
    if(!items.length) return;
    const first=items[0],last=items[items.length-1];
    if(e.shiftKey && document.activeElement===first) { e.preventDefault(); last.focus(); }
    else if(!e.shiftKey && document.activeElement===last) { e.preventDefault(); first.focus(); }
  });
}

/* ---------- Socials popup ---------- */
const DISCORD_USER="kui1._";
const socialModal=document.getElementById("socialModal");
const discordSub=document.getElementById("discordSub");
let lastSocialFocus=null;
let discordTimer=null;
function openSocialModal() {
  lastSocialFocus=document.activeElement;
  socialModal.classList.add("open");
  socialModal.setAttribute("aria-hidden","false");
  document.body.classList.add("modal-open");
  setTimeout(()=>document.getElementById("socialClose").focus(),60);
}
function closeSocialModal() {
  socialModal.classList.remove("open");
  socialModal.setAttribute("aria-hidden","true");
  document.body.classList.remove("modal-open");
  if(lastSocialFocus && lastSocialFocus.focus) lastSocialFocus.focus();
}
async function copyText(text) {
  try {
    if(navigator.clipboard && window.isSecureContext) { await navigator.clipboard.writeText(text); return true; }
  } catch (_) {}
  try {
    const box=document.createElement("textarea");
    box.value=text; box.setAttribute("readonly",""); box.style.position="fixed"; box.style.opacity="0";
    document.body.appendChild(box); box.select();
    const ok=document.execCommand("copy");
    document.body.removeChild(box);
    return ok;
  } catch (_) { return false; }
}
function initSocials() {
  document.getElementById("socialToggle").addEventListener("click",openSocialModal);
  document.getElementById("socialClose").addEventListener("click",closeSocialModal);
  socialModal.addEventListener("mousedown",e=>{ if(e.target===socialModal) closeSocialModal(); });
  socialModal.addEventListener("keydown",e=>{
    if(e.key==="Escape") { e.preventDefault(); closeSocialModal(); return; }
    if(e.key!=="Tab") return;
    const items=Array.prototype.slice.call(socialModal.querySelectorAll("a,button"));
    const first=items[0],last=items[items.length-1];
    if(e.shiftKey && document.activeElement===first) { e.preventDefault(); last.focus(); }
    else if(!e.shiftKey && document.activeElement===last) { e.preventDefault(); first.focus(); }
  });
  document.getElementById("discordCopy").addEventListener("click",async()=>{
    const ok=await copyText(DISCORD_USER);
    discordSub.textContent=ok?"Copied "+DISCORD_USER+" \u2713":DISCORD_USER+" (copy it manually)";
    clearTimeout(discordTimer);
    discordTimer=setTimeout(()=>{ discordSub.textContent=DISCORD_USER+" \u00b7 tap to copy"; },2200);
  });
}

/* ---------- Formatting helpers ---------- */
function getNumber(value) {
  const n=Number(value);
  return Number.isFinite(n)?n:0;
}
function formatNumber(value) { return getNumber(value).toLocaleString(); }
function formatStreak(value) {
  const n=getNumber(value);
  return n>0?"+"+n:String(n);
}
function rankName(tier) {
  const t=Number(tier);
  return Number.isInteger(t)&&t>=0&&t<rankNames.length?rankNames[t]:"Unknown rank";
}
function rankBadgeURL(tier) {
  const t=Number(tier);
  return Number.isInteger(t)&&t>=0&&t<rankBadgeFiles.length
    ?"/badges/"+rankBadgeFiles[t]:"/badges/unranked.png";
}
function createElement(tag,className,text) {
  const node=document.createElement(tag);
  if(className) node.className=className;
  if(text!==undefined) node.textContent=String(text);
  return node;
}
function rankBadgeImage(tier,className) {
  const img=document.createElement("img");
  img.className=className||"";
  img.alt=rankName(tier)+" rank badge";
  img.src=rankBadgeURL(tier);
  img.loading="lazy";
  img.decoding="async";
  img.onerror=function() {
    this.onerror=null;
    this.style.display="none";
    this.parentNode.appendChild(createElement("span","badge-fallback","Badge unavailable"));
  };
  return img;
}
function divisionName(skill) {

  const tier=Number(skill.Tier),division=Number(skill.Division);
  if(tier===0||tier===22) return "";
  return Number.isInteger(division)&&division>=0&&division<4
    ?"Division "+["I","II","III","IV"][division]:"";
}
function peakDivisionName(peak) {
  const tier=Number(peak.tier),division=Number(peak.division);
  if(tier===0||tier===22) return "";
  return Number.isInteger(division)&&division>=0&&division<4
    ?"Division "+["I","II","III","IV"][division]:"";
}
function displayMMR(skill) {
  const mmr=Number(skill.MMR);
  return Number.isFinite(mmr)?Math.round(mmr*20+100).toLocaleString():DASH;
}
function displayPeakMMR(peak) {
  const mmr=Number(peak.peak_mmr);
  return Number.isFinite(mmr)?Math.round(mmr).toLocaleString():DASH;
}
function playlistName(id) { return playlistNames[Number(id)]||"Competitive mode"; }
function makeStat(label,value) {
  const wrapper=createElement("div");
  wrapper.appendChild(createElement("div","stat-label",label));
  wrapper.appendChild(createElement("div","stat-value",value));
  return wrapper;
}
function getRankScore(skill) {
  return getNumber(skill.Tier)*1000000+getNumber(skill.Division)*10000+getNumber(skill.MMR);
}
function getPeakScore(peak) {
  return getNumber(peak.tier)*1000000+getNumber(peak.division)*10000+getNumber(peak.peak_mmr);
}
/* Cards get a staggered entrance; re-rendered cards after the reveal skip it. */
function prepareCard(card,index) {
  card.classList.add("reveal-item");
  card.style.setProperty("--i",String(5+index));
  if(document.body.classList.contains("revealed")) card.classList.add("no-enter");
}
function makeModeCard(skill,index) {
  const card=createElement("article","card mode-card");
  prepareCard(card,index);
  const top=createElement("div","mode-top");
  const icon=createElement("div","mode-emblem");
  icon.appendChild(rankBadgeImage(Number(skill.Tier)));
  const details=createElement("div");
  details.appendChild(createElement("div","mode-name",playlistName(skill.Playlist)));
  details.appendChild(createElement("div","mode-rank",rankName(skill.Tier)));
  const division=divisionName(skill);
  if(division) details.appendChild(createElement("div","mode-division",division));
  top.appendChild(icon); top.appendChild(details); card.appendChild(top);

  const mmr=createElement("div","mode-mmr");
  mmr.appendChild(document.createTextNode(displayMMR(skill)+" "));
  mmr.appendChild(createElement("small","","MMR"));
  card.appendChild(mmr);

  const stats=createElement("div","mode-stats");
  stats.appendChild(makeStat("Matches played",formatNumber(skill.MatchesPlayed)));
  stats.appendChild(makeStat("Win streak",formatStreak(skill.WinStreak)));
  card.appendChild(stats);
  return card;
}
function makeUnavailableCard(name,index) {
  const card=createElement("article","card mode-card");
  prepareCard(card,index);
  const top=createElement("div","mode-top");
  const emblem=createElement("div","mode-emblem");
  emblem.appendChild(rankBadgeImage(0));
  const details=createElement("div");
  details.appendChild(createElement("div","mode-name",name));
  details.appendChild(createElement("div","mode-rank","Unavailable"));
  details.appendChild(createElement("div","mode-division","No playlist data returned"));
  top.appendChild(emblem); top.appendChild(details); card.appendChild(top);
  card.appendChild(createElement("div","unavailable","Try refreshing the statistics."));
  return card;
}
function formatRecordedDate(value) {
  if(!value) return "Date unavailable";
  const date=new Date(value);
  return Number.isNaN(date.getTime())?"Date unavailable":date.toLocaleDateString(undefined,{
    year:"numeric",month:"long",day:"numeric"
  });
}
function updateFeatured(peak,currentSkill) {
  document.getElementById("peakMode").textContent=playlistName(peak.playlist_id);
  document.getElementById("peakRank").textContent=rankName(peak.tier);
  document.getElementById("peakDivision").textContent=peakDivisionName(peak);
  document.getElementById("peakMMR").textContent=displayPeakMMR(peak);
  document.getElementById("peakRecord").textContent=
    (peak.season||"Season unknown")+" \u00b7 First recorded "+formatRecordedDate(peak.first_recorded_at);
  document.getElementById("peakMatches").textContent=currentSkill?formatNumber(currentSkill.MatchesPlayed):DASH;
  document.getElementById("peakStreak").textContent=currentSkill?formatStreak(currentSkill.WinStreak):DASH;
  document.getElementById("peakEmblem").replaceChildren(rankBadgeImage(Number(peak.tier)));
}
function updateFeaturedFallback(skills) {
  const ranked=skills.filter(s=>Number(s.Tier)>0).sort((a,b)=>getRankScore(b)-getRankScore(a));
  const skill=ranked[0]||skills[0];
  if(!skill) {
    document.getElementById("peakMode").textContent="No rank data";
    document.getElementById("peakRank").textContent="Unavailable";
    document.getElementById("peakDivision").textContent="";
    document.getElementById("peakMMR").textContent=DASH;
    document.getElementById("peakRecord").textContent="No historical record is available yet.";
    document.getElementById("peakMatches").textContent=DASH;
    document.getElementById("peakStreak").textContent=DASH;
    document.getElementById("peakEmblem").replaceChildren(rankBadgeImage(0));
}
  document.getElementById("peakMode").textContent=playlistName(skill.Playlist);
  document.getElementById("peakRank").textContent=rankName(skill.Tier);
  document.getElementById("peakDivision").textContent=divisionName(skill);
  document.getElementById("peakMMR").textContent=displayMMR(skill);
  document.getElementById("peakRecord").textContent="Historical record not available. Showing current rank.";
  document.getElementById("peakMatches").textContent=formatNumber(skill.MatchesPlayed);
  document.getElementById("peakStreak").textContent=formatStreak(skill.WinStreak);
  document.getElementById("peakEmblem").replaceChildren(rankBadgeImage(Number(skill.Tier)));
}
function updateRewards(data) {
  const levels=data&&data.RewardLevels;
  document.getElementById("rewardLevel").textContent=
    levels&&levels.SeasonLevel!==undefined?formatNumber(levels.SeasonLevel):DASH;
  document.getElementById("rewardWins").textContent=
    levels&&levels.SeasonLevelWins!==undefined?formatNumber(levels.SeasonLevelWins):DASH;
}
function renderSkills(skills,data) {
  const mainModes=document.getElementById("mainModes");
  mainModes.replaceChildren();

  const sorted=skills.slice().sort((a,b)=>Number(a.Playlist)-Number(b.Playlist));
  const byPlaylist=new Map();
  sorted.forEach(skill=>byPlaylist.set(Number(skill.Playlist),skill));

  mainPlaylistIDs.forEach((id,index)=>{
    const skill=byPlaylist.get(id);
    mainModes.appendChild(skill?makeModeCard(skill,index):makeUnavailableCard(playlistName(id),index));
  });

  const peaks=Array.isArray(data.HistoricalPeaks)?data.HistoricalPeaks:[];
  const validPeaks=peaks.filter(peak=>
    [10,11,13].includes(Number(peak.playlist_id))&&Number(peak.tier)>0
  );
  if(validPeaks.length) {
    validPeaks.sort((a,b)=>getPeakScore(b)-getPeakScore(a));
    const best=validPeaks[0];
    updateFeatured(best,byPlaylist.get(Number(best.playlist_id)));
  } else {
    updateFeaturedFallback(sorted);
  }
  updateRewards(data);
}

/* ===== Katana awakening loader (Black & White theme only) =====
   The sword is one rigid body (blade + handle) that pivots around the hand grip, plus a separate
   sheath group. JavaScript places the grip on screen (x, y), the sword's angle and a zoom factor
   (pose), so the same pose function drives the sword, the slash trail, the motion blur and the aura.
     0.0s  black screen
     0.3s  dark smoke with soft white and purple wisps drifts in
     1.0s  katana (sheathed) fades in at a diagonal tilt (about 30 degrees) in the centre
     1.8s  a violet glow runs from the handle up to the tip
     2.8s  iai draw: the hand pulls the handle back while the sheath slides forward and drops away;
           the blade emerges from the sheath mouth with a travelling glint
     3.5s  metallic shine sweeps along the blade; the aura and sparkles react to the sword's speed
     4.5s  intro finished -> the sword idles (gentle sway) until the page and the first stats request are ready
     then  wind-up (sword chambers back), swing (the whole sword rotates through a wide arc, motion blur
           and a trail that follows the real blade path), the trail dissolves into white / violet
           particles, the smoke is blown apart, the black screen parts along the cut and the site appears.
   Reduced motion: a static, fully drawn katana is shown briefly, then the loader fades out. */
const katana=(function() {
  const none={active:false,introDone:Promise.resolve(),finish:function(cb) { if(cb) cb(); return Promise.resolve(); }};
  if(currentTheme()!=="bw") return none;

  const $=function(id) { return document.getElementById(id); };
  const loader=$("loadingScreen"),wrap=$("kWrap"),glow=$("kGlow"),smokeCv=$("kSmoke"),fxCv=$("kFx"),
    topHalf=$("kTop"),botHalf=$("kBot"),sayaG=$("kSaya"),
    litH=$("kLitH"),enH=$("kEnH"),litS=$("kLitS"),enS=$("kEnS"),litB=$("kLitB"),enB=$("kEnB"),
    shineR=$("kShine"),glintR=$("kGlint"),edge=$("kEdge"),tip=$("kTip");
  const text=loader?loader.querySelector(".loader-text"):null;
  if(!loader||!wrap||!glow||!smokeCv||!fxCv||!topHalf||!botHalf||!sayaG||!litH||!enH||!litS||!enS||!litB||!enB||!shineR||!glintR||!edge||!tip) return none;
  const sx=smokeCv.getContext("2d"),fx=fxCv.getContext("2d");
  if(!sx||!fx) return none;

  /* sword geometry: SVG units, viewBox 100 x 870. The pivot is the hand grip on the handle. */
  const DEG=Math.PI/180,PX=50,PY=700,VBH=870,BLADE=562;
  const FADE_IN=1000,ENERGY=1800,UNSHEATH=2800,SHINE=3500,INTRO_END=4500;
  const TILT=30,DRAW_BACK=150,SHEATH_TRAVEL=620;
  /* slash: wind-up, swing, follow-through (ms after the slash starts) */
  const WIND_MS=240,SWING_MS=125,FOLLOW_MS=190,SW_S=WIND_MS,SW_E=WIND_MS+SWING_MS;
  const OPEN_AT=SW_E,OPEN_MS=490,TRAIL_MS=155;
  const BLADE_POLY=[[41,582],[41,130],[44,78],[56,20],[59,34],[59,582]];

  let W=0,H=0,smW=0,smH=0,KH=600,S0=KH/VBH,wrapW=KH*.115;
  let t0=null,last=0,raf=0,stopped=false,failed=false,staticMode=false;
  let introReached=false,slashReq=false,slashT=null,revealed=false,burst=false,burst2=false,sNs=0;
  let onReveal=null,resolveIntro=null,resolveDone=null;
  let puffs=[],parts=[],darkSp=[],whiteSp=[],purpleSp=[],glowSp={},sw=null;
  const api={active:true,
    introDone:new Promise(function(r) { resolveIntro=r; }),
    finish:function(cb) {
      onReveal=cb;
      if(failed||staticMode) { if(!revealed) { revealed=true; if(cb) cb(); } return Promise.resolve(); }
      slashReq=true;
      return new Promise(function(r) { resolveDone=r; });
    }};
  const lerp=function(a,b,u) { return a+(b-a)*u; };

  /* ----- smoke sprites and puffs ----- */
  function puffSprite(rgb,seed) {
    const s=160,c=document.createElement("canvas");
    c.width=s; c.height=s;
    const x=c.getContext("2d");
    let r=seed;
    const rnd=function() { r=(r*16807)%2147483647; return r/2147483647; };
    for(let i=0;i<9;i++) {
      const bx=s/2+(rnd()-.5)*s*.46,by=s/2+(rnd()-.5)*s*.4,br=s*(.16+rnd()*.14);
      const g=x.createRadialGradient(bx,by,0,bx,by,br);
      g.addColorStop(0,"rgba("+rgb+",.42)");
      g.addColorStop(.55,"rgba("+rgb+",.16)");
      g.addColorStop(1,"rgba("+rgb+",0)");
      x.fillStyle=g; x.fillRect(0,0,s,s);
    }
    return c;
  }
  function glowSprite(rgb) {
    if(glowSp[rgb]) return glowSp[rgb];
    const s=48,c=document.createElement("canvas");
    c.width=s; c.height=s;
    const x=c.getContext("2d"),g=x.createRadialGradient(s/2,s/2,0,s/2,s/2,s/2);
    g.addColorStop(0,"rgba("+rgb+",1)");
    g.addColorStop(.2,"rgba("+rgb+",.8)");
    g.addColorStop(.5,"rgba("+rgb+",.22)");
    g.addColorStop(1,"rgba("+rgb+",0)");
    x.fillStyle=g; x.fillRect(0,0,s,s);
    glowSp[rgb]=c;
    return c;
  }
  function newPuff(initial) {
    /* mostly black / dark-grey smoke, with occasional soft white and purple wisps */
    const r=Math.random(),kind=r<.70?0:(r<.85?1:2),m=Math.max(smW,smH),list=kind===0?darkSp:(kind===1?whiteSp:purpleSp);
    return {purple:kind===2,spr:list[(Math.random()*list.length)|0],
      x:(.5+(Math.random()+Math.random()-1)*.62)*smW,
      y:initial?smH*Math.random()*1.1:smH*(.6+Math.random()*.55),
      size:m*(.38+Math.random()*.42),rot:Math.random()*6.28,rv:(Math.random()-.5)*.12,
      vx:(Math.random()-.5)*smW*.035,vy:-smH*(.012+Math.random()*.03),
      age:initial?Math.random()*10:0,life:9+Math.random()*7,ph:Math.random()*6.28,
      a:(kind===0?.2+Math.random()*.1:(kind===1?.05+Math.random()*.04:.08+Math.random()*.05))};
  }
  function initPuffs() {
    puffs=[];
    const n=W<700?16:26;
    for(let i=0;i<n;i++) puffs.push(newPuff(true));
  }
  function sizeCanvases() {
    const dpr=Math.min(window.devicePixelRatio||1,1.5);
    W=window.innerWidth; H=window.innerHeight;
    fxCv.width=Math.round(W*dpr); fxCv.height=Math.round(H*dpr);
    fx.setTransform(dpr,0,0,dpr,0,0);
    smW=Math.max(2,Math.round(W*.5)); smH=Math.max(2,Math.round(H*.5)); /* smoke is soft, so half resolution is plenty */
    smokeCv.width=smW; smokeCv.height=smH;
    KH=wrap.offsetHeight||Math.min(H*.7,700);
    wrapW=wrap.offsetWidth||KH*.115;
    S0=KH/VBH;
  }
  /* push > 0 blows the smoke outward from the centre (used when the sword swings through it) */
  function drawSmoke(dt,inten,purpleBoost,push) {
    sx.globalCompositeOperation="source-over";
    sx.clearRect(0,0,smW,smH);
    if(inten<.003) return;
    sx.globalCompositeOperation="lighter";
    for(let i=0;i<puffs.length;i++) {
      let p=puffs[i];
      p.age+=dt;
      if(p.age>=p.life) { p=puffs[i]=newPuff(false); }
      p.x+=(p.vx+Math.sin(p.age*.5+p.ph)*smW*.012)*dt+(p.x-smW/2)*push*dt;
      p.y+=p.vy*dt+(p.y-smH/2)*push*.6*dt;
      p.rot+=p.rv*dt;
      const k=p.age/p.life,alpha=p.a*Math.sin(Math.PI*k)*inten*(p.purple?purpleBoost:1);
      if(alpha<.003) continue;
      const d=p.size*(.7+k*.6);
      sx.globalAlpha=Math.min(alpha,.5);
      sx.save();
      sx.translate(p.x,p.y);
      sx.rotate(p.rot);
      sx.drawImage(p.spr,-d/2,-d/2,d,d);
      sx.restore();
    }
    sx.globalAlpha=1;
    sx.globalCompositeOperation="source-over";
  }

  /* ----- sword pose: grip position (x,y in CSS px), angle a (radians, clockwise, 0 = tip up), zoom z.
     Everything on screen (sword, trail, blur, particles) is derived from these pure functions of time. ----- */
  function toScreen(lx,ly,p) {
    const s=S0*p.z,dx=(lx-PX)*s,dy=(ly-PY)*s,c=Math.cos(p.a),sn=Math.sin(p.a);
    return [p.x+dx*c-dy*sn,p.y+dx*sn+dy*c];
  }
  /* before the slash: tilted ~30 degrees, centred, with a slow sway; the hand pulls back during the draw */
  function poseIdle(t) {
    const s=S0,ap=easeOut((t-FADE_IN)/900,3),pull=easeInOut((t-UNSHEATH-80)/1050);
    const sway=Math.sin(t*.0017)*easeOut((t-FADE_IN)/1500,2);
    const a=(TILT-4*pull+1.4*sway)*DEG;
    const cx=W/2,cy=H/2+(1-ap)*14+2.5*Math.sin(t*.0023)*ap;
    const off=(PY-437)*s,d=DRAW_BACK*s*pull*.6; /* 437 = middle of the sheathed sword */
    return {x:cx-(off+d)*Math.sin(a),y:cy+(off+d)*Math.cos(a),a:a,z:1};
  }
  // Drive the entire blade through the frame instead of spinning around its grip.
  function bladePose(cx,cy,a,z) {
    const offset=(PY-310)*S0*z;
    return {x:cx-offset*Math.sin(a),y:cy+offset*Math.cos(a),a:a,z:z};
  }
  function planSlash(p0) {
    const center=toScreen(50,310,p0);
    const span=Math.hypot(W,H),a=65*DEG;
    const dx=Math.sin(a),dy=-Math.cos(a);
    const z=Math.max(1,Math.min(1.65,.82*span/(BLADE*S0)));
    sw={
      x0:center[0],y0:center[1],a0:p0.a,z0:p0.z,
      xw:W*.5-dx*span*.40,yw:H*.5-dy*span*.40,aw:32*DEG,zw:z*.94,
      xe:W*.5,ye:H*.5,ae:a,ze:z,
      xf:W*.5+dx*span*.44,yf:H*.5+dy*span*.44,af:88*DEG,zf:z
    };
  }
  function poseSlash(st) {
    if(st<=0) return bladePose(sw.x0,sw.y0,sw.a0,sw.z0);
    if(st<SW_S) {
      const u=easeOut(st/WIND_MS,3);
      return bladePose(lerp(sw.x0,sw.xw,u),lerp(sw.y0,sw.yw,u),
        lerp(sw.a0,sw.aw,u),lerp(sw.z0,sw.zw,u));
    }
    if(st<SW_E) {
      const u=Math.pow(clamp01((st-SW_S)/SWING_MS),1.8);
      return bladePose(lerp(sw.xw,sw.xe,u),lerp(sw.yw,sw.ye,u),
        lerp(sw.aw,sw.ae,u),lerp(sw.zw,sw.ze,u));
    }
    const u=easeOut((st-SW_E)/FOLLOW_MS,3);
    return bladePose(lerp(sw.xe,sw.xf,u),lerp(sw.ye,sw.yf,u),
      lerp(sw.ae,sw.af,u),lerp(sw.ze,sw.zf,u));
  }
  // One shared blade axis drives the cut flash and both screen halves.
  function cutGeometry() {
    const p=poseSlash(OPEN_AT), a=toScreen(50,560,p), b=toScreen(50,20,p);
    const len=Math.hypot(b[0]-a[0],b[1]-a[1])||1;
    const dx=(b[0]-a[0])/len,dy=(b[1]-a[1])/len;
    return {x:a[0],y:a[1],dx,dy,nx:-dy,ny:dx};
  }
  function clipHalf(c,sign) {
    const corners=[[0,0],[W,0],[W,H],[0,H]],out=[];
    const dist=p=>sign*((p[0]-c.x)*c.nx+(p[1]-c.y)*c.ny);
    for(let i=0;i<4;i++) {
      const a=corners[i],b=corners[(i+1)%4],da=dist(a),db=dist(b);
      if(da>=0) out.push(a);
      if((da>=0)!==(db>=0)) {
        const t=da/(da-db);
        out.push([lerp(a[0],b[0],t),lerp(a[1],b[1],t)]);
      }
    }
    return "polygon("+out.map(p=>p[0].toFixed(2)+"px "+p[1].toFixed(2)+"px").join(",")+")";
  }
  function poseAt(t) {
    if(slashT!==null&&t>=slashT) return poseSlash(t-slashT);
    return poseIdle(t);
  }
  function speedOf(a,b) {
    const w=Math.abs(a.a-b.a)/16,v=Math.hypot(a.x-b.x,a.y-b.y)/16;
    return clamp01(w/.010+v/2.2);
  }

  /* ----- katana drawing: handle, blade and sheath are separate parts ----- */
  function setLayer(lit,en,p,litA,enA) {
    const hy=880-p*960; /* energy front: from below the handle to above the tip */
    lit.setAttribute("y",hy.toFixed(1));
    lit.setAttribute("height",Math.max(0,900-hy).toFixed(1));
    lit.setAttribute("opacity",litA.toFixed(3));
    en.setAttribute("y",(hy-30).toFixed(1));
    en.setAttribute("opacity",enA.toFixed(3));
  }
  function updateKatana(t,gone,pose,sN) {
    const ap=easeOut((t-FADE_IN)/900,3),vis=ap*(1-gone);
    wrap.style.opacity=vis.toFixed(3);
    wrap.style.transform="translate3d("+(pose.x-wrapW/2).toFixed(1)+"px,"+(pose.y-KH*PY/VBH).toFixed(1)+"px,0) rotate("+(pose.a/DEG).toFixed(2)+"deg) scale("+pose.z.toFixed(3)+")";
    /* soft violet haze follows the sword and swells with its speed */

    const gc=toScreen(50,380,pose);
    glow.style.opacity=Math.min(1,vis*(.62+.5*sN)).toFixed(3);
    glow.style.transform="translate3d("+gc[0].toFixed(1)+"px,"+gc[1].toFixed(1)+"px,0) rotate("+(pose.a/DEG).toFixed(2)+"deg) scale("+(pose.z*(1+.15*sN)).toFixed(3)+")";

    /* pass 1: handle -> tip over the sheathed sword */
    const p1=easeInOut((t-ENERGY)/1100),env1=Math.sqrt(Math.sin(Math.PI*clamp01(p1)));
    const decay=1-.7*clamp01((t-3300)/900);
    setLayer(litH,enH,p1,Math.min(.5,.22*decay+.16*sN),.75*env1);
    setLayer(litS,enS,p1,.22*decay,.75*env1);

    /* iai draw: the sheath slides toward the tip while the hand pulls the handle back (see poseIdle),
       so the blade comes out of the sheath mouth; the sheath then turns, drifts away and fades */
    const sp=easeInOut((t-UNSHEATH)/1200),late=easeIn((t-UNSHEATH-1000)/700,2);
    const sy=-(sp*SHEATH_TRAVEL+late*220);
    sayaG.setAttribute("transform","translate(0 "+sy.toFixed(1)+") rotate("+(-late*9).toFixed(2)+" 50 300)");
    sayaG.setAttribute("opacity",(1-clamp01(late*1.3)).toFixed(3));

    /* pass 2: violet glow follows the blade as it is revealed, then settles to a soft edge glow that
       brightens whenever the sword moves */
    const p2=easeInOut((t-UNSHEATH)/1100),env2=Math.sqrt(Math.sin(Math.PI*clamp01(p2)));
    const restLit=.26-.15*clamp01((t-3900)/800);
    setLayer(litB,enB,p2,Math.min(.55,restLit*(1+1.1*sN)),.7*env2);

    /* a bright glint rides along the sheath mouth while the blade is revealed */
    const mouth=594+sy;
    glintR.setAttribute("y",(mouth-40).toFixed(1));
    glintR.setAttribute("opacity",(.95*Math.sin(Math.PI*clamp01(sp/.96))*(1-clamp01(late*3))).toFixed(3));

    /* metallic reflection: one long sweep after the draw, then a highlight that slides with the blade's angle */
    const shp=easeInOut((t-SHINE)/1000);
    let shY=640-shp*810,shA=.9*Math.sin(Math.PI*clamp01(shp));
    if(t>SHINE+1000) {
      shY=60+440*(.5+.5*Math.sin(pose.a*2.4));
      shA=(.16+.55*sN)*clamp01((t-SHINE-1000)/500);
    }
    shineR.setAttribute("y",shY.toFixed(1));
    shineR.setAttribute("opacity",Math.min(1,shA).toFixed(3));

    const edgeA=.95*clamp01((t-3300)/600)*(1-.3*clamp01((t-4000)/800))*(1+.07*Math.sin(t*.004))*(1+.5*sN);
    edge.setAttribute("opacity",Math.min(1,edgeA).toFixed(3));
    tip.setAttribute("opacity",Math.min(1,.75*Math.sin(Math.PI*clamp01((t-4000)/800))+.55*sN).toFixed(3));
  }

  /* ----- effects canvas (CSS pixel coordinates) ----- */
  function addParticle(x,y,vx,vy,life,size,rgb) {
    if(parts.length>420) return;
    parts.push({x:x,y:y,vx:vx,vy:vy,age:0,life:life,size:size,
      spr:glowSprite(rgb||(Math.random()<.62?"244,244,250":"98,68,142"))});
  }
  /* violet energy sheds from the blade and trails opposite to its motion */
  function emitAura(t,pose,prev,sN,vis) {
    if(t<UNSHEATH+900||vis<.25) return;
    const rate=(W<700?.45:.8)*(.5+7*sN);
    let n=Math.floor(rate);
    if(Math.random()<rate-n) n++;
    for(let i=0;i<n;i++) {
      const ly=50+Math.random()*500,lx=40+Math.random()*5;
      const a=toScreen(lx,ly,pose),b=toScreen(lx,ly,prev);
      addParticle(a[0],a[1],-(a[0]-b[0])/.016*.12+(Math.random()-.5)*26,-(a[1]-b[1])/.016*.12+(Math.random()-.5)*26-6,
        .55+Math.random()*.6,1.3+Math.random()*2.2,"118,84,176");
    }
  }
  function fillBlade(p,widen,style) {
    fx.fillStyle=style;
    fx.beginPath();
    for(let i=0;i<BLADE_POLY.length;i++) {
      const v=BLADE_POLY[i],q=toScreen(v[0]+(v[0]<50?-widen:widen),v[1],p);
      if(i) fx.lineTo(q[0],q[1]); else fx.moveTo(q[0],q[1]);
    }
    fx.closePath();
    fx.fill();
  }
  /* the trail is rebuilt every frame from the sword's real path: it samples poseSlash() over the last
     TRAIL_MS, so it always follows the actual blade (a purple fan from the blade, a white fan near the tip
     and a bright line along the tip's own trajectory) */
  function drawSlash(st,sN) {
    const swEnd=SW_E+FOLLOW_MS;
    /* motion blur: faint copies of the blade between the previous and the current pose */
    if(st>WIND_MS*.45&&st<swEnd+40) {
      const k=clamp01(sN*1.5)*(1-clamp01((st-SW_E-FOLLOW_MS*.6)/(FOLLOW_MS*.5)));
      if(k>.02) {
        for(let i=1;i<=4;i++) {
          const pp=poseSlash(st-i*4),f=1-i/5;
          fillBlade(pp,3,"rgba(112,82,170,"+(.13*f*k).toFixed(3)+")");
          fillBlade(pp,0,"rgba(232,235,246,"+(.17*f*k).toFixed(3)+")");
        }
      }
    }
    const tEnd=Math.min(st,SW_E+FOLLOW_MS*.7),tStart=Math.max(SW_S+4,st-TRAIL_MS);
    if(st>SW_S+6&&tEnd>tStart) {
      const pts=[];
      const add=function(tau) {
        const p=poseSlash(tau);
        pts.push({c:toScreen(50,560,p),b:toScreen(50,85,p),t:toScreen(57,20,p),
          k:Math.pow(1-clamp01((st-tau)/TRAIL_MS),1.6)});
      };
      for(let tau=tStart;tau<tEnd;tau+=6) add(tau);
      add(tEnd);
      for(let i=0;i<pts.length-1;i++) {
        const p=pts[i],q=pts[i+1],k=(p.k+q.k)/2;
        fx.fillStyle="rgba(112,82,170,"+(.045*k).toFixed(3)+")";
        fx.beginPath();
        fx.moveTo(p.c[0],p.c[1]); fx.lineTo(p.t[0],p.t[1]); fx.lineTo(q.t[0],q.t[1]); fx.lineTo(q.c[0],q.c[1]);
        fx.closePath(); fx.fill();
        fx.fillStyle="rgba(236,236,248,"+(.13*k).toFixed(3)+")";
        fx.beginPath();
        fx.moveTo(p.b[0],p.b[1]); fx.lineTo(p.t[0],p.t[1]); fx.lineTo(q.t[0],q.t[1]); fx.lineTo(q.b[0],q.b[1]);
        fx.closePath(); fx.fill();
      }
      fx.lineCap="round";
      for(let i=0;i<pts.length-1;i++) {
        const p=pts[i],q=pts[i+1],k=(p.k+q.k)/2;
        fx.strokeStyle="rgba(130,96,190,"+(.3*k).toFixed(3)+")";
        fx.lineWidth=1.5+4*k;
        fx.beginPath(); fx.moveTo(p.t[0],p.t[1]); fx.lineTo(q.t[0],q.t[1]); fx.stroke();
        fx.strokeStyle="rgba(255,255,255,"+k.toFixed(3)+")";
        fx.lineWidth=.7+1.8*k;
        fx.beginPath(); fx.moveTo(p.t[0],p.t[1]); fx.lineTo(q.t[0],q.t[1]); fx.stroke();
      }
    }
    /* Flash follows the blade axis at impact, not an unrelated horizontal line. */
    const hs=st-OPEN_AT;
    if(hs>=0&&hs<520) {
      const c=cutGeometry(), a=1-clamp01(hs/520), L=Math.hypot(W,H)*2;
      fx.save();
      fx.translate(c.x,c.y);
      fx.rotate(Math.atan2(c.dy,c.dx));
      fx.fillStyle="rgba(112,82,170,"+(.22*a).toFixed(3)+")";
      fx.fillRect(-L,-4,2*L,8);
      fx.fillStyle="rgba(240,236,252,"+(.9*a).toFixed(3)+")";
      fx.fillRect(-L,-.8,2*L,1.6);
      fx.restore();
    }
    /* dissolve: the swept area breaks up into white and violet particles */
    if(!burst&&st>=SW_E-20) {
      burst=true;
      const n=W<700?70:120;
      for(let i=0;i<n;i++) {
        const tau=SW_S+10+Math.random()*(SW_E-SW_S+60),p=poseSlash(tau),p2=poseSlash(tau+8);
        const ly=40+Math.pow(Math.random(),.6)*520,a=toScreen(50,ly,p),b=toScreen(50,ly,p2);
        addParticle(a[0],a[1],(b[0]-a[0])/.008*.022+(Math.random()-.5)*60,(b[1]-a[1])/.008*.022+(Math.random()-.5)*60-10,
          .9+Math.random()*1.0,1.2+Math.random()*2.6);
      }
    }
    if(!burst2&&st>=SW_E+FOLLOW_MS*.55) {
      burst2=true;
      const p=poseSlash(st),n=W<700?35:55;
      for(let i=0;i<n;i++) {
        const a=toScreen(50,30+Math.random()*560,p);
        addParticle(a[0],a[1],(Math.random()-.5)*90,(Math.random()-.5)*90-12,.8+Math.random()*.9,1.2+Math.random()*2.6);
      }
    }
  }
  function drawFx(t,st,dt,pose,prev,sN,vis) {
    fx.clearRect(0,0,W,H);
    fx.globalCompositeOperation="lighter";
    if(st>=0) drawSlash(st,sN);
    emitAura(t,pose,prev,sN,vis);
    const drag=Math.exp(-1.3*dt);
    for(let i=parts.length-1;i>=0;i--) {
      const p=parts[i];
      p.age+=dt;
      if(p.age>=p.life) { parts.splice(i,1); continue; }
      p.vx*=drag; p.vy*=drag;
      p.x+=p.vx*dt; p.y+=p.vy*dt;
      fx.globalAlpha=Math.min(1,p.age*10)*Math.pow(1-p.age/p.life,1.3)*.95;
      const d=p.size*7;
      fx.drawImage(p.spr,p.x-d/2,p.y-d/2,d,d);
    }
    fx.globalAlpha=1;
    fx.globalCompositeOperation="source-over";
  }

  /* ----- timeline ----- */
  function shutDown() {
    stopped=true;
    cancelAnimationFrame(raf);
    window.removeEventListener("resize",onResize);
    smokeCv.style.display="none";
    fxCv.style.display="none";
    topHalf.style.display="none";
    botHalf.style.display="none";
  }
  function fail() {
    if(failed) return;
    failed=true;
    shutDown();
    if(resolveIntro) resolveIntro();
    if(slashReq) {
      if(!revealed) { revealed=true; if(onReveal) onReveal(); }
      if(resolveDone) resolveDone();
    }
  }
  function frame(now) {
    if(stopped) return;
    try {
      if(t0===null) { t0=now; last=now; }
      const t=now-t0,dt=Math.min(.05,Math.max(.001,(now-last)/1000));
      last=now;
      if(!introReached&&t>=INTRO_END) { introReached=true; resolveIntro(); }
      if(slashReq&&slashT===null&&introReached) { slashT=t; planSlash(poseIdle(t)); }
      const st=slashT===null?-1:t-slashT;
      const pose=poseAt(t),prev=poseAt(t-16);
      sNs+=(speedOf(pose,prev)-sNs)*.4;
      const gone=st>=0?easeIn((st-(SW_E+45))/(FOLLOW_MS*.75),1.8):0;
      const vis=easeOut((t-FADE_IN)/900,3)*(1-gone);
      let smokeK=1,push=0;
      if(st>=0) { smokeK=1-clamp01((st-SW_E)/550); push=2.1*easeOut((st-SW_E)/180,2); }
      drawSmoke(dt,easeOut((t-300)/1400,2)*smokeK*1.2,1+.9*Math.sin(Math.PI*clamp01((t-1700)/2400)),push);
      updateKatana(t,gone,pose,sNs);
      if(text) text.style.opacity=(easeOut((t-1300)/700,2)*(1-clamp01(st/300))).toFixed(3);
      if(st>=OPEN_AT) {
        if(!revealed) { revealed=true; if(onReveal) onReveal(); }
        const oh=easeOut((st-OPEN_AT)/OPEN_MS,3);
        const c=cutGeometry(), travel=Math.hypot(W,H)*oh;
        for(const [el,sign] of [[topHalf,-1],[botHalf,1]]) {
          el.style.top="0";
          el.style.bottom="auto";
          el.style.height="100%";
          el.style.clipPath=clipHalf(c,sign);
          el.style.transform="translate3d("+(sign*c.nx*travel).toFixed(2)+"px,"+(sign*c.ny*travel).toFixed(2)+"px,0)";
        }
        if(st>=OPEN_AT+OPEN_MS) loader.style.pointerEvents="none";
      }
      drawFx(t,st,dt,pose,prev,sNs,vis);
      if(st>=0&&((st>OPEN_AT+OPEN_MS+20&&parts.length===0)||st>3600)) {
        shutDown();
        if(resolveDone) resolveDone();
        return;
      }
      raf=requestAnimationFrame(frame);
    } catch (err) {
      fail();
    }
  }
  function onResize() {
    sizeCanvases();
    initPuffs();
  }

  try {
    sizeCanvases();
    for(let i=0;i<3;i++) darkSp.push(puffSprite("96,96,104",1234+i*977));
    for(let i=0;i<2;i++) whiteSp.push(puffSprite("226,226,234",2468+i*811));
    for(let i=0;i<2;i++) purpleSp.push(puffSprite("104,78,150",4321+i*613));
    if(reduceMotion) {
      /* static, fully drawn katana (sheath removed, blade lit softly) and no canvas work */
      staticMode=true;
      updateKatana(6000,0,poseIdle(6000),0);
      if(text) text.style.opacity="1";
      setTimeout(function() { resolveIntro(); },700);
    } else {
      initPuffs();
      window.addEventListener("resize",onResize);
      raf=requestAnimationFrame(frame);
      setTimeout(function() { if(resolveIntro) resolveIntro(); },INTRO_END+3000); /* safety net */
    }
  } catch (err) {
    fail();
  }
  return api;
})();

/* ---------- Loading: the dashboard is revealed only when BOTH the loader intro has
   finished AND the first stats request has finished. The Black & White loader additionally
   waits for the window "load" event, then plays the slash that reveals the site. ---------- */
const pageReady=new Promise(resolve=>{
  if(document.readyState==="complete") { resolve(); return; }
  window.addEventListener("load",()=>resolve(),{once:true});
  setTimeout(resolve,8000); /* never wait forever for a slow image */
});
const loaderFinished=new Promise(resolve=>{
  if(katana.active) { katana.introDone.then(resolve); return; }
  const clock=document.getElementById("loaderClock");
  if(!clock) { resolve(); return; }
  if(reduceMotion) { setTimeout(resolve,700); return; }
  let done=false;
  const finish=()=>{ if(!done) { done=true; resolve(); } };
  clock.addEventListener("animationend",e=>{ if(e.animationName==="loaderClock") finish(); });
  setTimeout(finish,LOADER_MS+1200); /* safety net */
});
let initialLoadFinished=false;
async function finishInitialLoading() {
  if(initialLoadFinished) return;
  initialLoadFinished=true;
  await loaderFinished;
  const loader=document.getElementById("loadingScreen");
  if(katana.active) {
    await pageReady;
    await katana.finish(()=>{ document.body.classList.add("revealed"); });
  } else {
    document.body.classList.add("revealed");
  }
  if(loader) {
    loader.classList.add("loader-hidden");
    loader.setAttribute("aria-hidden","true");
  }
}
async function loadStats(initial=false) {
  const button=document.getElementById("refresh");
  const status=document.getElementById("status");
  const error=document.getElementById("error");
  button.disabled=true;
  status.textContent="Fetching player statistics...";
  error.replaceChildren();

  try {
    const response=await fetch("/get-skills",{cache:"no-store"});
    if(!response.ok) {
      let message="API returned HTTP "+response.status;
      try { const body=await response.json(); if(body.error) message=body.error; } catch (_) {}
      throw new Error(message);
    }
    const data=await response.json();
    if(!Array.isArray(data.Skills)) throw new Error("The API response did not contain a Skills list.");
    renderSkills(data.Skills,data);
    status.textContent="Updated "+new Date().toLocaleTimeString()+" \u00b7 "+data.Skills.length+" playlists loaded";
  } catch(err) {
    error.appendChild(createElement("div","error","Could not load statistics: "+err.message));
    status.textContent="Statistics unavailable. Try refreshing.";
  } finally {
    button.disabled=false;
    if(initial) await finishInitialLoading();
  }
}

async function loadProfile() {
  try {
    const response=await fetch("/player-profile",{cache:"default"});
    if(!response.ok) return;
    const info=await response.json();
    if(info.name) document.getElementById("playerName").textContent=info.name;
    if(info.avatar) {
      const img=document.getElementById("avatarImg");
      img.style.display="";
      img.src=info.avatar;
    }
  } catch (_) { /* keep the built-in name and avatar */ }
}

initAppearance();
initSocials();
loadProfile();
document.getElementById("refresh").addEventListener("click",()=>loadStats(false));
loadStats(true);
