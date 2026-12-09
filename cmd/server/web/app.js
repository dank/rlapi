
/* BETA: bounded, opt-in client profiling. Attribution is based on active effects,
   not a claim that the browser exposes per-animation GPU cost. */
const rlPerf=(()=>{
  let enabled=false,raf=0,last=0,uiAt=0,timer=0,server=null,serverError="",serverRTT=null,fetchAbort=null,cpuPercent=null,previousCPU=null,observer=null,eventObserver=null,longTasks=0,longTaskMS=0,eventMax=0,overlapFrames=0;
  let currentPhase="",sampledPhase="",phaseStarted=0,loafObserver=null,loafCount=0,loafMax=0,longestRender=null;
  let shiftObserver=null,shiftCount=0,worstShift=null;
  const phaseTimings=[];
  const recent=[],records=new Map(),active=new Map(),limit=360,timeline=[],traces=[],memory=[],serverHistory=[];
  let isolation="",baseline=null,bench=null,benchRun=0,benchmarking=false,lastMem=0,lastTrace=0,workspaceStarted=false,testing=false;
  const debugEntry=document.documentElement.classList.contains("debug-entry"),debugTest=document.documentElement.classList.contains("debug-test");
  const siteEntry=document.documentElement.classList.contains("site-entry");
  const loginRequired=document.documentElement.classList.contains("login-required");
  const version=()=>document.querySelector('script[src*="/static/app.js"]')?.src.split("?v=")[1]||"unknown";
  function event(kind,detail=""){if(!enabled)return;timeline.push({at:Math.round(performance.now()),kind,detail:String(detail).slice(0,160)});if(timeline.length>240)timeline.shift();}
  function loadBaseline(){try{return JSON.parse(localStorage.getItem("rlPerfBaseline")||"null");}catch(_){return null;}}
  const $=id=>document.getElementById(id);
  const faults=[],incidents=[];
  let injected="",injectResult=null,suiteResult=null,recording=false,replayingActions=false,actionToken=0,actions=[],actionStart=0,actionResult="",suiteBusy=false;
  const cleanupResults=[],cleanupPending=new Map();
  function allowedAction(button){
    if(!button)return null;
    const ids=["historyZoomIn","historyZoomOut","historyZoomReset","historyColors","historyRanks","historyCompare","historyReplay","historyLatest"];
    if(ids.includes(button.id))return "#"+button.id;
    const attrs=[["historyMode",["10","11","13"],"data-history-mode"],["historyRange",["1","7","30","all"],"data-history-range"],["rankExample",["league","tier","down","leagueDown"],"data-rank-example"]];
    for(const [key,values,attr] of attrs)if(values.includes(button.dataset[key]))return "["+attr+'="'+button.dataset[key]+'"]';
    return null;
  }
  function snapshotEffect(){const main=document.querySelector("main");return {dom:main?.querySelectorAll("*").length||0,animations:main?.getAnimations?.({subtree:true}).length??null,overlays:["fxCanvas","scrollFx"].filter(id=>{const e=$(id);return e&&e.style.display&&e.style.display!=="none";}).length};}
  function cleanupStart(name,duration){if(!debugTest||!enabled||!name.startsWith("Rank ")&&!name.startsWith("Theme switch")&&!name.startsWith("SSL "))return; if(!cleanupPending.has(name))cleanupPending.set(name,{name,before:snapshotEffect(),due:performance.now()+duration+1800});}
  function checkCleanup(now){for(const [name,item] of cleanupPending){if(now<item.due)continue;const after=snapshotEffect();cleanupResults.push({name,before:item.before,after,domDelta:after.dom-item.before.dom,animationDelta:after.animations==null||item.before.animations==null?null:after.animations-item.before.animations,overlays:after.overlays});if(cleanupResults.length>40)cleanupResults.shift();cleanupPending.delete(name);}}
  async function skillsFetch(signal){
    const mode=debugTest&&enabled?injected:"";injected="";
    if(!mode)return fetch("/get-skills",{cache:"no-store",signal});
    if(mode==="http")return new Response('{"error":"Simulated HTTP failure"}',{status:500});
    if(mode==="json")return new Response("{malformed",{status:200});
    if(mode==="schema")return new Response("{}",{status:200});
    if(mode==="offline")throw new TypeError("Simulated network rejection");
    if(mode==="timeout"){await new Promise(resolve=>setTimeout(resolve,1000));throw new DOMException("Simulated timeout","AbortError");}
    throw new Error("Unknown simulation");
  }
  function simulationMode(){return debugTest&&enabled?injected:"";}
  function wait(ms){return new Promise(resolve=>setTimeout(resolve,ms));}
  function testAllowed(){return enabled&&debugTest&&window.rlBoot?.state.ready&&!document.hidden&&!benchmarking&&!stressActive&&!suiteBusy&&!replayingActions;}

  const requests=[],tasks=new Map(),listeners=new Map(),issues=new Map(),recovery=[];
  let nextTask=0,validation=null,uiChecks=[],healthAt=-10000,lastOutcome=null;
  function issue(key,level,detail){
    const old=issues.get(key);
    if(old&&old.level===level&&old.detail===detail)return;
    issues.set(key,{key,level,detail,at:Math.round(performance.now())});
    event("Health "+level,key+" · "+detail);
  }
  function resolveIssue(key){
    if(!issues.has(key))return;
    issues.delete(key);recovery.push({key,at:Math.round(performance.now())});if(recovery.length>40)recovery.shift();event("Recovery",key+" cleared");
  }
  function taskStart(name,deadline){
    if(!enabled)return 0;
    const id=++nextTask;tasks.set(id,{name,start:performance.now(),deadline});
    if(tasks.size>100)tasks.delete(tasks.keys().next().value);return id;
  }
  function taskEnd(id){if(id)tasks.delete(id);}
  function trackedTimeout(name,fn,delay){
    const id=taskStart(name,delay+2000);
    const timer=setTimeout(()=>{taskEnd(id);fn();},delay);
    return {timer,id};
  }
  function cancelTracked(item){if(!item)return;clearTimeout(item.timer);taskEnd(item.id);}
  function listen(target,type,fn,options,name){
    if(!target)return;
    target.addEventListener(type,fn,options);
    const key=name+" / "+type;
    listeners.set(key,(listeners.get(key)||0)+1);
  }
  function validateSkills(data){
    if(!enabled)return;
    const errors=[],warnings=[];
    if(!Array.isArray(data?.Skills))errors.push("Skills array missing");
    else{
      const seen=new Set();
      for(const [i,v] of data.Skills.entries()){
        if(!v||typeof v!=="object"){errors.push("Invalid row "+i);continue;}
        const p=Number(v.Playlist),tier=Number(v.Tier),div=Number(v.Division);
        if(v.Playlist==null||!Number.isInteger(p)||p<0)errors.push("Invalid playlist at row "+i);
        else if(seen.has(p))warnings.push("Duplicate playlist "+p);
        seen.add(p);
        if(v.MMR==null||!Number.isFinite(Number(v.MMR)))errors.push("Invalid MMR at row "+i);
        if(v.Tier==null||!Number.isInteger(tier)||tier<0||tier>22)errors.push("Invalid tier at row "+i);
        if(v.Division!=null&&(!Number.isInteger(div)||div<0||div>3))warnings.push("Unexpected division at row "+i);
      }
      for(const p of [10,11,13])if(!seen.has(p))warnings.push("Playlist "+p+" absent");
    }
    if(data?.StatsFetchedAt!=null&&!Number.isFinite(new Date(data.StatsFetchedAt).getTime()))warnings.push("Invalid fetch timestamp");
    validation={at:Date.now(),errors:errors.slice(0,20),warnings:warnings.slice(0,20),count:Array.isArray(data?.Skills)?data.Skills.length:null,stale:!!data?.StatsStale};
    if(errors.length)issue("API schema","FAIL",errors[0]);else resolveIssue("API schema");
    if(warnings.length)issue("API data","WARN",warnings[0]);else resolveIssue("API data");
  }
  function networkResult(path,status,outcome,duration){
    if(!enabled)return;
    requests.push({path,status,outcome,ms:Math.round(duration),at:Math.round(performance.now())});if(requests.length>80)requests.shift();
    if(path.startsWith("Simulation / ")){event("Simulation",path+" · "+outcome);return;}
    if(outcome==="OK"){resolveIssue(path);lastOutcome=path+" recovered or completed";}
    else{issue(path,outcome==="Timeout"||status>=500?"FAIL":"WARN",outcome+(status?" HTTP "+status:""));lastOutcome=path+" "+outcome;captureIncident("Network "+path);}
  }
  function inspectHealth(){
    const now=performance.now();if(now-healthAt<4000)return;healthAt=now;
    const boot=window.rlBoot?.state,live=!debugEntry,ready=live&&(boot?.ready||boot?.recovered),checks=[];
    function check(key,level,detail){checks.push({key,level,detail});if(level==="FAIL"||level==="WARN")issue(key,level,detail);else if(level==="PASS")resolveIssue(key);}
    check("Browser connection",navigator.onLine?"PASS":"FAIL",navigator.onLine?"Online":"Offline");
    check("Render telemetry",serverError?"FAIL":server?"PASS":"PENDING",serverError?"Telemetry request failed":server?"Responding":"No sample");
    check("Game connection",server?.game_connected===false?"WARN":server?.game_connected===true?"PASS":"PENDING",server?.game_connected===false?"Not connected":server?.game_connected===true?"Connected":"Unknown or busy");
    const cache=server?.cache;
    check("Stats refresh",cache?.last_refresh_failed?"WARN":cache?.last_refresh_failed===false?"PASS":"PENDING",cache?.last_refresh_failed?"Last refresh failed":cache?.last_refresh_failed===false?"Last refresh did not fail":"Unknown");
    if(ready){
      check("Loader visibility",$("loadingScreen")?.classList.contains("loader-hidden")?"PASS":"FAIL","Loader expected hidden after boot");
      check("Main visibility",document.body.classList.contains("revealed")?"PASS":"FAIL","Main expected revealed");
      const req=[...tasks.values()].find(x=>x.name==="Skills request");
      check("Refresh button",$("refresh")?.disabled&&(!req||now-req.start>37000)?"FAIL":"PASS","Disabled only while loading");
      const effects=["fxCanvas","scrollFx"].filter(id=>{const el=$(id);return el&&el.style.display&&el.style.display!=="none";});
      const themeTask=[...tasks.values()].find(x=>x.name==="Theme transition");
      check("Theme cleanup",effects.length&&(!themeTask||now-themeTask.start>themeTask.deadline)?"WARN":"PASS",effects.length?"Theme overlay active":"No visible theme overlay");
      const host=$("mainModes");
      check("Rank cards",validation&&!validation.errors.length&&!host?.children.length?"WARN":host?.children.length?"PASS":"PENDING",host?.children.length+" rendered cards");
    }
    for(const item of tasks.values())if(now-item.start>item.deadline)check("Overdue "+item.name,"WARN","Tracked operation exceeded expected duration");
    for(const key of [...issues.keys()])if(key.startsWith("Overdue ")&&![...tasks.values()].some(x=>"Overdue "+x.name===key&&now-x.start>x.deadline))resolveIssue(key);
    uiChecks=checks;
  }
  function healthSummary(){
    const base=componentChecks().map(x=>({level:x.state,detail:x.detail,key:x.name}));
    const combined=base.concat(uiChecks,validation?[{key:"API schema",level:validation.errors.length?"FAIL":validation.warnings.length?"WARN":"PASS",detail:"Latest response"}]:[]);
    const done=combined.filter(x=>["PASS","WARN","FAIL"].includes(x.level));
    return {score:done.length?Math.round(100*done.reduce((n,x)=>n+(x.level==="PASS"?1:x.level==="WARN"?.5:0),0)/done.length):null,checks:combined,measured:done.length,pending:combined.length-done.length};
  }
  function renderCritical(){
    const bad=[...issues.values()].filter(x=>x.level==="FAIL");
    const box=$("perfCritical");box.hidden=!bad.length;
    $("perfCriticalText").textContent=bad.length?bad.length+" active critical issue"+(bad.length===1?"":"s")+" · "+bad[0].key:"";
  }
  let stressActive=false,stressToken=0,stressResult=null,selfResult=null;
  function readLocal(key){try{return JSON.parse(sessionStorage.getItem(key)||"null");}catch(_){return null;}}
  function loginProfile(){return readLocal("rlLoginProfile");}
  function startupProfile(){return debugTest?window.rlBoot?.profile?.():readLocal("rlBootProfile");}
  function persistIncidents(){try{sessionStorage.setItem("rlIncidents",JSON.stringify(incidents));}catch(_){}}
  function captureIncident(reason){
    if(!enabled)return;
    incidents.push({reason,at:Date.now(),build:version(),events:timeline.slice(-40),frames:recent.slice(-120),faults:faults.slice(-8),startup:startupProfile()});
    if(incidents.length>8)incidents.shift();
    persistIncidents();
  }
  function fault(kind,err,filename="",line=0){
    if(!enabled)return;
    const allowed=["Error","TypeError","ReferenceError","RangeError","SyntaxError","AbortError","NetworkError","SecurityError","NotSupportedError"];
    const name=allowed.includes(err?.name)?err.name:"Error";
    let source="";
    try{const u=new URL(filename,location.origin);if(u.origin===location.origin&&u.pathname.startsWith("/static/"))source=u.pathname;}catch(_){}
    const stack=String(err?.stack||"").split("\n").slice(1,12).map(x=>{const m=x.match(/\/static\/[a-zA-Z0-9_.-]+(?::[0-9]+){1,2}/);return m?m[0]:"";}).filter(Boolean);
    faults.push({at:Math.round(performance.now()),kind,name,source,line:Number(line)||0,stack});
    if(faults.length>80)faults.shift();
    event("Error",kind+" · "+name);
    captureIncident(kind);
  }
  let labTab="overview",hud=null,hudText=null,hudAt=0,hudPeak=0,hudFrames=0,hudSlow=0,hudWasFX=false;
  const hudRecent=[];
  function mountHUD(){
    if(hud)return;
    hud=document.createElement("aside");hud.className="perf-live-hud";hud.setAttribute("aria-label","Live performance overlay");
    const title=document.createElement("strong");title.textContent="LIVE PERFORMANCE";
    hudText=document.createElement("div");hudText.textContent="Collecting frames…";
    hud.append(title,hudText);document.body.appendChild(hud);
  }
  function updateHUD(now,dt){
    const intro=debugTest&&!window.rlBoot?.state.ready&&!window.rlBoot?.state.recovered;
    const fx=["fxCanvas","scrollFx"].some(id=>{const n=$(id);return n&&n.style.display&&n.style.display!=="none";});
    const busy=intro||fx;
    if(busy&&!hudWasFX){hudRecent.length=0;hudPeak=0;hudFrames=0;hudSlow=0;hudAt=0;}
    hudWasFX=busy;
    if(dt>0){hudRecent.push(dt);if(hudRecent.length>30)hudRecent.shift();hudPeak=Math.max(hudPeak,dt);hudFrames++;if(dt>25)hudSlow++;}
    if(!hud)return;
    hud.hidden=!busy;
    if(!busy||now-hudAt<200)return;
    hudAt=now;
    const f=stats(hudRecent);
    hudText.textContent=(intro?(currentPhase||"STARTUP INTRO"):"THEME TRANSITION")+"\n"+(f.count?fmt(f.fps,0)+" FPS avg · "+fmt(f.minFPS,0)+" min · "+ms(f.p95)+" p95":"Sampling…")+"\nWorst "+ms(hudPeak)+"  ·  "+hudSlow+"/"+hudFrames+" >25 ms";
  }
  function chooseTab(name){if(!["overview","rendering","server","timeline","tools","failures","device"].includes(name))return;labTab=name;document.querySelectorAll("[data-perf-tab]").forEach(b=>b.setAttribute("aria-pressed",String(b.dataset.perfTab===name)));document.querySelectorAll("[data-perf-page]").forEach(p=>p.hidden=p.dataset.perfPage!==name);if(enabled)render();}
  document.querySelectorAll("[data-perf-tab],[data-perf-go]").forEach(b=>b.addEventListener("click",()=>chooseTab(b.dataset.perfTab||b.dataset.perfGo)));
  document.querySelectorAll("[data-perf-refresh]").forEach(b=>b.addEventListener("click",()=>refresh()));
  $("perfFilter")?.addEventListener("change",()=>{if(enabled)render();});
  const push=(a,v,max=limit)=>{a.push(v);if(a.length>max)a.shift();};
  const stats=a=>{
    if(!a.length)return {avg:null,p95:null,max:null,fps:null,minFPS:null,count:0};
    const sorted=a.slice().sort((a,b)=>a-b);
    const avg=a.reduce((x,y)=>x+y,0)/a.length,max=sorted[sorted.length-1];
    return {avg,p95:sorted[Math.ceil(a.length*.95)-1],max,fps:1000/avg,minFPS:1000/max,count:a.length};
  };
  function record(name){let r=records.get(name);if(!r){r={name,runs:0,calls:0,js:[],frames:[],slow:0,totalFrames:0,phaseMS:null};records.set(name,r);}return r;}
  function begin(name,ms){if(!enabled)return;cleanupStart(name,ms);record(name).runs++;event("Effect started",name);active.set(name,Math.max(active.get(name)||0,performance.now()+ms));}
  function cost(name,ms){if(!enabled)return;const r=record(name);r.calls++;push(r.js,ms);active.set(name,Math.max(active.get(name)||0,performance.now()+50));}
  function wrap(name,fn){return function(...args){if(!enabled)return fn.apply(this,args);const start=performance.now();try{return fn.apply(this,args);}finally{cost(name,performance.now()-start);}};}
  function observedFrameInterval(){
    if(recent.length<30)return null;
    const sorted=recent.slice().sort((a,b)=>a-b);
    return sorted[Math.floor(sorted.length*.15)];
  }
  function missedIntervals(frames,interval){
    if(!interval||!frames.length)return null;
    return frames.reduce((sum,dt)=>sum+Math.max(0,Math.round(dt/interval)-1),0);
  }
  function setPhase(name){
    if(!enabled||name===currentPhase)return;
    const now=performance.now();
    if(currentPhase){
      const duration=now-phaseStarted;
      const phase=record(currentPhase);
      phase.phaseMS=(phase.phaseMS??0)+duration;
      push(phaseTimings,{name:currentPhase,start:phaseStarted,duration},32);
      event("Effect phase ended",currentPhase+" · "+ms(duration));
    }
    currentPhase=name;
    phaseStarted=now;
    if(name){record(name).runs++;event("Effect phase",name);}
  }
  function tick(now){
    if(!enabled||document.hidden){last=0;raf=0;return;}
    window.rlBoot?.collectFrame?.(now);
    const dt=last?now-last:0;
    updateHUD(now,dt);
    if(dt>0){
      push(recent,dt);
      // A frame interval belongs to the stage that was active at its start.
      const names=sampledPhase?[sampledPhase]:[];
      for(const [name,until] of active){
        if(until>=now)names.push(name);
        else {active.delete(name);event("Effect window ended",name);}
      }
      if(names.length>1)overlapFrames++;
      if(dt>35)event("Frame spike",dt.toFixed(1)+" ms · "+(names.join(", ")||"unattributed"));
      for(const name of names){
        const r=record(name);
        push(r.frames,dt);
        r.totalFrames++;
        if(dt>25)r.slow++;
      }
    }
    sampledPhase=currentPhase;
    last=now;
    if(now-uiAt>1000){uiAt=now;render();}
    raf=requestAnimationFrame(tick);
  }
  function fmt(n,d=1){return typeof n==="number"&&Number.isFinite(n)?n.toFixed(d):"Unavailable";}
  function mb(n){return typeof n==="number"?fmt(n/1048576)+" MiB":"Unavailable";}
  function ms(n){return typeof n==="number"?fmt(n)+" ms":"Unavailable";}
  function device(){
    const n=navigator,connection=n.connection||n.mozConnection||n.webkitConnection;
    return ["Browser: "+n.userAgent,"Platform: "+(n.userAgentData?.platform||n.platform||"Unavailable"),"CPU logical threads: "+(n.hardwareConcurrency||"Unavailable"),"Approx. device RAM: "+(n.deviceMemory?n.deviceMemory+" GiB":"Unavailable"),"Viewport: "+innerWidth+" × "+innerHeight+" CSS px","Screen: "+screen.width+" × "+screen.height+" CSS px · DPR "+devicePixelRatio,"Touch points: "+(n.maxTouchPoints||0),"Online: "+n.onLine+" | Visibility: "+document.visibilityState,"Reduced motion: "+matchMedia("(prefers-reduced-motion: reduce)").matches,"Network estimate: "+(connection?(connection.effectiveType||"—")+" / "+(connection.downlink??"—")+" Mbps / RTT "+(connection.rtt??"—")+" ms":"Unavailable"),"JS heap: "+(performance.memory?mb(performance.memory.usedJSHeapSize)+" / "+mb(performance.memory.jsHeapSizeLimit):"Unavailable (browser limitation)")].join("\n");
  }
  function serverText(){if(!server)return serverError||"No server sample yet.";const x=server,k=x.cache||{};return ["Uptime: "+fmt(x.uptime_seconds/60)+" min · "+x.go_version,"Go CPU capacity used: "+(cpuPercent===null?"Waiting for second sample":fmt(cpuPercent)+"% (interval estimate)"),"Logical CPUs: "+x.logical_cpus+" | GOMAXPROCS: "+x.gomaxprocs+" | Goroutines: "+x.goroutines,"Heap in use: "+mb(x.heap_bytes)+" | Heap reserved: "+mb(x.heap_reserved_bytes),"Go runtime memory obtained: "+mb(x.runtime_sys_bytes)+" (not RSS)","GC cycles: "+x.gc_cycles+" | Total GC pause: "+ms(x.gc_pause_total_ms),"Requests: "+x.requests+" | 5xx: "+x.server_errors+" | In flight: "+x.in_flight+" | Sent: "+mb(x.bytes),"Game connection: "+(x.game_connected===null?"Busy / unknown":x.game_connected?"Connected":"Disconnected"),"Stats cache: "+(k.busy?"Busy":k.available?"Age "+fmt(k.age_seconds)+" s / TTL "+k.ttl_seconds+" s":"Empty"),"Refreshing: "+(k.refreshing??"Unknown")+" | Last refresh failed: "+(k.last_refresh_failed??"Unknown"),"Peak sync: "+(k.peak_status||"Unknown"),"Debug RTT (browser round trip): "+ms(serverRTT),"Sample: "+x.sampled_at].join("\n");}
  function networkText(){
    const nav=performance.getEntriesByType("navigation")[0],resources=performance.getEntriesByType("resource"),boot=window.rlBoot?.state||{};
    const measured=resources.filter(r=>r.transferSize>0),bytes=measured.reduce((a,b)=>a+b.transferSize,0);
    const timings=resources.filter(r=>{try{return new URL(r.name).origin===location.origin&&!r.name.includes("/debug/performance");}catch(_){return false;}}).slice().sort((a,b)=>b.duration-a.duration).slice(0,5);
    return ["Startup: "+ms(boot.bootMs)+" | Last skills API: "+ms(boot.apiMs)+" | JS errors: "+(boot.errors??"Unknown"),"Navigation TTFB: "+ms(nav?.responseStart)+" | DOM ready: "+ms(nav?.domContentLoadedEventEnd),"Window load: "+ms(nav?.loadEventEnd),"Resources observed: "+resources.length+" | Reported transfer: "+mb(bytes)+" (cache / cross-origin sizes may be hidden)","Long tasks: "+(observer?longTasks+" / "+ms(longTaskMS):"Unavailable")+" | Max event duration: "+(eventObserver?ms(eventMax):"Unavailable"),"Overlapping effect frames: "+overlapFrames,"Slowest measured same-origin resources:",...timings.map(x=>new URL(x.name).pathname.split("/").pop()+": "+ms(x.duration))].join("\n");
  }
  function rows(id,data){const body=$(id);if(!body)return;const frag=document.createDocumentFragment();for(const line of data){const tr=document.createElement("tr");for(const value of line){const td=document.createElement("td");td.textContent=String(value);tr.appendChild(td);}frag.appendChild(tr);}body.replaceChildren(frag);}
  function render(){
    if(!enabled)return;
    collectExtra();
    const compact=$("perfDashboard").classList.contains("perf-compact");
    if(!compact||window.rlBoot?.state.ready){
      inspectHealth();
      checkCleanup(performance.now());
      renderCritical();
    }
    $("perfDashboard").classList.toggle("perf-server-warning",!!serverError);
    const st=stats(recent);
    if(compact){$("perfStatus").textContent=(st.count?fmt(st.fps,0)+" FPS avg · "+fmt(st.minFPS,0)+" min · "+ms(st.p95)+" p95":"Collecting frames")+(serverError?" · Server error":"");return;}
    const ranked=[...records.values()].map(r=>({...r,j:stats(r.js),f:stats(r.frames)})).sort((a,b)=>(b.f.p95||b.j.p95)-(a.f.p95||a.j.p95));
    const top=ranked.find(r=>r.f.count>=3)||ranked[0],chart=$("historySvg");
    const metrics=[["Rolling FPS",fmt(st.fps,0),"Minimum "+fmt(st.minFPS,0)+" · "+st.count+" frame intervals"],["Frame p95",ms(st.p95),"Recent "+st.count+" frames"],["Worst frame",ms(st.max),recent.filter(x=>x>25).length+" >25 ms"],["Slowest observed effect",top?.name||"Run a preview",top?ms(top.f.p95)+" frame p95":"No samples"],["Server round trip",ms(serverRTT),serverError||"Manual / 15 s refresh"],["Server errors",server?server.server_errors+" / "+server.requests:"—","Since restart"],["DOM / SVG nodes",document.getElementsByTagName("*").length+" / "+(chart?.querySelectorAll("*").length||0),"Includes diagnostics panel"],["JS errors",String(window.rlBoot?.state.errors??0),"Since page load"]];
    const container=$("perfCards");if(container&&labTab==="overview"&&!compact){const frag=document.createDocumentFragment();for(const [label,value,sub] of metrics){const box=document.createElement("div");box.className="perf-metric";for(const [tag,text] of [["small",label],["strong",value],["em",sub]]){const n=document.createElement(tag);n.textContent=text;box.appendChild(n);}frag.appendChild(box);}container.replaceChildren(frag);}
    if(labTab==="rendering"){
      const interval=observedFrameInterval();
      rows("perfAnimations",ranked.length?ranked.map(r=>[
        r.name,r.runs+" / "+r.calls,ms(r.j.p95),ms(r.f.p95),
        r.f.count?fmt(r.f.fps,0)+" / "+fmt(r.f.minFPS,0):"—",
        r.slow+" / "+r.totalFrames,ms(r.phaseMS),missedIntervals(r.frames,interval)??"Unavailable"
      ]):[["No samples yet","—","—","—","—","—","—","—"]]);
    }
    if(labTab==="server"&&!compact)rows("perfRoutes",server?.routes?.length?server.routes.map(r=>[r.route,r.requests,r.server_errors+" / "+r.client_errors,ms(r.avg_ms),ms(r.p95_ms),ms(r.max_ms)]):[["No server sample","—","—","—","—","—"]]);
    if(labTab==="device"&&!compact){$("perfDevice").textContent=device();$("perfNetwork").textContent=networkText();}if(labTab==="server"&&!compact)$("perfServer").textContent=serverText();
    $("perfStatus").textContent=(serverError||"Sampling enabled · updates every second")+" · "+(document.hidden?"paused in background":"visible tab");
    $("perfUpdated").textContent=server?"Server · "+new Date(server.sampled_at).toLocaleTimeString():"Awaiting server";
    renderExtra();
    if(labTab!=="overview")return;
    const canvas=$("perfFrameGraph"),ctx=canvas?.getContext("2d");if(ctx){
      const w=canvas.width,h=canvas.height,left=46,right=w-12,top=10,bottom=h-25;
      const values=recent.slice().sort((a,b)=>a-b),budget=values.length>=30?values[Math.floor(values.length*.15)]:null;
      const scale=Math.max(25,Math.ceil(Math.min(250,st.max)/25)*25);
      const y=v=>bottom-Math.min(scale,v)/scale*(bottom-top);
      ctx.clearRect(0,0,w,h);ctx.font="11px system-ui";ctx.fillStyle="#9daec2";ctx.strokeStyle="#344254";ctx.lineWidth=1;
      for(let i=0;i<=4;i++){const v=scale*i/4,yy=y(v);ctx.fillText(v.toFixed(0),4,yy+4);ctx.beginPath();ctx.moveTo(left,yy);ctx.lineTo(right,yy);ctx.stroke();}
      if(budget){ctx.strokeStyle="#e0bc76";ctx.setLineDash([5,4]);ctx.beginPath();ctx.moveTo(left,y(budget));ctx.lineTo(right,y(budget));ctx.stroke();ctx.setLineDash([]);}
      const x=i=>left+i*(right-left)/Math.max(1,recent.length-1);
      if(recent.length){ctx.beginPath();ctx.moveTo(x(0),bottom);recent.forEach((v,i)=>ctx.lineTo(x(i),y(v)));ctx.lineTo(x(recent.length-1),bottom);ctx.closePath();const g=ctx.createLinearGradient(0,top,0,bottom);g.addColorStop(0,"#72aee650");g.addColorStop(1,"#72aee603");ctx.fillStyle=g;ctx.fill();ctx.strokeStyle="#9bd2fa";ctx.lineWidth=1.5;ctx.beginPath();recent.forEach((v,i)=>i?ctx.lineTo(x(i),y(v)):ctx.moveTo(x(i),y(v)));ctx.stroke();}
      $("perfBudget").textContent=budget?"Observed budget "+ms(budget):"Calibrating";
      $("perfGraphScale").textContent="0–"+scale+" ms · "+recent.length+" frames"+(st.max>250?" · clipped above 250 ms":"");
    }
  }
  async function refresh(){
    if(!enabled||document.hidden||fetchAbort)return;
    const ctrl=new AbortController();fetchAbort=ctrl;const start=performance.now(),timeout=setTimeout(()=>ctrl.abort(),8000);
    try{const resp=await fetch("/debug/performance",{cache:"no-store",signal:ctrl.signal});if(resp.status===401){close();location.reload();return;}if(!resp.ok)throw Error("HTTP "+resp.status);const data=await resp.json();if(!enabled||fetchAbort!==ctrl)return;serverRTT=performance.now()-start;serverError="";
      if(typeof data.go_cpu_seconds==="number"&&typeof data.go_capacity_seconds==="number"){
        if(previousCPU&&data.go_capacity_seconds>previousCPU.cap&&data.go_cpu_seconds>=previousCPU.cpu)cpuPercent=Math.max(0,Math.min(100,100*(data.go_cpu_seconds-previousCPU.cpu)/(data.go_capacity_seconds-previousCPU.cap)));else cpuPercent=null;
        previousCPU={cpu:data.go_cpu_seconds,cap:data.go_capacity_seconds};
      }server=data;serverHistory.push({at:Date.now(),cpu:cpuPercent,heap:data.heap_bytes,rtt:serverRTT,requests:data.requests});if(serverHistory.length>120)serverHistory.shift();event("Server sample",ms(serverRTT));
    }catch(e){if(enabled&&fetchAbort===ctrl&&!document.hidden)serverError="Server sample failed: "+e.message;}
    finally{clearTimeout(timeout);if(fetchAbort===ctrl)fetchAbort=null;if(enabled&&!document.hidden)render();}
  }

  function collectExtra(){
    const now=performance.now();
    if(now-lastMem>=5000){lastMem=now;memory.push({at:Math.round(now),heap:performance.memory?.usedJSHeapSize??null,dom:document.getElementsByTagName("*").length,svg:$("historySvg")?.querySelectorAll("*").length||0,animations:document.getAnimations?.().length??null});if(memory.length>120)memory.shift();}
    for(const r of performance.getEntriesByType("resource")){
      if(r.responseEnd<=lastTrace)continue;
      let u;try{u=new URL(r.name);}catch(_){continue;}
      if(u.origin!==location.origin||u.pathname.startsWith("/debug/")||u.pathname.startsWith("/auth/"))continue;
      const name=u.pathname.startsWith("/assets/")?"Artwork":u.pathname.startsWith("/badges/")?"Badge":u.pathname.slice(0,90);
      const phase=(r.serverTiming||[]).map(x=>x.name+" "+fmt(x.duration)+"ms").join(" · ");
      traces.push({name,ms:r.duration,ttfb:r.responseStart&&r.requestStart?r.responseStart-r.requestStart:null,phase});if(traces.length>80)traces.shift();
      event("Request completed",name+" · "+ms(r.duration));
    }lastTrace=now;
  }
  function summary(){
    const interval=observedFrameInterval();
    return {version:version(),date:new Date().toISOString(),frame:{
      ...stats(recent),observedIntervalMS:interval,estimatedMissedIntervals:missedIntervals(recent,interval)
    },browserRendering:{
      longTasks:observer?longTasks:null,longTaskMS:observer?longTaskMS:null,
      longAnimationFrames:loafObserver?loafCount:null,longestAnimationFrameMS:loafObserver&&loafCount?loafMax:null,
      longestRenderToFrameEndMS:longestRender,layoutShifts:shiftObserver?shiftCount:null,worstLayoutShift:worstShift
    },effects:[...records.values()].map(r=>({
      name:r.name,js:stats(r.js),frames:stats(r.frames),slow:r.slow,totalFrames:r.totalFrames,
      stageDurationMS:r.phaseMS,estimatedMissedIntervals:missedIntervals(r.frames,interval)
    })),phases:phaseTimings.slice(),benchmark:bench};
  }
  function report(){return {...summary(),device:device(),network:networkText(),server,serverRTT,cpuPercent,timeline:timeline.slice(),traces:traces.slice(),memory:memory.slice(),serverHistory:serverHistory.slice(),baseline,isolation,startup:startupProfile(),login:loginProfile(),faults:faults.slice(),incidents:incidents.slice(),selfTest:selfResult,stress:stressResult,controlledTests:{injection:injectResult,suite:suiteResult,actions:actions.slice(),cleanup:cleanupResults.slice(),safeMode:document.documentElement.classList.contains("debug-safe")},functional:{health:healthSummary(),issues:[...issues.values()],requests:requests.slice(),validation,recovery:recovery.slice(),tasks:[...tasks.values()],listeners:[...listeners.entries()]}};}
  function renderExtra(){
    const f=stats(recent),ranked=[...records.values()].map(r=>({name:r.name,j:stats(r.js),f:stats(r.frames)})).sort((a,b)=>b.f.p95-a.f.p95),notes=[];
    const sorted=recent.slice().sort((a,b)=>a-b),budget=sorted.length>=30?sorted[Math.floor(sorted.length*.15)]:null;
    if(budget)notes.push("Observed fast-frame budget: "+ms(budget)+" (approx. "+fmt(1000/budget,0)+" Hz; not physical refresh rate).");
    if(f.count>30&&budget&&f.p95>budget*1.5)notes.push("Frame budget pressure: p95 "+ms(f.p95)+".");
    for(const r of ranked.filter(r=>r.j.p95>5))notes.push("High JS cost: "+r.name+" · "+ms(r.j.p95));
    const lag=ranked.find(r=>r.f.count>=10&&r.f.p95>25);if(lag)notes.push("Largest correlated delay: "+lag.name+". Compare using isolation; not proven cause.");
    if(serverRTT>500)notes.push("High API round trip; inspect request phases/cache.");
    if(memory.length>=6){const a=memory[0],z=memory[memory.length-1];if(z.dom-a.dom>100)notes.push("DOM grew "+(z.dom-a.dom)+" nodes. Check repeated cleanup.");if(a.heap!==null&&z.heap!==null&&z.heap-a.heap>16*1048576)notes.push("Heap growth "+mb(z.heap-a.heap)+"; GC/cache growth is not proof of leakage.");}
    if(baseline){notes.push("Saved baseline "+baseline.version+" · "+baseline.date);if(f.count>10&&baseline.frame?.count>10)notes.push("Frame p95 difference "+fmt(f.p95-baseline.frame.p95)+" ms (same device/workload only).");for(const r of ranked){const old=baseline.effects?.find(x=>x.name===r.name);if(old?.frames.count&&r.f.count)notes.push(r.name+": "+fmt(r.f.p95-old.frames.p95)+" ms vs baseline");}}
    notes.push("Build "+version()+" · isolation "+(isolation||"off"));
    if(labTab==="failures")renderFailures();
    if(labTab==="overview")$("perfInsights").textContent=notes.join("\n");
    if(labTab==="tools")renderControlled();
    if(labTab==="tools")$("perfBenchResult").textContent=benchmarking?"Running standard rank previews…":bench?JSON.stringify(bench,null,2):"Benchmark: 4 rank transitions, excluding SSL.";
    if(labTab==="timeline"){const filter=$("perfFilter").value;const visible=timeline.filter(x=>!filter||x.kind.startsWith(filter)).slice().reverse();rows("perfTimeline",visible.length?visible.map(x=>[fmt(x.at/1000,2)+"s",x.kind,x.detail]):[["—","No matching events",""]]);}
    if(labTab==="server")rows("perfTrace",traces.slice(-12).reverse().map(x=>[x.name,ms(x.ms),ms(x.ttfb),x.phase||"Unavailable"]));
    const m=memory[memory.length-1],a=memory[0],q=serverHistory[serverHistory.length-1];
    if(labTab==="rendering")$("perfRendering").textContent=[
      "Long tasks (50 ms or more): "+(observer?longTasks+" · "+ms(longTaskMS)+" total":"Unavailable"),
      "Long animation frames (50 ms or more): "+(loafObserver?loafCount+(loafCount?" · worst "+ms(loafMax):""):"Unavailable"),
      "Longest render start to frame end among long frames: "+ms(longestRender),
      "Layout shifts without recent input: "+(shiftObserver?shiftCount+(shiftCount?" · largest "+fmt(worstShift,3):""):"Unavailable"),
      "Frame intervals come from requestAnimationFrame. GPU time and presentation timestamps are unavailable."
    ].join("\n");
    if(labTab==="rendering")$("perfTrend").textContent=["Local samples: "+memory.length+" · server samples: "+serverHistory.length,m?"DOM "+m.dom+" (change "+(m.dom-a.dom)+") · SVG "+m.svg+" · active animations "+(m.animations??"Unavailable"):"No memory samples",m?"JS heap "+mb(m.heap):"",q?"Latest server heap "+mb(q.heap)+" · CPU "+fmt(q.cpu)+"% · RTT "+ms(q.rtt):"No server samples"].filter(Boolean).join("\n");
  }
  function workspace(){
    if(!enabled)return;
    if(debugTest){try{sessionStorage.setItem("rlLastStartupReport",JSON.stringify(report()));}catch(_){}location.assign("/debug");return;}
    if(debugEntry){location.assign("/debug/test");return;}
    $("perfDashboard").classList.toggle("perf-compact");
  }
  $("perfWorkspace")?.addEventListener("click",workspace);
  $("perfCompact")?.addEventListener("click",()=>$("perfDashboard").classList.toggle("perf-compact"));
  $("perfTheme")?.addEventListener("click",()=>openThemeModal());
  $("perfLoginTheme")?.addEventListener("click",()=>openThemeModal());
  $("perfIsolation")?.addEventListener("change",e=>{isolation=e.target.value;document.documentElement.classList.toggle("perf-isolate-css",isolation==="css");event("Isolation",isolation||"Off");});
  $("perfBaseline")?.addEventListener("click",()=>{baseline=summary();try{localStorage.setItem("rlPerfBaseline",JSON.stringify(baseline));event("Baseline","Saved locally");}catch(_){event("Baseline","Storage unavailable");}render();});
  $("perfClearBase")?.addEventListener("click",()=>{baseline=null;try{localStorage.removeItem("rlPerfBaseline");}catch(_){}render();});
  $("perfDownload")?.addEventListener("click",()=>{const blob=new Blob([JSON.stringify(report(),null,2)],{type:"application/json"}),url=URL.createObjectURL(blob),a=document.createElement("a");a.href=url;a.download="rl-performance-"+Date.now()+".json";a.click();setTimeout(()=>URL.revokeObjectURL(url),1000);});
  document.addEventListener("click",e=>{if(!enabled||e.target.closest("#perfDashboard,#perfLogin,#themeModal"))return;const b=e.target.closest("button");if(b)event("Interaction",b.dataset.rankExample||b.dataset.historyRange||b.dataset.historyMode||b.id||"button");},true);
  for(const type of ["pointerdown","pointerup","pointercancel"])document.addEventListener(type,e=>{if(enabled&&e.target.closest("#historySvg,#historyPlot"))event("Chart",type);},true);
  window.addEventListener("error",e=>fault(e.message?"JavaScript exception":"Resource failure",e.error,e.filename,e.lineno),true);
  window.addEventListener("unhandledrejection",e=>fault("Promise rejection",e.reason));
  $("perfBench")?.addEventListener("click",async()=>{
    if(!enabled||benchmarking||isolation||suiteBusy||replayingActions||stressActive)return;
    if(debugEntry){event("Benchmark","Open Test website first");return;}
    const token=++benchRun;benchmarking=true;bench=null;const results=[];
    try{const d=$("rankAnimationExamples")?.closest("details");if(d)d.open=true;
      for(const [key,wait] of [["league",2100],["tier",1700],["down",2100],["leagueDown",2900]]){
        if(!enabled||token!==benchRun||document.hidden)break;
        const button=document.querySelector('[data-rank-example="'+key+'"]');if(!button)continue;
        const name=key==="leagueDown"?"Rank league-down":"Rank "+key;records.delete(name);active.delete(name);button.click();
        await new Promise(resolve=>setTimeout(resolve,wait));
        if(!enabled||token!==benchRun||document.hidden)break;
        const r=records.get(name);results.push({effect:name,frame:r?stats(r.frames):null,js:r?stats(r.js):null,slow:r?.slow??0});event("Benchmark stage",name);
      }
      if(token===benchRun){bench={version:version(),completed:results.length===4,results};event("Benchmark","Finished "+results.length+"/4");}
    }finally{if(token===benchRun){benchmarking=false;render();}}
  });

  function componentChecks(){
    const out=[],add=(name,state,detail)=>out.push({name,state,detail});
    const dashboardIDs=["refresh","status","error","historySvg","historyMiniSvg","rankAnimationSample"];
    const expected=debugEntry?[]:dashboardIDs;
    for(const id of [...expected,"themeModal","loadingScreen","perfDashboard"])add("DOM "+id,$(id)?"PASS":"FAIL",$(id)?"Present":"Missing");
    const ids=[...document.querySelectorAll("[id]")].map(x=>x.id),unique=new Set(ids);
    add("Unique DOM IDs",ids.length===unique.size?"PASS":"FAIL",ids.length+" elements / "+unique.size+" unique");
    const boot=window.rlBoot?.state;
    add("Boot guard",!boot?"FAIL":boot.recovered?"WARN":boot.ready?"PASS":"PENDING",boot?.reason||"Startup lifecycle");
    add("Frame sampler",recent.length?"PASS":"PENDING",recent.length+" samples");
    add("Server telemetry",serverError?"FAIL":server?"PASS":"PENDING",serverError||"Authenticated endpoint");
    if(debugTest&&boot?.ready)add("Loader released",$("loadingScreen")?.classList.contains("loader-hidden")?"PASS":"FAIL","Expected hidden after reveal");
    return out;
  }
  function renderFailures(){
    $("perfCleanup").textContent=cleanupResults.length?cleanupResults.slice(-12).map(x=>x.name+" · DOM delta "+x.domDelta+" · animation delta "+(x.animationDelta??"unknown")+" · visible theme overlays "+x.overlays).join("\n")+"\nChanges are observations; overlapping effects may change counts.":"No completed cleanup comparisons yet.";

    const health=healthSummary();
    $("perfHealthScore").textContent=(health.score==null?"Pending":health.score+" / 100")+" · "+health.measured+" measured checks · "+health.pending+" pending\nWarnings count as half credit; unknown dependencies are excluded.";
    $("perfAPIHealth").textContent=[validation?"Latest Skills response: "+validation.count+" rows"+(validation.stale?" · cached":""):"No Skills response inspected in this session",...(validation?.errors||[]).map(x=>"FAIL · "+x),...(validation?.warnings||[]).map(x=>"WARN · "+x),...requests.slice(-12).reverse().map(x=>x.path+" · "+x.outcome+" · "+(x.status||"—")+" · "+x.ms+" ms")].join("\n");
    $("perfDependencies").textContent=["Browser / network: "+(navigator.onLine?"Online":"Offline"),"Render: "+(serverError?"Telemetry failed":server?"Responding":"Unknown"),"PsyNet / game connection: "+(server?.game_connected===true?"Connected":server?.game_connected===false?"Disconnected":"Unknown / busy"),"Stats cache: "+(server?.cache?.last_refresh_failed?"Refresh failed":server?.cache?.available?"Available":"Unknown"),"Peak sync: "+(server?.cache?.peak_status||"unknown"),...Object.entries(server?.dependencies||{}).map(([key,v])=>key+" · "+(v.last_ok?"OK":"FAILED")+" · "+fmt(v.last_ms)+" ms · "+v.failures+"/"+v.count+" failures · "+v.at),"Bridge metrics include Worker/D1 round trips; cannot isolate D1 execution time."].join("\n");
    $("perfUIState").textContent=uiChecks.map(x=>x.level+" · "+x.key+" — "+x.detail).join("\n");
    $("perfResources").textContent=["Tracked operations: "+tasks.size,...[...tasks.values()].map(x=>x.name+" · "+ms(performance.now()-x.start)+" / "+ms(x.deadline)),...Array.from(listeners,([k,v])=>"Listener registrations "+k+": "+v+(v>1?" (inspect duplicates)":"")),"Scope: selected application operations and listener registrations only; not a browser-wide inventory."].join("\n");
    const recentIncident=incidents[incidents.length-1];
    $("perfAnalysis").textContent=[...Array.from(issues.values(),x=>x.level+" · "+x.key+" — "+x.detail),lastOutcome||"No request outcome yet",...recovery.slice(-8).map(x=>"CLEARED · "+x.key+" at "+x.at+" ms"),recentIncident?"Latest incident: "+recentIncident.reason+" · "+recentIncident.events.length+" preceding events":"No incident","Correlation only; cleared checks do not prove a root cause."].join("\n");
    const profile=startupProfile(),f=stats(profile?.frames||[]),previous=readLocal("rlLastStartupReport");
    $("perfStartup").textContent=[debugTest?"Current startup":"Last recorded startup",...(profile?.milestones||[]).map(x=>x.at+" ms · "+x.name),f.count?"Intro frames "+f.count+" · p95 "+ms(f.p95)+" · max "+ms(f.max):"No intro samples yet",profile?.state?.bootMs!=null?"Boot duration "+ms(profile.state.bootMs):"Boot duration pending",profile?.state?.recovered?"Recovery: "+profile.state.reason:""].filter(Boolean).join("\n");
    const login=loginProfile();
    const authFrames=stats(login?.frames||[]);
    $("perfLoginTrace").textContent=login?[
      ...(login.milestones||[]).map(x=>x.at+" ms · "+x.name),
      authFrames.count?"Sampled "+authFrames.count+" frame intervals · p95 "+ms(authFrames.p95):"No sign-in frame samples"
    ].join("\n"):"No recent sign-in profile available in this tab.";
    $("perfHealth").textContent=componentChecks().map(x=>x.state+" · "+x.name+" — "+x.detail).join("\n")+(selfResult?"\n"+selfResult.summary:"");
    const anim=document.getAnimations?.()||[];
    const overdue=anim.filter(a=>{const timing=a.effect?.getComputedTiming?.();return a.playState==="running"&&a.playbackRate>0&&Number.isFinite(timing?.endTime)&&Number(a.currentTime)>timing.endTime+2000;});
    const first=memory[0],last=memory[memory.length-1];
    $("perfLifecycle").textContent=["Active Web Animations: "+anim.length,"Overdue finite animations (heuristic): "+overdue.length,"DOM change: "+(first&&last?last.dom-first.dom:"No samples"),"Tracked effect windows: "+active.size,"Timer/listener counts: not instrumented globally."].join("\n");
    const list=faults.length?faults:previous?.faults||[];
    $("perfFaults").textContent=(list.length?list.slice(-10).map(x=>x.at+" ms · "+x.kind+" · "+x.name+" "+x.source+":"+x.line+"\n"+(x.stack||[]).join("\n")).join("\n\n"):"No captured exceptions")+"\nStartup error count: "+(profile?.state?.errors||0)+"\nIncident snapshots: "+incidents.length;
    $("perfStressResult").textContent=stressActive?"Running repeated rank tests…":stressResult?JSON.stringify(stressResult,null,2):"No stress test results.";
  }
  $("perfSelfTest")?.addEventListener("click",()=>{const checks=componentChecks();selfResult={checks,summary:checks.filter(x=>x.state==="PASS").length+"/"+checks.length+" passed; "+checks.filter(x=>x.state==="FAIL").length+" failed; remaining pending/warnings."};event("Self-test",selfResult.summary);render();});
  $("perfIncident")?.addEventListener("click",()=>{captureIncident("Manual capture");render();});
  $("perfClearIncidents")?.addEventListener("click",()=>{incidents.length=faults.length=0;try{sessionStorage.removeItem("rlIncidents");sessionStorage.removeItem("rlLastStartupReport");}catch(_){}render();});
  $("perfRetest")?.addEventListener("click",()=>{if(enabled)location.assign("/debug/test");});
  $("perfStopStress")?.addEventListener("click",()=>{stressToken++;});
  $("perfStress")?.addEventListener("click",async()=>{
    if(!debugTest||!enabled){stressResult={message:"Open Test website, then expand the lab."};render();return;}
    if(stressActive||benchmarking||isolation||suiteBusy||replayingActions)return;
    stressActive=true;const token=++stressToken,startDOM=document.querySelectorAll("main *").length,results=[];
    const details=$("rankAnimationExamples")?.closest("details");if(details)details.open=true;
    try{for(let i=0;i<3;i++)for(const key of ["tier","down","leagueDown"]){
      if(!enabled||document.hidden||token!==stressToken)return;
      const b=document.querySelector('[data-rank-example="'+key+'"]');if(!b)continue;b.click();
      await new Promise(r=>setTimeout(r,2900));if(!enabled||token!==stressToken)return;
      results.push({key,dom:document.querySelectorAll("main *").length,animations:document.getAnimations?.().length??null});event("Stress test",results.length+"/9 transitions");
    }}finally{stressActive=false;stressResult={completed:results.length,initialDOM:startDOM,finalDOM:document.querySelectorAll("main *").length,results};if(enabled)render();}
  });
  window.addEventListener("pagehide",()=>{if(debugTest&&enabled){try{sessionStorage.setItem("rlLastStartupReport",JSON.stringify(report()));}catch(_){}}});

  function renderControlled(){
    $("perfInjectResult").textContent=injectResult?JSON.stringify(injectResult,null,2):"No injected failure.";
    $("perfFunctionalResult").textContent=suiteBusy?"Running functional suite…":suiteResult?JSON.stringify(suiteResult,null,2):"No suite results.";
    $("perfReplayResult").textContent=(recording?"Recording":replayingActions?"Replaying":"Idle")+" · "+actions.length+" recorded actions\n"+actionResult;
    $("perfRecord").textContent=recording?"Stop recording":"Record";
  }
  $("perfSafe")?.addEventListener("click",()=>{if(enabled)location.assign("/debug/test?safe=1");});
  $("perfNormal")?.addEventListener("click",()=>{if(enabled)location.assign("/debug/test");});
  $("perfInject")?.addEventListener("click",async()=>{
    if(!testAllowed()||$("refresh").disabled){injectResult={message:"Open Test website, wait for startup, then expand lab."};render();return;}
    const mode=$("perfInjectMode").value;injected=mode;suiteBusy=true;
    try{const result=await loadStats(false);injectResult={mode,expectedFailure:!result.success,refreshReleased:!$("refresh").disabled,errorShown:$("error").children.length>0,status:result.status};}
    finally{injected="";suiteBusy=false;if(enabled)render();}
  });
  $("perfRestore")?.addEventListener("click",async()=>{
    if(!testAllowed()||$("refresh").disabled)return;
    suiteBusy=true;try{const result=await loadStats(false);injectResult={...injectResult,recovery:result.success,refreshReleased:!$("refresh").disabled};if(result.success)for(const k of [...issues.keys()])if(k.startsWith("Simulation / "))resolveIssue(k);}finally{suiteBusy=false;if(enabled)render();}
  });
  $("perfFunctionalRun")?.addEventListener("click",async()=>{
    if(!testAllowed()||$("refresh").disabled){suiteResult={message:"Open Test website and wait for startup."};render();return;}
    suiteBusy=true;const token=++actionToken,results=[];
    const add=(name,ok,detail="")=>results.push({name,result:ok?"PASS":"FAIL",detail});
    const activeRun=()=>enabled&&token===actionToken&&!document.hidden;
    const click=selector=>{const b=document.querySelector(selector);if(!b||b.disabled)return false;b.click();return true;};
    try{
      const chart=$("mmrPreview"),details=chart?.closest("details");if(details)details.open=true;
      const rankDetails=$("rankAnimationExamples")?.closest("details");if(rankDetails)rankDetails.open=true;
      const range=document.querySelector('[data-history-range][aria-pressed="true"]');
      const alternate=range?.dataset.historyRange==="1"?"7":"1";
      const selected='[data-history-range="'+alternate+'"]';
      if(!activeRun())return;
      add("Chart range selection",click(selected)&&document.querySelector(selected)?.getAttribute("aria-pressed")==="true");await wait(650);
      if(!activeRun())return;
      click("#historyZoomReset");await wait(600);click("#historyZoomIn");await wait(650);
      if(!activeRun())return;
      add("Graph zoom",!!$("historySvg")?.querySelector("*")&&!$("historyZoomReset")?.disabled,"Structural check; not pixel comparison");
      const toggle=$("historyCompare"),before=toggle?.getAttribute("aria-pressed");add("Compare toggle",click("#historyCompare")&&toggle?.getAttribute("aria-pressed")!==before);if(toggle)toggle.click();
      click("#historyZoomReset");await wait(600);if(range)range.click();
      if(!activeRun())return;
      add("Theme dialog opens",click("#themeToggle")&&$("themeModal")?.classList.contains("open"));closeThemeModal();add("Theme dialog closes",!$("themeModal")?.classList.contains("open"));
      add("Rank preview starts",click('[data-rank-example="tier"]'));await wait(1900);
      if(!activeRun())return;
      add("Rank preview rendered",!!$("rankAnimationSample")?.querySelector(".mode-rank"));
      add("Refresh control ready",!$("refresh").disabled);
      add("Loader released",$("loadingScreen")?.classList.contains("loader-hidden"));
    }finally{suiteBusy=false;suiteResult={completed:activeRun(),results};if(enabled)render();}
  });
  $("perfRecord")?.addEventListener("click",()=>{
    if(!enabled||!debugTest||replayingActions)return;
    recording=!recording;if(recording){actions=[];actionStart=performance.now();actionResult="Use chart or rank preview controls; maximum 60 actions.";}
    else {actionResult="Recording stopped.";try{sessionStorage.setItem("rlReplayActions",JSON.stringify(actions));}catch(_){}}
    render();
  });
  document.addEventListener("click",e=>{
    if(!recording||!enabled||!debugTest||suiteBusy||replayingActions)return;
    const selector=allowedAction(e.target.closest("button"));if(!selector)return;
    actions.push({selector,at:Math.round(performance.now()-actionStart)});if(actions.length>=60){recording=false;try{sessionStorage.setItem("rlReplayActions",JSON.stringify(actions));}catch(_){}}
  },true);
  $("perfReplay")?.addEventListener("click",async()=>{
    if(!testAllowed()||recording)return;
    if(!actions.length){const old=readLocal("rlReplayActions");if(Array.isArray(old))actions=old.slice(0,60);}
    if(!actions.length){actionResult="No recorded controls.";render();return;}
    replayingActions=true;const token=++actionToken;let prev=0,done=0;
    try{for(const a of actions){
      await wait(Math.min(5000,Math.max(100,Number(a.at)-prev||100)));if(!enabled||token!==actionToken||document.hidden)break;prev=Number(a.at)||0;
      let button;try{button=document.querySelector(a.selector);}catch(_){continue;}
      if(allowedAction(button)!==a.selector||button.disabled)continue;
      const details=button.closest("details");if(details)details.open=true;button.click();done++;
    }}finally{replayingActions=false;actionResult=done+"/"+actions.length+" actions replayed. Delays capped at 5 s.";if(enabled)render();}
  });
  $("perfStopReplay")?.addEventListener("click",()=>{actionToken++;});
  function reset(){recent.length=phaseTimings.length=0;phaseStarted=performance.now();records.clear();active.clear();loafCount=loafMax=shiftCount=0;longestRender=worstShift=null;timeline.length=traces.length=memory.length=serverHistory.length=0;last=0;longTasks=longTaskMS=eventMax=overlapFrames=0;if(enabled)render();}
  function open(){
    if(enabled)return;baseline=loadBaseline();const saved=readLocal("rlIncidents");if(Array.isArray(saved)&&!incidents.length)incidents.push(...saved.slice(-8));if(debugTest){testing=true;$("perfWorkspace").textContent="Back to debug";$("perfDashboard").classList.add("perf-compact");}$("perfLogin").hidden=true;enabled=true;$("perfDashboard").hidden=false;$("perfOpen").setAttribute("aria-expanded","true");
    if(typeof PerformanceObserver==="function"){
      if(PerformanceObserver.supportedEntryTypes?.includes("longtask")){
        observer=new PerformanceObserver(list=>{for(const x of list.getEntries()){longTasks++;longTaskMS+=x.duration;}});
        observer.observe({type:"longtask",buffered:debugTest||loginRequired});
      }
      if(PerformanceObserver.supportedEntryTypes?.includes("long-animation-frame")){
        loafObserver=new PerformanceObserver(list=>{
          for(const frame of list.getEntries()){
            loafCount++;
            loafMax=Math.max(loafMax,frame.duration);
            if(frame.renderStart>0)
              longestRender=Math.max(longestRender??0,frame.startTime+frame.duration-frame.renderStart);
          }
        });
        loafObserver.observe({type:"long-animation-frame",buffered:debugTest||loginRequired});
      }
      if(PerformanceObserver.supportedEntryTypes?.includes("layout-shift")){
        shiftObserver=new PerformanceObserver(list=>{
          for(const shift of list.getEntries()){
            if(shift.hadRecentInput)continue;
            shiftCount++;
            worstShift=Math.max(worstShift??0,shift.value);
          }
        });
        shiftObserver.observe({type:"layout-shift",buffered:debugTest||loginRequired});
      }
      try{eventObserver=new PerformanceObserver(list=>{for(const x of list.getEntries())eventMax=Math.max(eventMax,x.duration);});eventObserver.observe({type:"event",durationThreshold:16});}catch(_){eventObserver=null;}
    }
    mountHUD();if(hud)hud.hidden=true;
    window.rlBoot?.delegateFrames?.(true);
    uiAt=performance.now();
    if(!document.hidden){raf=requestAnimationFrame(tick);refreshWhenReady();}
    timer=setInterval(refresh,15000);
    render();
  }
  function refreshWhenReady(){
    const boot=window.rlBoot?.state;
    if(!debugTest||boot?.ready||boot?.recovered)void refresh();
  }
  document.addEventListener("rl:boot-ready",()=>{if(debugTest)void refresh();});
  document.addEventListener("rl:boot-recovered",()=>{if(debugTest)void refresh();});
  function close(){window.rlBoot?.delegateFrames?.(false);setPhase("");sampledPhase="";actionToken++;recording=false;injected="";cleanupPending.clear();if(hud)hud.hidden=true;hudRecent.length=0;hudWasFX=false;stressToken++;benchRun++;benchmarking=false;isolation="";document.documentElement.classList.remove("perf-isolate-css");$("perfIsolation").value="";enabled=false;cancelAnimationFrame(raf);raf=0;clearInterval(timer);last=0;active.clear();if(fetchAbort)fetchAbort.abort();fetchAbort=null;observer?.disconnect();eventObserver?.disconnect();loafObserver?.disconnect();shiftObserver?.disconnect();observer=eventObserver=loafObserver=shiftObserver=null;$("perfDashboard").hidden=true;$("perfOpen").setAttribute("aria-expanded","false");}
  document.addEventListener("visibilitychange",()=>{if(!enabled)return;cancelAnimationFrame(raf);raf=0;last=0;sampledPhase="";window.rlBoot?.resetFrame?.();active.clear();if(document.hidden){if(hud)hud.hidden=true;if(fetchAbort)fetchAbort.abort();}else{raf=requestAnimationFrame(tick);refreshWhenReady();}});
  $("perfOpen")?.addEventListener("click",()=>enabled?close():checkSession());$("perfClose")?.addEventListener("click",close);$("perfRefresh")?.addEventListener("click",refresh);$("perfReset")?.addEventListener("click",reset);
  $("perfCopy")?.addEventListener("click",async()=>{try{await navigator.clipboard.writeText(JSON.stringify(report(),null,2));$("perfStatus").textContent="Report copied.";}catch(_){$("perfStatus").textContent="Clipboard unavailable on this browser.";}});
  let authBusy=false;
  function showLogin(message=""){if(debugTest){location.replace("/debug");return;}if(debugEntry){document.documentElement.classList.add("debug-entry");testing=false;$("perfWorkspace").textContent="Test website";} $("perfLogin").hidden=false;$("perfLoginStatus").textContent=message;}
  async function checkSession(){
    if(authBusy)return;authBusy=true;
    try{const r=await fetch("/debug/session",{cache:"no-store",credentials:"same-origin"});if(!r.ok)throw Error("HTTP "+r.status);const data=await r.json();if(data.authenticated)open();else showLogin(data.configured?"Sign in with your owner credentials.":"Set DEBUG_USERNAME and DEBUG_PASSWORD in Render Environment.");}
    catch(_){showLogin("Could not check owner session.");}finally{authBusy=false;}
  }
  $("perfLoginClose")?.addEventListener("click",()=>{$("perfLogin").hidden=true;$("perfPassword").value="";});
  $("perfLoginForm")?.addEventListener("submit",async e=>{
    e.preventDefault();if(authBusy)return;authBusy=true;
    const field=$("perfPassword"),username=$("perfUser").value,password=field.value;field.value="";
    $("perfLoginStatus").textContent="Signing in…";
    window.rlBoot?.mark?.("Sign-in request");
    window.rlBoot?.signIn?.(true);
    try{
      const r=await fetch("/debug/login",{method:"POST",headers:{"Content-Type":"application/json"},credentials:"same-origin",body:JSON.stringify({username,password})});
      const data=await r.json();
      if(!r.ok)throw Error(data.error||"Login failed");
      window.rlBoot?.mark?.("Sign-in accepted");
      window.rlBoot?.ready();
      if(siteEntry||location.pathname==="/debug/test"){location.reload();return;}
      open();
    }catch(err){
      window.rlBoot?.mark?.("Sign-in failed");
      $("perfLoginStatus").textContent=err.message;
    }finally{
      window.rlBoot?.signIn?.(false);
      authBusy=false;
    }
  });
  $("perfLogout")?.addEventListener("click",async()=>{
    try{
      const r=await fetch("/debug/logout",{method:"POST",credentials:"same-origin"});
      if(!r.ok)throw Error("Logout failed");
      close();
      location.reload();
    }catch(_){$("perfStatus").textContent="Logout failed; retry.";}
  });
  if(document.documentElement.classList.contains("debug-authorized"))open();
  else if(debugTest){open();event("Startup","Full intro test");}
  return{begin,cost,wrap,setPhase,fault,validateSkills,networkResult,taskStart,taskEnd,trackedTimeout,cancelTracked,listen,skillsFetch,simulationMode,isolated:key=>enabled&&isolation===key};
})();

window.rlBoot?.mark?.("Application initialized");
const DASH = "\u2014";
const LOADER_MS = 2800; // Matches the cake loader clock.
const reduceMotion = document.documentElement.classList.contains("debug-safe") || !!(window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches);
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
const PREF_UNLOCK_KEY = "rlUnlockedThemes";
const PREF_THEME_KEY = "rlTheme";
const SECRET_THEMES = ["kaoruko","naruto"];
const THEME_COLORS = {bw:"#050505", kaoruko:"#e6d0d6", naruto:"#030303"};

function preferenceGet(key) {
  try {
    const saved=localStorage.getItem(key);
    if(saved!==null) return saved;
  } catch (_) {}
  try {
    const previous=sessionStorage.getItem(key);
    if(previous!==null) {
      try { localStorage.setItem(key,previous); } catch (_) {}
    }
    return previous;
  } catch (_) { return null; }
}
function preferenceSet(key,value) {
  try { localStorage.setItem(key,value); } catch (_) {}
  try { sessionStorage.setItem(key,value); } catch (_) {}
}
function unlockedThemes() {
  const raw=preferenceGet(PREF_UNLOCK_KEY);
  const list=raw?raw.split(","):[];
  if(preferenceGet("rlThemeUnlocked")==="1" && list.indexOf("kaoruko")<0) list.push("kaoruko");
  return list.filter(t=>SECRET_THEMES.indexOf(t)>=0);
}
function unlockTheme(name) {
  const list=unlockedThemes();
  if(list.indexOf(name)<0) list.push(name);
  preferenceSet(PREF_UNLOCK_KEY,list.join(","));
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
function prepareThemeArtwork(name) {
  const background=document.querySelector(".bg-"+name);
  if(background)background.classList.add("art-requested");
  if(document.documentElement.classList.contains("debug-entry"))return;
  const peak=document.querySelector(".peak-art-"+name);
  if(!peak || peak.hasAttribute("src"))return;
  peak.src=peak.dataset.src;
  return peak.decode?.().catch(()=>{});
}
function applyTheme(name) {
  const next=SECRET_THEMES.indexOf(name)>=0 && isUnlocked(name) ? name : "bw";
  prepareThemeArtwork(next);
  document.documentElement.setAttribute("data-theme",next);
  preferenceSet(PREF_THEME_KEY,next);
  const meta=document.querySelector('meta[name="theme-color"]');
  if(meta) meta.setAttribute("content",THEME_COLORS[next]);
  updatePicker();
  syncEmbers();
}

/* ---------- Chakra particles (hidden dark theme only) ---------- */
const embersCanvas=document.getElementById("embers");
let embersCtx, chakra=[], embersRAF=0, embersLast=0, embersStop=0, ew=0, eh=0;
let narutoIntroCovered=currentTheme()==="naruto" && !document.documentElement.matches(".debug-entry,.debug-safe");
function uncoverNarutoBackground() {
  narutoIntroCovered=false;
  document.documentElement.classList.remove("naruto-intro-covered");
  syncEmbers();
}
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
  if(rlPerf.isolated("embers")){embersRAF=requestAnimationFrame(emberFrame);return;}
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
emberFrame=rlPerf.wrap("Theme embers",emberFrame);
function syncEmbers() {
  const on=currentTheme()==="naruto" && !narutoIntroCovered && !reduceMotion && !document.hidden;
  if(on) {
    clearTimeout(embersStop);
    embersStop=0;
    if(!embersRAF) {
      embersCtx ||= embersCanvas.getContext("2d");
      if(!embersCtx)return;
      sizeEmbers();
      chakra=Array.from({length:Math.round(Math.min(44,Math.max(22,ew/32)))},newChakra);
      embersLast=performance.now();
      embersRAF=requestAnimationFrame(emberFrame);
      embersCanvas.classList.add("on");
    }
  } else if(embersRAF) {
    cancelAnimationFrame(embersRAF);
    embersRAF=0;
    chakra=[];
    // Keep the last frame during the opacity transition, then release the backing store.
    embersCanvas.classList.remove("on");
    embersStop=setTimeout(()=>{
      embersStop=0;
      embersCanvas.width=0;
      embersCanvas.height=0;
    },850);
  }
}
document.addEventListener("visibilitychange",syncEmbers);
window.addEventListener("resize",()=>{if(embersRAF)sizeEmbers();});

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
  rlPerf.begin("Theme transition",DUR);
  render=rlPerf.wrap("Theme transition",render);
  return new Promise((resolve,reject)=>{
    const {canvas,ctx,w,h}=fxSetup();
    const state={};
    let start=null,fired=false,finished=false,raf=0,watchdog=0;
    function swap(){
      if(fired)return;
      fired=true;
      onPeak();
    }
    function finish(error){
      if(finished)return;
      finished=true;
      cancelAnimationFrame(raf);
      clearTimeout(watchdog);
      canvas.style.display="none";
      canvas.width=canvas.height=0;
      if(error){reject(error);return;}
      try{swap();resolve();}catch(err){reject(err);}
    }
    function frame(ts) {
      if(start===null)start=ts;
      const t=ts-start;
      try{
        render(ctx,w,h,Math.min(t,DUR),state);
        if(t>=SWAP)swap();
        if(t<DUR)raf=requestAnimationFrame(frame);else finish();
      }catch(err){finish(err);}
    }
    watchdog=setTimeout(finish,DUR+1500);
    raf=requestAnimationFrame(frame);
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
  if(p!==fx.lastOpen){
    fx.lastOpen=p;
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
  }
  const s=fx.stampT===null?0:clamp01((now-fx.stampT)/380);
  if(s!==fx.lastStamp){
    fx.lastStamp=s;
    fx.hanko.style.opacity=String(s);
    fx.hanko.style.transform="scale("+(1.3-.3*easeOut(s,3)).toFixed(3)+")";
  }
}
function tween(ms,fn) {
  return new Promise((resolve,reject)=>{
    let start=null;
    function step(ts) {
      if(start===null) start=ts;
      const u=clamp01((ts-start)/ms);
      try{fn(u,ts);}catch(err){reject(err);return;}
      if(u<1)requestAnimationFrame(step);else resolve();
    }
    requestAnimationFrame(step);
  });
}
/* Resolves once the freshly applied theme has really finished: two frames, all CSS transitions
   (the palette animates for 800 ms), artwork decoded, fonts ready. 3 s safety cap. */
function themeSettled(artwork) {
  return new Promise(resolve=>{
    let first=0,second=0,padding=0,done=false;
    function finish(){
      if(done)return;
      done=true;
      clearTimeout(watchdog);
      clearTimeout(padding);
      cancelAnimationFrame(first);
      cancelAnimationFrame(second);
      resolve();
    }
    const watchdog=setTimeout(finish,3000);
    first=requestAnimationFrame(()=>{
      second=requestAnimationFrame(async()=>{
        const waits=[artwork];
        if(document.getAnimations && typeof CSSTransition!=="undefined") {
          document.getAnimations().forEach(a=>{if(a instanceof CSSTransition)waits.push(a.finished);});
        }
        if(document.fonts)waits.push(document.fonts.ready);
        await Promise.allSettled(waits);
        if(!done)padding=setTimeout(finish,120);
      });
    });
  });
}
async function playScroll(onPeak,artwork) {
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
    await Promise.all([tween(SC_HOLD,(u,ts)=>renderScroll(fx,1,ts)),themeSettled(artwork)]);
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
let fxCake;
const RB_HEAD=1600,RB_RETRACT=2050,RB_EXPAND=2700,RB_HOLD=1100,RB_DUR=4600,RB_SPLIT=.6;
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
  if(fxCake?.complete&&fxCake.naturalWidth) {
    const iw=r*1.45,ih=iw*fxCake.naturalHeight/fxCake.naturalWidth;
    ctx.drawImage(fxCake,-iw/2,-ih/2,iw,ih);
  }
  ctx.restore();
}
function renderRibbon(ctx,w,h,t,st) {
  const revealStart=RB_EXPAND+RB_HOLD;
  if(t>=RB_EXPAND&&t<=revealStart){
    if(!st.covered){
      st.covered=true;
      ctx.fillStyle="#f2bccd";
      ctx.fillRect(0,0,w,h);
    }
    return;
  }
  ctx.clearRect(0,0,w,h);
  const g=st.geometry ||= ribbonGeom(w,h);
  const head=easeOut(t/RB_HEAD,2.2);
  const tail=RB_SPLIT*easeInOut((t-RB_HEAD)/(RB_RETRACT-RB_HEAD));
  const exp=t<RB_EXPAND?easeIn((t-RB_RETRACT)/(RB_EXPAND-RB_RETRACT),2.6):1;
  const rev=easeInOut((t-revealStart)/(RB_DUR-revealStart));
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
    ctx.fillStyle="#f2bccd"; ctx.fillRect(0,0,w,h);
    const hole=g.maxR*rev;
    ctx.globalCompositeOperation="destination-out";
    ctx.beginPath(); ctx.arc(g.cx,g.cy,hole,0,6.2832); ctx.fill();
    ctx.globalCompositeOperation="source-over";
    if(rev>.015&&rev<.98) drawRibbon(ctx,g,RB_SPLIT,1,t,hole/g.R,false,false);
    return;
  }
  const iconScale=t<RB_RETRACT?.82+.18*easeOut((head-.35)/.4,3):1+.04*exp;
  drawCakeIcon(ctx,g,t,cakeA,iconScale);
  if(t<RB_RETRACT) drawRibbon(ctx,g,tail,head,t,1,head<.999,tail>.002);
  else drawRibbon(ctx,g,RB_SPLIT,1,t,ringR/g.R,false,false);
}
function playRibbon(onPeak) {
  const cake=document.querySelector(".cake-img");
  if(!fxCake){
    fxCake=cake?.getAttribute("src")?cake:new Image();
    if(fxCake!==cake){fxCake.decoding="async";fxCake.src=cake.dataset.src;}
  }
  return runFx(renderRibbon,RB_EXPAND,RB_DUR,onPeak);
}
let fxBusy=false;
let queuedTheme;
function applyQueuedTheme(){
  if(!queuedTheme)return;
  const next=queuedTheme;
  queuedTheme=null;
  switchTheme(next);
}
function switchTheme(name) {
  if(fxBusy||(!document.documentElement.classList.contains("debug-entry")&&!(window.rlBoot?.state.ready||window.rlBoot?.state.recovered))){
    queuedTheme=name;
    return;
  }
  if(name===currentTheme())return;
  const artwork=prepareThemeArtwork(name);
  rlPerf.begin("Theme switch "+name,5500);
  if(reduceMotion || SECRET_THEMES.indexOf(name)<0) { applyTheme(name); return; }
  fxBusy=true;
  const effect=name==="naruto"?playScroll:playRibbon;
  const task=rlPerf.taskStart("Theme transition",12000);
  effect(()=>applyTheme(name),artwork)
    .catch(err=>rlPerf.fault("Theme transition failed",err))
    .finally(()=>{fxBusy=false;rlPerf.taskEnd(task);applyQueuedTheme();});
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
  document.body.classList.add("theme-picker-open");
  themeModal.classList.add("open");
  themeModal.setAttribute("aria-hidden","false");
  document.body.classList.add("modal-open");
  showThemeView(isUnlocked()?"pick":"unlock");
}
function closeThemeModal() {
  document.body.classList.remove("theme-picker-open");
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
  if(currentTheme()==="kaoruko"&&!document.documentElement.matches(".debug-entry,.debug-safe")){
    const cake=document.querySelector(".cake-img");
    cake.src=cake.dataset.src;
  }

  rlPerf.listen(document.getElementById("themeToggle"),"click",openThemeModal,false,"Theme selector");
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
  const toggle=document.getElementById("socialToggle");
  if(!toggle)return;
  toggle.addEventListener("click",openSocialModal);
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
// Compare only successful fresh snapshots in this browser tab. No polling.
const previousMMR=new Map(),previousCardTier=new Map();
function rankTransitionKind(oldTier,newTier){
  if(!Number.isInteger(oldTier)||!Number.isInteger(newTier)||oldTier===newTier||oldTier<1||newTier<1)return "mmr";
  if(newTier<oldTier)return Math.floor((oldTier-1)/3)!==Math.floor((newTier-1)/3)?"league-down":"down";
  if(newTier===22)return "ssl";
  return Math.floor((oldTier-1)/3)!==Math.floor((newTier-1)/3)||newTier===22?"league":"tier";
}
let spatialTransitionID=0;
function animateSSLPrestige(card,previous,current,oldTier,variant="ultimate"){
  const emblem=card.querySelector(".mode-emblem"),badge=emblem?.querySelector("img"),mmr=card.querySelector(".mode-mmr"),rank=card.querySelector(".mode-rank");
  if(!badge||!emblem)return;
  const styles={
    ultimate:{duration:3500,title:"THE FINAL RANK",sub:"Highest competitive rank",reveal:.36},
    coronation:{duration:3000,title:"THE CORONATION",sub:"Highest competitive rank",reveal:.40},
    achievement:{duration:3000,title:"LEGENDARY ACHIEVEMENT",sub:"Highest competitive rank",reveal:.35},
    beyond:{duration:2850,title:"BEYOND THE LIMIT",sub:"Supersonic Legend",reveal:.40},
    diamond:{duration:3000,title:"DIAMOND BRILLIANCE",sub:"Highest competitive rank",reveal:.30},
    final:{duration:3200,title:"THE FINAL RANK",sub:"No rank above",reveal:.34}
  };
  const ultimate=variant==="ultimate",config=styles[variant]||styles.ultimate,duration=config.duration,reveal=config.reveal,fx={duration,easing:"linear",fill:"both"};
  const old=rankBadgeImage(oldTier,"rank-transition-old");old.loading="eager";old.alt="";old.setAttribute("aria-hidden","true");
  emblem.classList.add("rank-transition-emblem");emblem.appendChild(old);
  card.classList.add("ssl-prestige-active");
  const overlays=[],animations=[];
  function add(parent,tag,cls){const n=createElement(tag,cls);n.setAttribute("aria-hidden","true");parent.appendChild(n);overlays.push(n);return n;}
  function play(node,frames){if(!node)return;const a=node.animate(frames,fx);animations.push(a);return a;}
  const plaque=add(card,"div","ssl-prestige-plaque"+(ultimate?" ssl-ultimate-plaque":""));
  plaque.appendChild(createElement("div","ssl-prestige-kicker",config.title));
  plaque.appendChild(createElement("div","ssl-prestige-title","SUPERSONIC LEGEND"));
  plaque.appendChild(createElement("div","ssl-prestige-sub",config.sub));
  const aura=add(emblem,"span","ssl-prestige-aura"),shade=add(card,"span","ssl-prestige-shade");
  const shine=add(emblem,"span","ssl-prestige-shine");
  // Mask the reflection to the actual PNG silhouette, not a rectangle.
  const imageURL="url("+badge.getAttribute("src")+")";
  shine.style.maskImage=imageURL;shine.style.webkitMaskImage=imageURL;
  play(shade,[{opacity:0},{opacity:(ultimate||variant==="final")?.82:.52,offset:.22},{opacity:(ultimate||variant==="final")?.82:.52,offset:.62},{opacity:0,offset:.96},{opacity:0}]);
  play(plaque,[{opacity:0,transform:"translateY(5px)"},{opacity:0,offset:reveal+.09},{opacity:1,transform:"translateY(0)",offset:reveal+.26},{opacity:1,offset:.80},{opacity:0,transform:"translateY(-3px)",offset:.98},{opacity:0}]);
  play(old,[{opacity:1,filter:"brightness(1)",transform:"scale(1)"},{opacity:1,filter:(ultimate||variant==="beyond")?"brightness(2.6) saturate(0)":"brightness(.55) saturate(.3)",offset:reveal-.12},{opacity:0,filter:(ultimate||variant==="beyond")?"brightness(4) saturate(0)":"brightness(.15)",transform:(ultimate||variant==="beyond")?"scale(.92)":"scale(1)",offset:reveal+.06},{opacity:0}]);
  play(aura,[{opacity:0,transform:"scale(.7)"},{opacity:0,offset:reveal-.12},{opacity:(ultimate||variant==="beyond")?.75:.48,transform:"scale(1.12)",offset:reveal+.17},{opacity:.27,transform:"scale(1.04)",offset:.76},{opacity:0,transform:"scale(1)"}]);
  const revealFilter=ultimate?"brightness(1.85) saturate(0)":variant==="diamond"?"brightness(.38) contrast(1.2)":variant==="beyond"?"brightness(2.4) saturate(0)":"brightness(.72)";
  const incoming=play(badge,[{opacity:0,transform:"scale(.96)",filter:revealFilter},{opacity:0,offset:reveal-.05},{opacity:1,transform:"scale(1.035)",filter:"brightness(1.17)",offset:reveal+.22},{opacity:1,transform:"scale(1)",filter:"brightness(1)",offset:.87},{opacity:1,transform:"none",filter:"none"}]);
  const sweepStart=ultimate?reveal+.22:variant==="diamond"?reveal+.02:reveal+.17;
  play(shine,[{opacity:0,backgroundPosition:"-150% 0"},{opacity:0,offset:sweepStart-.01},{opacity:(ultimate||variant==="diamond")?.95:.62,backgroundPosition:"-70% 0",offset:sweepStart},{opacity:(ultimate||variant==="diamond")?.95:.62,backgroundPosition:"180% 0",offset:Math.min(.86,sweepStart+.24)},{opacity:0,offset:.92},{opacity:0}]);
  // Each concept has a different visual center of gravity.
  if(ultimate||variant==="achievement"||variant==="coronation"){
    const ns="http://www.w3.org/2000/svg",border=document.createElementNS(ns,"svg");border.setAttribute("viewBox","0 0 100 100");border.setAttribute("preserveAspectRatio","none");border.setAttribute("aria-hidden","true");border.classList.add("ssl-prestige-border");card.appendChild(border);overlays.push(border);
    const path=document.createElementNS(ns,"rect");for(const [key,val] of Object.entries({x:1,y:1,width:98,height:98,rx:5,fill:"none",stroke:"#d7e1ed","stroke-width":(ultimate||variant==="achievement")?1.8:1,"vector-effect":"non-scaling-stroke",pathLength:100,"stroke-dasharray":"100","stroke-dashoffset":"100"}))path.setAttribute(key,val);border.appendChild(path);
    play(path,[{strokeDashoffset:100,opacity:0},{strokeDashoffset:100,opacity:1,offset:ultimate?.39:.08},{strokeDashoffset:0,opacity:1,offset:ultimate?.70:.51},{strokeDashoffset:0,opacity:.65,offset:.80},{strokeDashoffset:0,opacity:0}]);
    const finish=add(card,"span","ssl-prestige-finish");
    play(finish,[{opacity:0},{opacity:0,offset:.30},{opacity:(ultimate||variant==="achievement")?.8:.35,offset:.53},{opacity:.25,offset:.78},{opacity:0}]);
  }
  if(ultimate||variant==="beyond"){
    // A silhouette of pure white light, which resolves into the real rank.
    const crystal=add(emblem,"span","ssl-prestige-crystal");crystal.style.maskImage=imageURL;crystal.style.webkitMaskImage=imageURL;
    play(crystal,[{opacity:0,transform:"scale(.91)"},{opacity:0,offset:.25},{opacity:.90,transform:"scale(1)",offset:.42},{opacity:.38,transform:"scale(1.03)",offset:.55},{opacity:0,transform:"scale(1)",offset:.70},{opacity:0}]);
  }
  // Reveal the information in sequence; keep the real values and restore all styles afterward.
  const detail=[rank,mmr,card.querySelector(".mode-stats"),card.querySelector(".mode-peak")].filter(Boolean);
  detail.forEach((node,i)=>{const start=ultimate?.66+i*.055:variant==="final"?reveal+.09+i*.08:reveal+.10+i*.035;play(node,[{opacity:0,transform:"translateY(3px)"},{opacity:0,offset:start},{opacity:1,transform:"none",offset:Math.min(.98,start+.14)},{opacity:1}]);});
  const counter=mmr?.firstChild,begun=performance.now();let frame=0;
  if(counter&&Number.isFinite(previous)&&Number.isFinite(current)){
    counter.nodeValue=previous.toLocaleString()+" ";
    function tick(now){if(!card.isConnected)return;const p=Math.max(0,Math.min(1,(now-begun)/duration)),q=Math.max(0,Math.min(1,ultimate?(p-.67)/.24:(p-reveal-.12)/.28)),e=q*q*(3-2*q);counter.nodeValue=Math.round(previous+(current-previous)*e).toLocaleString()+" ";if(p<1)frame=requestAnimationFrame(tick);}
    frame=requestAnimationFrame(tick);
  }
  function cleanup(){cancelAnimationFrame(frame);if(counter&&Number.isFinite(current))counter.nodeValue=current.toLocaleString()+" ";old.remove();overlays.forEach(n=>n.remove());animations.forEach(a=>a.cancel());card.classList.remove("ssl-prestige-active");emblem.classList.remove("rank-transition-emblem");}
  incoming.finished.then(cleanup,cleanup);
}
function animateRankCard(card,previous,current,oldTier,newTier,sslStyle="ultimate"){
  if(!document.body.classList.contains("revealed")||reduceMotion||!card.animate||rlPerf.isolated("rank"))return;
  const mmr=card.querySelector(".mode-mmr"),emblem=card.querySelector(".mode-emblem"),badge=emblem?.querySelector("img"),rank=card.querySelector(".mode-rank"),division=card.querySelector(".mode-division");
  const kind=rankTransitionKind(oldTier,newTier),changed=kind!=="mmr"&&badge&&emblem;
  rlPerf.begin(kind==="ssl"?"SSL "+sslStyle:"Rank "+kind,kind==="ssl"?3500:kind==="league-down"?1800:kind==="down"?1050:kind==="league"?1050:kind==="tier"?680:480);
  if(kind==="ssl"){animateSSLPrestige(card,previous,current,oldTier,sslStyle);return;}
  const duration=kind==="league"?1050:kind==="league-down"?1800:kind==="down"?1050:kind==="tier"?680:480;
  if(mmr&&Number.isFinite(previous)&&Number.isFinite(current)&&previous!==current){
    const text=mmr.firstChild,started=performance.now();text.nodeValue=previous.toLocaleString()+" ";
    function step(now){if(!card.isConnected)return;const p=Math.max(0,Math.min(1,(now-started)/duration)),q=kind==="ssl"?Math.max(0,Math.min(1,(p-.42)/.34)):kind==="league-down"?Math.max(0,Math.min(1,(p-.30)/.48)):kind==="down"?Math.max(0,Math.min(1,(p-.29)/.43)):p,e=q*q*(3-2*q);text.nodeValue=Math.round(previous+(current-previous)*e).toLocaleString()+" ";if(p<1)requestAnimationFrame(step);}
    requestAnimationFrame(step);
  }
  if(!changed)return;
  const old=rankBadgeImage(oldTier,"rank-transition-old");old.loading="eager";old.setAttribute("aria-hidden","true");old.alt="";
  emblem.classList.add("rank-transition-emblem");emblem.appendChild(old);
  const label=createElement("div","rank-transition-label rank-transition-"+kind,kind==="ssl"?"SUPERSONIC LEGEND":kind==="league"?"LEAGUE PROMOTION":kind==="tier"?"RANK UP":kind==="league-down"?"LEAGUE DEMOTION":"RANK DOWN");
  label.setAttribute("aria-hidden","true");card.appendChild(label);
  const ease="cubic-bezier(.2,.75,.2,1)";
  const oldFrames=kind==="ssl"?[{opacity:1,filter:"brightness(1)",transform:"none"},{opacity:1,filter:"brightness(.12) saturate(0)",offset:.29},{opacity:1,filter:"brightness(.07)",offset:.43},{opacity:0,offset:.48},{opacity:0}]:kind==="league"?[{opacity:1,transform:"scale(1)"},{opacity:.8,transform:"scale(.75) rotate(-12deg)",offset:.24},{opacity:0,transform:"scale(.35) rotate(-25deg)",offset:.46},{opacity:0,transform:"scale(.35)"}]:kind==="tier"?[{opacity:1,transform:"translateY(0)"},{opacity:0,transform:"translateY(-26%) scale(.85)",offset:.48},{opacity:0,transform:"translateY(-30%)"}]:kind==="league-down"?[{opacity:1},{opacity:1,offset:.18},{opacity:0,offset:.22},{opacity:0}]:[{opacity:1},{opacity:0,offset:.09},{opacity:0}];
  const newFrames=kind==="ssl"?[{opacity:0,transform:"none"},{opacity:0,offset:.84},{opacity:1,offset:.94},{opacity:1}]:kind==="league"?[{opacity:0,transform:"scale(.55) rotate(15deg)"},{opacity:0,transform:"scale(.55)",offset:.32},{opacity:1,transform:"scale(1.18)",offset:.67},{opacity:1,transform:"scale(1) rotate(0)"}]:kind==="tier"?[{opacity:0,transform:"translateY(25%) scale(.85)"},{opacity:0,transform:"translateY(25%)",offset:.28},{opacity:1,transform:"translateY(-5%) scale(1.06)",offset:.75},{opacity:1,transform:"translateY(0) scale(1)"}]:kind==="league-down"?[{opacity:0},{opacity:0,offset:.83},{opacity:1,offset:.92},{opacity:1}]:[{opacity:0},{opacity:0,offset:.90},{opacity:1,offset:.97},{opacity:1}];
  const opts={duration,easing:ease,fill:"both"};
  const badgeOpts=kind==="ssl"||kind==="league-down"||kind==="down"?{...opts,easing:"linear"}:opts;
  old.animate(oldFrames,badgeOpts);const incoming=badge.animate(newFrames,badgeOpts);
  if(rank)rank.animate(kind==="ssl"?[{opacity:0,transform:"translateY(3px)"},{opacity:0,offset:.49},{opacity:1,transform:"none",offset:.73},{opacity:1}]:kind==="league-down"?[{opacity:0,transform:"none"},{opacity:0,offset:.5},{opacity:1,transform:"translateX(-3px) skewX(5deg)",offset:.6},{opacity:1,transform:"translateX(2px)",offset:.7},{opacity:1,transform:"none",offset:.82},{opacity:1}]:[{opacity:0,transform:"translateY(4px)"},{opacity:0,offset:.28},{opacity:1,transform:"translateY(0)"}],badgeOpts);
  if(division)division.animate([{opacity:0},{opacity:0,offset:kind==="ssl"?.55:kind==="league-down"?.55:kind==="down"?.48:.28},{opacity:1}],badgeOpts);
  label.animate([{opacity:0,transform:"translateY(5px)"},{opacity:0,offset:kind==="ssl"?.34:.04},{opacity:1,transform:"translateY(0)",offset:kind==="ssl"?.48:.22},{opacity:1,offset:.76},{opacity:0}],{duration:duration+650,fill:"both"});
  if(kind==="league"){
    const ring=createElement("span","rank-transition-ring");emblem.appendChild(ring);
    const wave=ring.animate([{opacity:0,transform:"scale(.65)"},{opacity:.85,transform:"scale(.8)",offset:.38},{opacity:0,transform:"scale(1.8)"}],opts);
    wave.finished.then(()=>ring.remove(),()=>ring.remove());
  }
  if(kind==="down"){
    // Three large shards with shared Y-shaped seams crossing the badge center.
    const pieces=[
  {
    "clip": "polygon(0% 0%, 51% 0%, 46% 22%, 55% 37%, 49% 51%, 29% 60%, 18% 77%, 0% 88%)",
    "dx": -12,
    "dy": -3,
    "angle": -6
  },
  {
    "clip": "polygon(51% 0%, 100% 0%, 100% 83%, 76% 72%, 65% 57%, 49% 51%, 55% 37%, 46% 22%)",
    "dx": 12,
    "dy": -3,
    "angle": 6
  },
  {
    "clip": "polygon(0% 88%, 18% 77%, 29% 60%, 49% 51%, 65% 57%, 76% 72%, 100% 83%, 100% 100%, 0% 100%)",
    "dx": 0,
    "dy": 13,
    "angle": 0
  }
];
    const options={duration,easing:"linear",fill:"both"};
    const activeAnimations=[];
    pieces.forEach((part,i)=>{
      const layer=createElement("span","rank-fragment");
      layer.setAttribute("aria-hidden","true");emblem.appendChild(layer);
      layer.style.clipPath=part.clip;
      const from=rankBadgeImage(oldTier,"rank-fragment-image"),to=rankBadgeImage(newTier,"rank-fragment-image");
      for(const image of [from,to]){image.loading="eager";image.alt="";layer.appendChild(image);}
      const expanded="translate("+part.dx+"px,"+part.dy+"px) rotate("+part.angle+"deg)",relaxed="translate("+(part.dx*.94)+"px,"+(part.dy*.94)+"px) rotate("+(part.angle*.8)+"deg)",swap=.36+i*.035;
      const move=layer.animate([
        {transform:"none",opacity:0,offset:0},{transform:"none",opacity:1,offset:.07},
        {transform:expanded,opacity:1,offset:.30},{transform:relaxed,opacity:1,offset:.59,easing:"cubic-bezier(.4,0,.2,1)"},
        {transform:"none",opacity:1,offset:.88},
        {transform:"none",opacity:1,offset:.92},{transform:"none",opacity:0,offset:.99},{opacity:0,offset:1}
      ],options);activeAnimations.push(move);
      activeAnimations.push(from.animate([{opacity:1,offset:0},{opacity:1,offset:swap-.045},{opacity:0,offset:swap+.095},{opacity:0,offset:1}],options));
      activeAnimations.push(to.animate([{opacity:0,offset:0},{opacity:0,offset:swap-.045},{opacity:1,offset:swap+.095},{opacity:1,offset:1}],options));
      move.finished.then(()=>layer.remove(),()=>layer.remove());
    });
    incoming.finished.then(()=>activeAnimations.forEach(a=>a.cancel()),()=>activeAnimations.forEach(a=>a.cancel()));
  }else if(kind==="league-down"){
    // Spatial erasure: an actual SVG mask removes portions of the old emblem.
    // Irregular violet voids expand through space, then contract to expose the new emblem.
    const ns="http://www.w3.org/2000/svg",uid="spatial-"+(++spatialTransitionID);
    const art=document.createElementNS(ns,"svg");art.setAttribute("viewBox","-22 -22 144 144");art.setAttribute("aria-hidden","true");art.classList.add("rank-spatial-art");emblem.appendChild(art);
    function el(tag,attrs,parent=art){const n=document.createElementNS(ns,tag);for(const [k,v] of Object.entries(attrs))n.setAttribute(k,String(v));parent.appendChild(n);return n;}
    const defs=el("defs",{}),mask=el("mask",{id:uid,maskUnits:"userSpaceOnUse",x:-22,y:-22,width:144,height:144},defs);
    el("rect",{x:-22,y:-22,width:144,height:144,fill:"white"},mask);
    const oldImage=el("image",{href:old.getAttribute("src"),x:0,y:0,width:100,height:100,mask:"url(#"+uid+")"});
    const nextImage=el("image",{href:badge.getAttribute("src"),x:0,y:0,width:100,height:100,opacity:0});
    // Layer replacement behind masked old rank, with erasure voids between them and viewer.
    art.insertBefore(nextImage,oldImage);
    const portals=[{x:24,y:27,at:.13,r:30,phase:.3},{x:72,y:25,at:.20,r:29,phase:1.9},{x:49,y:53,at:.27,r:37,phase:3.4},{x:25,y:77,at:.34,r:29,phase:2.6},{x:76,y:75,at:.37,r:30,phase:4.5}].map((p,i)=>{
      const hole=el("path",{fill:"black"},mask),g=el("g",{}),rim=el("path",{fill:"#160c23",stroke:"#b98cf8","stroke-width":1.5,"stroke-linejoin":"round"},g),inner=el("path",{fill:"none",stroke:"#7346ad","stroke-width":.8,"stroke-opacity":.7},g),distort=el("path",{fill:"none",stroke:"#d1b3fa","stroke-width":.7,"stroke-opacity":.55},g);
      const arcs=Array.from({length:3},()=>el("path",{fill:"none",stroke:"#e0c4ff","stroke-width":.65,"stroke-linecap":"round"},g));
      const core=el("path",{fill:"#09060f","fill-opacity":.95},g);
      g.insertBefore(core,inner);
      return {...p,i,hole,g,rim,inner,distort,arcs,core};
    });
    function outline(p,r,time,scale=1){
      const count=16,pts=[];
      for(let j=0;j<count;j++){const a=j*2*Math.PI/count,rr=r*scale*(1+.15*Math.sin(a*5+p.phase+time*8)+.09*Math.cos(a*9-p.phase-time*5));pts.push([p.x+Math.cos(a)*rr,p.y+Math.sin(a)*rr*.86]);}
      return pts.map((v,i)=>(i?"L":"M")+v[0].toFixed(2)+" "+v[1].toFixed(2)).join(" ")+"Z";
    }
    const smooth=x=>{x=Math.max(0,Math.min(1,x));return x*x*(3-2*x);};
    let start=performance.now(),frame=0;
    function paint(now){
      if(!card.isConnected){art.remove();return;}
      const t=Math.min(1,(now-start)/duration),replace=smooth((t-.43)/.16);
      oldImage.setAttribute("opacity",t<.18?0:t<.62?1:1-smooth((t-.62)/.12));
      nextImage.setAttribute("opacity",Math.min(replace,1-smooth((t-.83)/.09)));
      for(const p of portals){
        const grow=smooth((t-p.at)/.23),shrink=1-smooth((t-.58-p.i*.018)/.23),radius=p.r*grow*shrink;
        const holeRadius=t<.58?p.r*grow:p.r;
        p.hole.setAttribute("d",outline(p,holeRadius,t));
        p.g.setAttribute("opacity",radius>.15?Math.min(1,grow*3,shrink*3):0);
        p.rim.setAttribute("d",outline(p,radius,t));
        p.inner.setAttribute("d",outline(p,radius,t,.86));
        p.distort.setAttribute("d",outline(p,radius,t,1.10));
        p.core.setAttribute("d",outline(p,radius,t,.70));
        p.arcs.forEach((arc,j)=>{const a=p.phase+j*2.09+t*5,pts=[];for(let k=0;k<=7;k++){const angle=a+k*.12,rr=radius*(1.03+.10*Math.sin(k*2.1+j+t*17));pts.push([p.x+Math.cos(angle)*rr,p.y+Math.sin(angle)*rr*.86]);}arc.setAttribute("d",pts.map((v,k)=>(k?"L":"M")+v[0].toFixed(2)+" "+v[1].toFixed(2)).join(" "));arc.setAttribute("opacity",Math.min(.85,grow*2,shrink*2));});
      }
      if(t<1)frame=requestAnimationFrame(paint);else art.remove();
    }
    frame=requestAnimationFrame(paint);
    incoming.finished.then(()=>{cancelAnimationFrame(frame);art.remove();},()=>{cancelAnimationFrame(frame);art.remove();});
  }
  incoming.finished.then(()=>{old.remove();incoming.cancel();emblem.classList.remove("rank-transition-emblem");},()=>old.remove());
  setTimeout(()=>label.remove(),duration+700);
}

function numericMMR(skill) {
  if(!skill||skill.MMR==null||Number(skill.Tier)<=0) return null;
  const n=Number(skill.MMR);
  return Number.isFinite(n)?Math.round(n*20+100):null;
}
function peakDifference(skill,peak) {
  const current=numericMMR(skill);
  if(current===null||!peak||peak.peak_mmr==null) return null;
  const best=Number(peak.peak_mmr);
  if(!Number.isFinite(best)) return null;
  return current-Math.round(best);
}
function appendModePeak(card,peak,skill,peakStatus) {
  const section=createElement("div","mode-peak");
  Object.assign(section.style,{borderTop:"1px solid var(--border)",marginTop:"15px",paddingTop:"12px"});
  section.appendChild(createElement("div","stat-label","Recorded personal best"));
  if(!peak) {
    const empty=createElement("div","mode-division",peakStatus==="syncing"?"Synchronizing peak records — refresh to check":peakStatus==="unavailable"?"Peak records temporarily unavailable":"No recorded peak yet");
    section.appendChild(empty);card.appendChild(section);return;
  }
  const row=createElement("div");
  Object.assign(row.style,{display:"flex",alignItems:"center",gap:"9px",marginTop:"7px"});
  const badge=rankBadgeImage(Number(peak.tier));
  Object.assign(badge.style,{width:"33px",height:"33px",objectFit:"contain",flexShrink:"0"});
  const detail=createElement("div");
  const name=createElement("div","stat-value",rankName(peak.tier)+(peakDivisionName(peak)?" · "+peakDivisionName(peak):""));
  name.style.fontSize="13px";
  detail.appendChild(name);
  detail.appendChild(createElement("div","mode-division",displayPeakMMR(peak)+" MMR · "+(peak.season||"Season unknown")));
  row.appendChild(badge);row.appendChild(detail);section.appendChild(row);
  if(peak.first_recorded_at) section.appendChild(createElement("div","mode-division","First recorded "+formatRecordedDate(peak.first_recorded_at)));
  const difference=peakDifference(skill,peak);
  if(difference!==null){
    const label=difference<0?Math.abs(difference).toLocaleString()+" MMR below peak":
      difference===0?"At recorded peak":"+"+difference.toLocaleString()+" MMR above recorded peak";
    const gap=createElement("div","mode-peak-difference",label);
    Object.assign(gap.style,{marginTop:"9px",fontSize:"12px",fontWeight:"700",color:difference>=0?"var(--text)":"var(--muted)",fontVariantNumeric:"tabular-nums"});
    gap.title=difference>0?"Current MMR exceeds the saved record; the record may still be synchronizing.":"Difference between current MMR and recorded personal best";
    section.appendChild(gap);
  }
  card.appendChild(section);
}
function appendMMRChange(mmr,delta) {
  if(!delta) return;
  const change=createElement("span","mmr-change",(delta>0?"+":"")+delta.toLocaleString());
  const light=currentTheme()==="kaoruko";
  Object.assign(change.style,{display:"inline-block",marginLeft:"9px",fontSize:"14px",fontWeight:"800",color:delta>0?(light?"#16713d":"#69dc99"):(light?"#a92839":"#ff808c"),verticalAlign:"middle"});
  change.title="MMR change since the previous fresh statistics request in this tab";
  change.setAttribute("aria-label",(delta>0?"Gained ":"Lost ")+Math.abs(delta)+" MMR since previous update");
  mmr.appendChild(change);
  if(!reduceMotion&&change.animate) change.animate([
    {opacity:0,transform:"translateY(7px) scale(.9)"},
    {opacity:1,transform:"translateY(-2px) scale(1.08)",offset:.55},
    {opacity:1,transform:"translateY(0) scale(1)"}
  ],{duration:550,easing:"ease-out"});
}
function makeModeCard(skill,index,peak,delta,peakStatus) {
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
  appendMMRChange(mmr,delta);
  card.appendChild(mmr);

  const stats=createElement("div","mode-stats");
  stats.appendChild(makeStat("Matches played",formatNumber(skill.MatchesPlayed)));
  stats.appendChild(makeStat("Win streak",formatStreak(skill.WinStreak)));
  card.appendChild(stats);
  appendModePeak(card,peak,skill,peakStatus);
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
    return;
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

  const peaks=Array.isArray(data.HistoricalPeaks)?data.HistoricalPeaks:[];
  const validPeaks=peaks.filter(peak=>peak&&
    mainPlaylistIDs.includes(Number(peak.playlist_id))&&Number(peak.tier)>0&&
    peak.peak_mmr!=null&&Number.isFinite(Number(peak.peak_mmr))
  );
  const peakByPlaylist=new Map();
  validPeaks.forEach(peak=>{
    const id=Number(peak.playlist_id),old=peakByPlaylist.get(id);
    if(!old||Number(peak.peak_mmr)>Number(old.peak_mmr)) peakByPlaylist.set(id,peak);
  });
  mainPlaylistIDs.forEach((id,index)=>{
    const skill=byPlaylist.get(id),peak=peakByPlaylist.get(id);
    const current=numericMMR(skill),previous=previousMMR.get(id);
    let delta=0;
    if(!data.StatsStale&&current!==null){
      if(previous!==undefined) delta=current-previous;
      previousMMR.set(id,current);
    }
    if(skill) {const card=makeModeCard(skill,index,peak,delta,data.HistoricalPeaksStatus);mainModes.appendChild(card);if(!data.StatsStale){const tier=Number(skill.Tier);animateRankCard(card,previous,current,previousCardTier.get(id),tier);previousCardTier.set(id,tier);}}
    else {
      const card=makeUnavailableCard(playlistName(id),index);
      appendModePeak(card,peak,null,data.HistoricalPeaksStatus);mainModes.appendChild(card);
    }
  });

  if(validPeaks.length) {
    validPeaks.sort((a,b)=>getPeakScore(b)-getPeakScore(a));
    const best=validPeaks[0];
    updateFeatured(best,byPlaylist.get(Number(best.playlist_id)));
  } else {
    updateFeaturedFallback(sorted);
    if(data.HistoricalPeaksStatus==="syncing") document.getElementById("peakRecord").textContent="Synchronizing historical records. Showing current rank until records are available.";
    if(data.HistoricalPeaksStatus==="unavailable") document.getElementById("peakRecord").textContent="Historical records temporarily unavailable. Showing current rank.";
  }
  updateRewards(data);
}

/* Stationary horizontal katana with an HTML overflow-based colour fill. */
window.rlBoot?.mark?.("Theme loader initialization");
const katana=(function() {
  const none={active:false,introDone:Promise.resolve(),finish(cb){if(cb)cb();return Promise.resolve();}};
  if(document.documentElement.classList.contains("debug-safe")||document.documentElement.classList.contains("debug-entry")||currentTheme()!=="bw") return none;
  const $=id=>document.getElementById(id);
  const loader=$("loadingScreen"),wrap=$("kWrap");
  if(!loader||!wrap) return none;
  const duration=3000;
  loader.style.background="#000000";
  ["kTop","kBot","kSmoke","kFx","kSaya","kGlint","kTip","kGlow","kShine"].forEach(id=>{
    const el=$(id);if(el)el.style.display="none";
  });
  const edge=$("kEdge");
  if(edge){
    edge.setAttribute("opacity","1");
    const colors=["#777777","#bcbcbc","#eeeeee","#FFFFFF","#d6d6d6"];
    edge.querySelectorAll("path").forEach((p,i)=>{
      p.setAttribute("stroke",colors[i%colors.length]);
      p.setAttribute("stroke-opacity",i===3?"1":i===0?".16":i===1?".24":".52");
      if(i===3)p.setAttribute("stroke-width","1.8");
    });
  }
  const light=$("kLitB");
  if(light){light.setAttribute("y","20");light.setAttribute("height","562");light.setAttribute("opacity",".09");light.setAttribute("fill","#FFFFFF");}

  // Both sword layers have the same fixed dimensions. Only the width of
  // the bright layer's HTML viewport changes; no SVG mask/filter animation.
  const stage=document.createElement("div");
  Object.assign(stage.style,{position:"absolute",left:"50%",top:"46%",transform:"translate(-50%,-50%)",
    width:"min(82vw,460px)",height:"96px",pointerEvents:"none",zIndex:"3"});
  const dark=wrap.cloneNode(true);
  const ids=new Map();
  [dark,...dark.querySelectorAll("[id]")].forEach(el=>{
    if(el.id){const old=el.id;el.id="darkKatana-"+old;ids.set(old,el.id);}
  });
  [dark,...dark.querySelectorAll("*")].forEach(el=>{
    Array.from(el.attributes).forEach(attr=>{
      let value=attr.value;
      value=value.replace(/url\(#([^)]*)\)/g,(m,id)=>ids.has(id)?"url(#"+ids.get(id)+")":m);
      if(value.charAt(0)==="#"&&ids.has(value.slice(1)))value="#"+ids.get(value.slice(1));
      if(value!==attr.value)el.setAttribute(attr.name,value);
    });
  });
  const cursedViewport=document.createElement("div");
  Object.assign(cursedViewport.style,{position:"absolute",left:"0",top:"0",height:"100%",width:"0px",overflow:"hidden"});
  const cursedBody=dark.querySelector('[id="darkKatana-kBody"]');
  if(!cursedBody)throw Error("Missing sword body");
  for(const el of cursedBody.querySelectorAll("path,rect")){
    if(el.hasAttribute("fill")&&el.getAttribute("fill")!=="none")el.setAttribute("fill","#000");
    if(el.hasAttribute("stroke")&&el.getAttribute("stroke")!=="none")el.setAttribute("stroke","#000");
  }
  const darkEdge=dark.querySelector('[id="darkKatana-kEdge"]');
  if(darkEdge)darkEdge.style.display="none";
  const brightViewport=document.createElement("div");
  Object.assign(brightViewport.style,{position:"absolute",left:"0",top:"0",height:"100%",width:"100%",overflow:"hidden"});
  const halo=document.createElement("div");
  Object.assign(halo.style,{position:"absolute",left:"30%",right:"-3%",top:"20px",bottom:"20px",background:"radial-gradient(ellipse closest-side,rgba(110,86,135,.25) 0%,rgba(65,49,85,.12) 45%,transparent 100%)",opacity:"0",pointerEvents:"none"});
  // Dark Cloaked Black Blade: one opaque turbulent shadow, with a rolling
  // leading edge and continuously advected, tapered streams of darkness.
  const aura=document.createElement("div");
  Object.assign(aura.style,{position:"absolute",inset:"-64px -28px -28px",pointerEvents:"none"});
  const ns="http://www.w3.org/2000/svg";
  function vector(tag,attrs,parent){
    const el=document.createElementNS(ns,tag);
    Object.entries(attrs).forEach(([key,value])=>el.setAttribute(key,String(value)));
    parent.appendChild(el);return el;
  }
  // Mirror-polished steel: high contrast cross-sectional reflections plus
  // a moving specular light confined to the original blade geometry.
  const steelGradient=wrap.querySelector("#kBladeG");
  if(steelGradient){
    steelGradient.replaceChildren();
    [[0,"#33363a"],[.10,"#fefefe"],[.19,"#bfc3c7"],[.30,"#65696e"],[.47,"#23262a"],[.51,"#dce0e4"],[.56,"#ffffff"],[.68,"#979ca1"],[.86,"#55595e"],[1,"#d0d3d6"]].forEach(([offset,color])=>vector("stop",{offset,"stop-color":color},steelGradient));
  }
  const metalDefs=wrap.querySelector("svg defs");
  const bladeGroup=wrap.querySelector('g[clip-path="url(#kClipBlade)"]');
  const reflection=vector("linearGradient",{id:"katanaSpecularSweep",gradientUnits:"userSpaceOnUse",x1:0,y1:0,x2:0,y2:150},metalDefs);
  [[0,0],[.28,.05],[.44,.48],[.5,1],[.56,.48],[.72,.05],[1,0]].forEach(([offset,opacity])=>vector("stop",{offset,"stop-color":"#ffffff","stop-opacity":opacity},reflection));
  const specular=vector("rect",{x:39,y:20,width:23,height:562,fill:"url(#katanaSpecularSweep)",opacity:".86"},bladeGroup);
  const edgeReflection=vector("path",{d:"M41 582V130Q41 70 56 20",fill:"none",stroke:"url(#katanaSpecularSweep)","stroke-width":"3","stroke-linecap":"round"},wrap.querySelector("#kEdge"));
  const svg=vector("svg",{width:"100%",height:"100%","aria-hidden":"true"},aura);
  const defs=vector("defs",{},svg);
  const glow=vector("radialGradient",{id:"curseWakeLight"},defs);
  [[0,"#696969",.46],[.46,"#353535",.27],[.8,"#161616",.08],[1,"#111111",0]].forEach(([offset,color,opacity])=>vector("stop",{offset,"stop-color":color,"stop-opacity":opacity},glow));
  const field=vector("ellipse",{fill:"url(#curseWakeLight)"},svg);
  const shadow=vector("path",{fill:"#111111",opacity:".58"},svg);
  const middle=vector("path",{fill:"#050505"},svg);
  const core=vector("path",{fill:"#000000"},svg);
  const trails=Array.from({length:7},(_,i)=>vector("path",{fill:i%2?"#020202":"#0b0b0b"},svg));
  // Branching black fissures in polished steel, clipped to the blade itself.
  // Stable, varied paths avoid flickering or sliding cracks.
  const crackLayer=vector("g",{"aria-hidden":"true"},bladeGroup);
  const cracks=Array.from({length:23},(_,i)=>{
    const y=34+i*24+(Math.sin(i*7.13)*5);
    const side=i%2?1:-1;
    const bend=Math.sin(i*2.39)*3;
    const group=vector("g",{opacity:0},crackLayer);
    const trunk="M "+(-10*side)+" -10 L "+(-5*side)+" -4 L "+(-2*side)+" -6 L "+bend+" 1 L "+(4*side)+" 5 L "+(11*side)+" 17";
    const forks="M "+(-2*side)+" -6 L "+(2*side)+" -13 L "+(8*side)+" -17 M "+bend+" 1 L "+(-4*side)+" 8 L "+(-10*side)+" 13 M "+(4*side)+" 5 L "+(9*side)+" 3 L "+(12*side)+" 8";
    vector("path",{d:trunk,fill:"none",stroke:"#080808","stroke-width":"2.2","stroke-linejoin":"miter"},group);
    vector("path",{d:forks,fill:"none",stroke:"#111111","stroke-width":"1.15","stroke-linejoin":"miter"},group);
    return {group,y};
  });
  let smokeStopped=false,smokeW=0,smokeH=0,lastCut=-1,lastCovered=null;
  let charge=0,absorb=0,smokeTime=0;
  function sizeSmoke(){
    smokeW=Math.max(1,aura.clientWidth);smokeH=Math.max(1,aura.clientHeight);
    svg.setAttribute("viewBox","0 0 "+smokeW+" "+smokeH);
  }
  const pt=(x,y)=>x.toFixed(2)+" "+y.toFixed(2);
  function closedCurve(points){
    const m=(a,b)=>[(a[0]+b[0])/2,(a[1]+b[1])/2];
    let d="M "+pt(...m(points[points.length-1],points[0]));
    for(let i=0;i<points.length;i++)d+=" Q "+pt(...points[i])+" "+pt(...m(points[i],points[(i+1)%points.length]));
    return d+" Z";
  }
  function renderSmoke(t){
    smokeTime=t;
    const sweep=reduceMotion?280:650-760*((t*.62+.12)%1);
    reflection.setAttribute("gradientTransform","translate(0 "+sweep+")");
    specular.setAttribute("opacity",reduceMotion?".65":String(.72+.18*Math.sin(t*3.7)**2));
    const length=Math.max(1,smokeW-56),y=112,left=28+length*12/870,right=28+length*860/870;
    const span=right-left,active=1-absorb,front=left+span*charge;
    const cut=charge<=0?0:Math.min(length,Math.max(0,front-28+3+length*10/870*Math.pow(charge,8)));
    if(cut!==lastCut){cursedViewport.style.width=cut+"px";lastCut=cut;}
    // The metal ends at a moving, curved-looking jagged front instead of a flat cut.
    // Coordinates are percentages in the full-width, 96px-high sword viewport.
    const frontPct=100*cut/length;
    const covered=charge>=1;
    if(covered!==lastCovered){
      brightViewport.style.visibility=covered?"hidden":"visible";
      lastCovered=covered;
      if(covered)for(const crack of cracks)crack.group.setAttribute("opacity","0");
    }
    if(charge<=0)brightViewport.style.clipPath="inset(0)";
    else if(!covered){
      const wiggle=yy=>Math.max(0,Math.min(100,frontPct+(100/length)*(2.5*Math.sin(yy*.32-t*8)+1.2*Math.sin(yy*.71+t*5))*Math.min(1,(1-charge)*25,charge*25)));
      const edge=Array.from({length:25},(_,i)=>{const yy=100-i*100/24;return wiggle(yy*.96).toFixed(2)+"% "+yy.toFixed(2)+"%";});
      brightViewport.style.clipPath="polygon("+wiggle(0)+"% 0%,100% 0%,100% 100%,"+edge.join(",")+")";
    }
    svg.style.opacity=String(active*Math.min(1,charge*12));
    const extent=Math.max(1,front-left),strength=active*(.65+.35*charge);
    field.setAttribute("cx",(left+front)/2);field.setAttribute("cy",y);
    field.setAttribute("rx",extent*.61+20);field.setAttribute("ry",21*strength+4);
    field.setAttribute("opacity",active);
    // Smooth, traveling multi-scale waves: asymmetry creates rolling shadows,
    // not separate flame shapes, outlined coils or a repeated figure-eight.
    function mass(scale,phase){
      const points=[],count=64;
      for(const side of [-1,1]){
        for(let j=0;j<=count;j++){
          const u=side<0?j/count:1-j/count;
          const px=left+u*extent;
          const q=px*.11-t*8.5+phase+side*1.7;
          const noise=.55*Math.sin(q)+.28*Math.sin(q*2.13+t*1.7)+.17*Math.sin(q*4.37-t*2.1);
          const crest=Math.pow(Math.max(0,Math.sin(q*.67+1.2)),3);
          const taper=Math.pow(Math.max(0,Math.sin(Math.PI*u)),.32);
          const leading=Math.exp(-Math.pow((1-u)*7,2));
          const breath=.42+.58*Math.pow(.5+.5*Math.sin(px*.047-t*4.8+side*1.8),1.8);
          const surge=Math.pow(Math.max(0,Math.sin(px*.083-t*6.3+side*2.1)),8);
          const thickness=(2.6+scale*(2.8+5.5*crest+3.2*noise)*taper*breath+4.5*surge*taper+leading*scale*2.5)*strength;
          const roll=(leading*2.3*Math.sin(t*9+u*10)+Math.sin(px*.09-t*7)*1.3*taper)*strength;
          points.push([px+side*leading*3*Math.sin(t*6)*strength,y+roll+side*Math.max(1,thickness)]);
        }
      }
      return closedCurve(points);
    }
    shadow.setAttribute("d",mass(1.28,1.2));
    middle.setAttribute("d",mass(1.05,.55));
    core.setAttribute("d",mass(.82,0));
    // Long tapered shadow tongues flow backward from the advancing cloak.
    for(let i=0;i<trails.length;i++){
      const phase=(t*1.35+i/trails.length)%1;
      const life=Math.sin(Math.PI*phase);
      const anchor=front-extent*(i+.5)/trails.length;
      const side=i%2?1:-1;
      const reach=Math.min(extent*.32,24+13*Math.sin(i*2.4))*life*strength;
      const rise=(3+8*Math.pow(life,2)+4*Math.pow(Math.max(0,Math.sin(t*5+i)),6))*strength;
      const root=y+side*2.5*strength,tip=anchor-reach,tipY=root+side*rise;
      const w=(1.3+2*life)*strength;
      trails[i].setAttribute("d","M "+pt(anchor,root-w)+" C "+pt(anchor-reach*.24,root-side*w)+" "+pt(tip+reach*.22,tipY+side*w)+" "+pt(tip,tipY)+" C "+pt(tip+reach*.34,tipY-side*w)+" "+pt(anchor-reach*.45,root+side*w)+" "+pt(anchor,root+w)+" Z");
      trails[i].setAttribute("opacity",life*active);
    }
    // Fractures grow ahead of the curse in the original blade's coordinate
    // space. They remain fixed in the steel until the advancing shadow hides them.
    const boundary=870*(1-(cut/length));
    if(!covered)for(const crack of cracks){
      const distance=boundary-crack.y;
      const growth=Math.max(0,Math.min(1,(92-distance)/55));
      const opacity=charge>=1?0:growth*Math.min(1,Math.max(0,(distance+12)/12))*active;
      const alpha=opacity.toFixed(3);
      if(alpha!==crack.alpha){crack.group.setAttribute("opacity",alpha);crack.alpha=alpha;}
      if(opacity>0)crack.group.setAttribute("transform","translate(50 "+crack.y+") scale("+Math.max(.001,growth).toFixed(3)+")");
    }
  }
  stage.appendChild(halo);stage.appendChild(brightViewport);stage.appendChild(cursedViewport);stage.appendChild(aura);
  loader.appendChild(stage);brightViewport.appendChild(wrap);cursedViewport.appendChild(dark);
  let stageWidth=0;
  function layout(){
    const length=stageWidth=stage.clientWidth;
    for(const el of [dark,wrap]){
      Object.assign(el.style,{left:(length/2)+"px",top:"48px",height:length+"px",width:(length*100/870)+"px",
        transformOrigin:"50% 50%",transform:"translate(-50%,-50%) rotate(90deg)",opacity:"1",display:"block"});
    }
  }
  layout();
  brightViewport.style.width=stageWidth+"px";
  halo.style.opacity="0";
  sizeSmoke();
  renderSmoke(0);
  dark.style.filter="none";
  wrap.style.filter="grayscale(1)";
  const label=loader.querySelector(".loader-text");
  const meter=document.createElement("div");
  meter.textContent="0%";
  Object.assign(meter.style,{color:"#F2F2F2",fontSize:"23px",fontWeight:"600",fontVariantNumeric:"tabular-nums",letterSpacing:".06em",marginBottom:"8px"});
  const caption=document.createElement("div");
  caption.textContent="LOADING";
  Object.assign(caption.style,{color:"#858585",fontSize:"10px",letterSpacing:".42em",paddingLeft:".42em"});
  if(label){
    label.replaceChildren(meter,caption);
    Object.assign(label.style,{top:"calc(46% + 61px)",bottom:"auto",opacity:"1",zIndex:"5"});
  }
  let progress=0;
  // The blade's colour fill is a stationary loading indicator, including
  // in reduced-motion mode; no sword movement, flash, or particle effects.
  let raf=0,start=null,finished=false;
  let resolveIntro;
  const introDone=new Promise(resolve=>{resolveIntro=resolve;});
  function paint(p){
    progress=p;
    charge=p;

    const text=Math.min(99,Math.floor(p*100))+"%";
    if(meter.textContent!==text)meter.textContent=text;
  }
  function done(){
    if(finished)return;
    finished=true;clearTimeout(timer);
    paint(1);
    if(reduceMotion)renderSmoke(smokeTime);
    resolveIntro();
  }
  const tick=rlPerf.wrap("Katana frame",function frame(ts){
    if(smokeStopped)return;
    if(start===null)start=ts;
    const elapsed=ts-start;
    if(!finished){
      if(elapsed>=duration)done();
      else paint(elapsed/duration);
    }
    if(!reduceMotion||!finished)renderSmoke(elapsed/1000);
    if(!finished||!reduceMotion)raf=requestAnimationFrame(tick);
  });
  function stopSmoke(){
    smokeStopped=true;
    cancelAnimationFrame(raf);
  }
  function resize(){
    layout();
    brightViewport.style.width=stageWidth+"px";
    sizeSmoke();
    paint(progress);
    renderSmoke(smokeTime);
  }
  function stop(){
    finished=true;
    cancelAnimationFrame(raf);
    clearTimeout(timer);
    stopSmoke();
    window.removeEventListener("resize",resize);
    resolveIntro();
  }
  window.addEventListener("resize",resize);
  paint(0);
  const timer=setTimeout(done,duration+600);
  raf=requestAnimationFrame(tick);
  return {active:true,introDone,stop,dispose:()=>stage.remove(),async finish(cb,success=true,stale=false){
    if(success) await introDone;
    else stop();
    if(window.rlBoot?.state.recovered)return;
    window.removeEventListener("resize",resize);
    if(!success){
      meter.textContent="";
      caption.textContent="UNAVAILABLE";
      stopSmoke();
      aura.style.opacity="0";
      halo.style.opacity="0";
      if(cb)cb();
      return;
    }
    meter.textContent="100%";
    caption.textContent=stale?"CACHED":"READY";
    if(!reduceMotion){
      renderSmoke(smokeTime);
      await new Promise(resolve=>setTimeout(resolve,600));
      if(smokeStopped)return;
      // Pull the curse back into the steel instead of exploding the background.
      await new Promise(resolve=>{
        let began=null,finished=false,id=0;
        const end=()=>{if(finished)return;finished=true;cancelAnimationFrame(id);absorb=1;if(!smokeStopped)renderSmoke(smokeTime);resolve();};
        const timer=setTimeout(end,820);
        function step(ts){
          if(finished)return;
          if(smokeStopped){clearTimeout(timer);end();return;}
          if(began===null)began=ts;
          const p=clamp01((ts-began)/700);
          absorb=p*p*(3-2*p);
          if(absorb<1)id=requestAnimationFrame(step);
          else {clearTimeout(timer);end();}
        }
        id=requestAnimationFrame(step);
      });
    }
    stopSmoke();
    // Keep the fully cursed sword in place until the loading screen fades.
    // Restoring the metal here used to produce a one-frame visual jump.
    aura.style.opacity="0";
    halo.style.transition=reduceMotion?"none":"opacity .18s ease-out";
    halo.style.opacity="0";
    if(cb)cb();
  }};
})();

/* Startup milestones drive progress. Stage durations only pace the artwork. */
let sharinganLoader=(function(){
  const root=document.documentElement;
  if(root.matches(".debug-entry,.debug-safe")||currentTheme()!=="naruto")return null;
  const loader=document.getElementById("loadingScreen");
  const stage=loader.querySelector(".kamui-stage");
  const eye=stage.querySelector(".kamui-eye");
  const veil=stage.querySelector(".kamui-veil");
  const emblem=stage.querySelector(".kamui-emblem");
  const aura=stage.querySelector(".kamui-aura");
  const rings=stage.querySelector(".kamui-rings");
  const caption=stage.querySelector(".kamui-caption");
  const meter=stage.querySelector("[role=progressbar]");
  const percent=stage.querySelector("[data-kamui-progress]");
  const label=stage.querySelector(".kamui-label");
  const fill=stage.querySelector(".kamui-progress-fill");
  const skipButton=stage.querySelector(".kamui-skip");
  const dashboard=document.querySelector("main");
  const motion=!reduceMotion&&typeof loader.animate==="function";
  const animations=[];
  loader.classList.add("kamui-loading");
  loader.removeAttribute("role");
  loader.removeAttribute("aria-live");
  stage.closest(".v-naruto").removeAttribute("aria-hidden");

  const ns="http://www.w3.org/2000/svg";
  function node(tag,attrs,parent){
    const el=document.createElementNS(ns,tag);
    for(const [key,value] of Object.entries(attrs))el.setAttribute(key,value);
    parent.appendChild(el);
    return el;
  }
  const art=node("svg",{viewBox:"-260 -140 520 280","aria-hidden":"true"},eye);
  const defs=node("defs",{},art);
  const irisGradient=node("radialGradient",{id:"kamuiIris"},defs);
  [[0,"#6d0209"],[.24,"#cb0915"],[.58,"#a30812"],[.84,"#ed2630"],[1,"#340006"]].forEach(([offset,color])=>node("stop",{offset,"stop-color":color},irisGradient));
  const sclera=node("radialGradient",{id:"kamuiSclera",cx:".5",cy:".44",r:".58"},defs);
  [[0,"#d3b5b2"],[.55,"#887071"],[1,"#271216"]].forEach(([offset,color])=>node("stop",{offset,"stop-color":color},sclera));
  const aperture=node("clipPath",{id:"kamuiEyeAperture"},defs);
  node("path",{d:"M -248 0 Q 0 -196 248 0 Q 0 146 -248 0 Z"},aperture);
  const eyeball=node("g",{"clip-path":"url(#kamuiEyeAperture)"},art);
  node("ellipse",{rx:265,ry:130,fill:"url(#kamuiSclera)"},eyeball);
  node("circle",{r:96,fill:"url(#kamuiIris)",stroke:"#180005","stroke-width":5},eyeball);
  // Keep the 96 radial fibres in two static paths.
  const fibres=["",""];
  for(let i=0;i<96;i++){
    const angle=i*Math.PI*2/96,inner=35+10*Math.sin(i*4.32),outer=91-5*Math.cos(i*3.17);
    fibres[i%3?0:1]+="M "+(Math.cos(angle)*inner)+" "+(Math.sin(angle)*inner)+" L "+(Math.cos(angle+.027)*outer)+" "+(Math.sin(angle+.027)*outer)+" ";
  }
  node("path",{d:fibres[0],stroke:"#43030a","stroke-width":.75,opacity:.37},eyeball);
  node("path",{d:fibres[1],stroke:"#fc3d43","stroke-width":1.2,opacity:.23},eyeball);
  node("circle",{r:61,fill:"none",stroke:"#290006","stroke-width":2,opacity:.78},eyeball);
  const rotor=node("g",{},eyeball);
  const tomoe=node("g",{},rotor),mangekyou=node("g",{opacity:0},rotor);
  for(const angle of [0,120,240]){
    const mark=node("g",{transform:"rotate("+angle+")"},tomoe);
    node("circle",{cx:0,cy:-60,r:12,fill:"#080002"},mark);
    node("path",{d:"M -11 -62 C -17 -85 5 -90 18 -80 C 5 -81 7 -67 10 -57 Z",fill:"#080002"},mark);
    node("path",{d:"M 0 -13 C -20 -26 -31 -48 -23 -69 Q -14 -91 0 -95 C -9 -70 4 -48 29 -36 L 10 -13 Z",
      transform:"rotate("+angle+")",fill:"#080002"},mangekyou);
  }
  node("circle",{r:17,fill:"#060002"},eyeball);
  node("ellipse",{cx:-28,cy:-36,rx:15,ry:5,fill:"#ffe4df",opacity:.15,transform:"rotate(-28 -28 -36)"},eyeball);
  node("path",{d:"M -248 0 Q 0 -196 248 0",fill:"none",stroke:"#090103","stroke-width":9,"stroke-linecap":"round"},art);
  node("path",{d:"M -248 0 Q 0 146 248 0",fill:"none",stroke:"#43141b","stroke-width":5,"stroke-linecap":"round"},art);

  const crackLayer=stage.querySelector(".kamui-cracks");
  const cracks=node("svg",{viewBox:"0 0 1200 800",preserveAspectRatio:"none","aria-hidden":"true"},crackLayer);
  // Each path connects to the previous band so the fractures propagate from the eye.
  const crackPaths=[
    "M600 344 568 311 557 273 521 247 M600 344 640 314 668 316 707 278 M600 344 641 370 668 408 722 435 M600 344 574 378 541 392 512 443 M600 344 559 349 531 335 476 354 M600 344 603 296 627 258",
    "M521 247 473 233 453 196 394 176 M473 233 449 254 395 253 M707 278 731 232 792 203 824 166 M731 232 705 213 707 177 M722 435 740 483 801 505 843 554 M740 483 717 502 716 540 M512 443 448 473 416 541 365 557 M448 473 403 458 361 487 M476 354 419 327 368 349 280 332 M627 258 613 211 645 152",
    "M394 176 364 119 286 92 230 5 M364 119 315 142 262 125 M824 166 900 144 913 87 1045 8 M900 144 942 173 1024 157 1080 180 M843 554 920 571 962 620 1050 657 1103 762 M962 620 1007 600 1111 602 1200 643 M365 557 306 625 218 630 143 696 104 800 M306 625 302 690 346 760 M280 332 213 361 123 336 49 374 0 361 M213 361 180 421 92 447 M645 152 635 92 685 49 688 0"
  ];
  const crackBands=crackPaths.map(d=>{
    const band=node("g",{class:"kamui-crack-band"},cracks);
    node("path",{d,class:"kamui-crack-edge"},band);
    node("path",{d,class:"kamui-crack-core"},band);
    return band;
  });
  const fragments=[];
  const fragmentLayer=stage.querySelector(".kamui-fragments");
  const shardShapes=["6,8 92,17 56,89 34,54","8,46 84,5 66,63 24,96","4,18 74,9 93,62 48,92"];
  const shardPos=[[37,35,68,-1,-.65],[53,29,51,.18,-1],[64,37,72,1,-.46],[61,49,79,1,.50],[48,53,56,-.06,1],[37,48,61,-1,.63]];
  shardPos.forEach(([x,y,size,dx,dy],i)=>{
    const shard=node("svg",{class:"kamui-shard",viewBox:"0 0 100 100"},fragmentLayer);
    shard.style.cssText="left:"+x+"%;top:"+y+"%;--size:"+size+"px";
    node("polygon",{points:shardShapes[i%shardShapes.length]},shard);
    fragments.push({shard,dx,dy});
  });

  function animate(target,frames,duration,delay=0){
    if(!motion||document.hidden)return;
    const animation=target.animate(frames,{duration,delay,easing:"cubic-bezier(.2,.65,.25,1)",fill:"forwards"});
    animations.push(animation);
    return animation;
  }
  function opacity(target,from,to,duration,delay=0){
    return animate(target,[{opacity:from},{opacity:to}],duration,delay);
  }
  const timeline=[
    {id:"red-clouds",progress:0,label:"Red clouds",pace:140,play(){
      opacity(veil,1,.56,390);
      animate(emblem,[{opacity:.12,transform:"scale(.84)"},{opacity:.48,transform:"scale(1)"}],400);
    }},
    {id:"eye-reveal",progress:15,label:"Sharingan reveal",pace:170,play(){
      const emblemOpacity=getComputedStyle(emblem).opacity,veilOpacity=getComputedStyle(veil).opacity;
      animate(eye,[{opacity:0,transform:"scale(.80)"},{opacity:1,transform:"scale(1)"}],390);
      opacity(emblem,emblemOpacity,0,220);
      opacity(veil,veilOpacity,.30,360);
    }},
    {id:"awakening",progress:40,label:"Awakening",pace:175,play(){
      animate(rotor,[{transform:"rotate(0deg)"},{transform:"rotate(112deg)"}],720);
      animate(aura,[{opacity:0,transform:"scale(.9)"},{opacity:.78,offset:.58},{opacity:.57,transform:"scale(1.10)"}],480);
      animate(rings,[{opacity:0,transform:"scale(.80)"},{opacity:.74,offset:.38},{opacity:.35,transform:"scale(1.10)"}],510);
    }},
    {id:"genjutsu-cracks",progress:75,label:"Genjutsu cracks",pace:175,play(){
      // Reveal connected bands outward in three paints, then fade the layer as one surface.
      crackBands.forEach((band,i)=>opacity(band,0,1,1,i*49));
      opacity(crackLayer,0,1,160);
      opacity(tomoe,1,0,230);
      opacity(mangekyou,0,1,230);
    }},
    {id:"illusion-shatter",progress:95,label:"Illusion shatter",pace:240,play(){
      const ringOpacity=getComputedStyle(rings).opacity;
      const auraOpacity=getComputedStyle(aura).opacity;
      const {opacity:eyeOpacity,transform:eyeTransform}=getComputedStyle(eye);
      opacity(crackLayer,1,0,240);
      opacity(rings,ringOpacity,0,220);
      opacity(aura,auraOpacity,.22,235);
      animate(eye,[{opacity:eyeOpacity,transform:eyeTransform},{opacity:0,transform:"scale(1.08)"}],260);
      const drift=Math.min(125,innerWidth*.20);
      for(const [i,{shard,dx,dy}] of fragments.entries()){
        animate(shard,[{opacity:.86,transform:"translate3d(-50%,-50%,0) scale(.84)"},
          {opacity:0,transform:"translate3d(calc(-50% + "+dx*drift+"px),calc(-50% + "+dy*drift+"px),0) rotate("+(i%2?28:-34)+"deg) scale(.66)"}],280,i%3*12);
      }
    }},
    {id:"website-reveal",progress:100,label:"Website reveal"}
  ];
  let queued=-1,sequence=Promise.resolve(),activeStage=null,releasePause=null;
  let stopped=false,ready=false,skipped=false,disposed=false;

  function enter(step){
    activeStage=step;
    stage.dataset.stage=step.id;
    percent.textContent=step.progress+"%";
    meter.setAttribute("aria-valuenow",String(step.progress));
    fill.style.transform="scaleX("+step.progress/100+")";
    label.textContent=step.label;
    const phase="Sharingan · "+step.label;
    rlPerf.setPhase(phase);
    window.rlBoot?.mark?.(phase);
    stage.dispatchEvent(new CustomEvent("rl:loader-stage",{bubbles:true,detail:{
      theme:"naruto",stage:step.id,progress:step.progress,at:performance.now()
    }}));
  }
  // Only one stage dwell is pending at a time. It can be released immediately on skip or recovery.
  function wait(duration){
    if(!motion||skipped||document.hidden)return;
    return new Promise(resolve=>{
      const timer=setTimeout(complete,duration);
      releasePause=complete;
      function complete(){
        clearTimeout(timer);
        releasePause=null;
        resolve();
      }
    });
  }
  function advance(id){
    const target=timeline.findIndex(step=>step.id===id);
    while(queued<target){
      const step=timeline[++queued];
      sequence=sequence.then(()=>{
        if(stopped||skipped)return;
        enter(step);
        if(motion&&!document.hidden)step.play();
        return wait(step.pace);
      });
    }
    return sequence;
  }
  function skip(){
    if(!ready||stopped)return;
    skipped=true;
    skipButton.hidden=true;
    releasePause?.();
  }
  skipButton.addEventListener("click",skip);
  if(!motion)veil.style.opacity=".30";

  async function reveal(success,stale){
    if(stopped)return;
    const revealStep=timeline.at(-1);
    if(success)enter({...revealStep,label:stale?"Website reveal · cached stats":revealStep.label});
    else enter({id:"recovery",progress:activeStage?.progress??0,label:"Statistics unavailable"});
    skipButton.hidden=true;
    const duration=skipped||!success?160:330;
    const visualLayers=[veil,caption,aura];
    if(skipped||!success)visualLayers.push(eye,emblem,rings,crackLayer);
    const currentOpacity=motion?visualLayers.map(layer=>getComputedStyle(layer).opacity):[];
    if(dashboard)dashboard.inert=true;
    // Fade the shell into view. Its existing card entrances start after the
    // cinematic releases, so they do not compete with the shatter and veil.
    document.body.classList.add("kamui-revealing");
    const fade=visualLayers.map((layer,i)=>opacity(layer,currentOpacity[i],0,duration));
    if(dashboard)fade.push(opacity(dashboard,0,1,duration));
    if(fade[0]){
      let watchdog;
      try{
        await Promise.race([
          Promise.allSettled(fade.map(animation=>animation?.finished)),
          new Promise(resolve=>{watchdog=setTimeout(resolve,duration+150);})
        ]);
      }finally{clearTimeout(watchdog);}
    }
    if(dashboard)dashboard.inert=false;
    if(success&&skipped&&!stopped)document.getElementById("refresh")?.focus({preventScroll:true});
  }
  function dispose(){
    if(disposed)return;
    disposed=true;
    stopped=true;
    releasePause?.();
    skipButton.removeEventListener("click",skip);
    if(dashboard)dashboard.inert=false;
    animations.forEach(animation=>animation.cancel());
    animations.length=0;
    stage.remove();
    loader.classList.remove("kamui-loading");
    document.body.classList.remove("kamui-revealing");
    uncoverNarutoBackground();
    rlPerf.setPhase("");
  }
  advance("red-clouds");
  return {advance,dispose,async finish(success,stale){
    if(success){
      ready=true;
      skipButton.hidden=!motion;
      await advance("illusion-shatter");
    }else{
      // Stop queued stages after a failed request without reporting 100%.
      skipped=true;
      releasePause?.();
    }
    await reveal(success,stale);
  }};
})();
function disposeSharinganLoader(){
  sharinganLoader?.dispose();
  sharinganLoader=null;
}

/* Let the blade reveal and initial statistics load concurrently. */
const loaderFinished=new Promise(resolve=>{
  if(document.documentElement.classList.contains("debug-entry")||document.documentElement.classList.contains("debug-safe")){resolve();return;}
  if(katana.active) { katana.introDone.then(resolve); return; }
  if(sharinganLoader) { resolve(); return; }
  const clock=document.getElementById("loaderClock");
  if(!clock) { resolve(); return; }
  if(reduceMotion) { setTimeout(resolve,700); return; }
  const finish=()=>{
    clearTimeout(timer);
    clock.removeEventListener("animationend",onEnd);
    resolve();
  };
  const onEnd=e=>{if(e.animationName==="loaderClock")finish();};
  clock.addEventListener("animationend",onEnd);
  const timer=setTimeout(finish,LOADER_MS+1200);
});
let initialLoadFinished=false;
document.addEventListener("rl:boot-recovered",()=>{
  katana.stop?.();
  disposeSharinganLoader();
  uncoverNarutoBackground();
  startDashboardExtras();
});
function retireLoader(loader,delay){
  if(!loader)return;
  loader.classList.add("loader-hidden");
  loader.setAttribute("aria-hidden","true");
  const retire=()=>{
    loader.hidden=true;
    disposeSharinganLoader();
    katana.dispose?.();
  };
  if(delay)setTimeout(retire,delay);else retire();
}
async function finishInitialLoading(success=true,stale=false) {
  if(initialLoadFinished||window.rlBoot?.state.recovered)return;
  initialLoadFinished=true;
  window.rlBoot?.mark?.("Loader finish requested");
  rlPerf.begin("Initial loading / reveal",LOADER_MS+1600);
  if(!katana.active&&!sharinganLoader&&success)await loaderFinished;
  const loader=document.getElementById("loadingScreen");
  let fade=reduceMotion?0:600;
  if(katana.active){
    await katana.finish(()=>{},success,stale);
    fade=reduceMotion?0:850;
    loader.style.transitionDuration=fade+"ms";
    if(success&&!reduceMotion){
      loader.style.transitionTimingFunction="ease-in-out";
      document.body.classList.add("katana-reveal");
    }
  } else if(sharinganLoader){
    await sharinganLoader.finish(success,stale);
    fade=0;
  }
  if(window.rlBoot?.state.recovered)return;
  document.body.classList.add("revealed");
  retireLoader(loader,fade);
  window.rlBoot?.ready();
  startDashboardExtras();
  applyQueuedTheme();
}
let twitchCheckPending=false;
async function updateTwitchLive() {
  const link=document.getElementById("twitchLive");
  if(!link||twitchCheckPending) return;
  twitchCheckPending=true;
  const controller=new AbortController();
  const timer=setTimeout(()=>controller.abort(),8000);
  try {
    const response=await fetch("/twitch-live",{cache:"no-store",signal:controller.signal});
    if(!response.ok) throw new Error("Live status unavailable");
    const status=await response.json();
    link.hidden=status.live!==true;
  } catch (_) { link.hidden=true; }
  finally { clearTimeout(timer); twitchCheckPending=false; }
}
async function loadStats(initial=false) {
  const button=document.getElementById("refresh");
  if(button.disabled&&!initial)return;
  if(!initial)void updateTwitchLive();
  const status=document.getElementById("status");
  const error=document.getElementById("error");
  button.disabled=true;
  status.textContent="Fetching player statistics...";
  error.replaceChildren();

  let success=false,stale=false,sessionExpired=false;const simulation=rlPerf.simulationMode();const diagnosticPath=simulation?"Simulation / "+simulation:"/get-skills";
  const controller=new AbortController();
  const timeout=setTimeout(()=>controller.abort(),35000);
  const apiStarted=performance.now();const diagnosticTask=rlPerf.taskStart("Skills request",37000);let diagnosticStatus=0,apiMS=null;window.rlBoot?.mark?.("Skills request started");
  const cinematic=initial&&sharinganLoader?sharinganLoader:null;
  try {
    cinematic?.advance("eye-reveal");
    const response=await rlPerf.skillsFetch(controller.signal);diagnosticStatus=response.status;
    if(diagnosticStatus===401&&!simulation){
      sessionExpired=true;
      document.documentElement.classList.add("debug-entry");
      disposeSharinganLoader();
      location.reload();
      return;
    }
    if(!response.ok) {
      let message="API returned HTTP "+response.status;
      try { const body=await response.json(); if(body.error) message=body.error; } catch (_) {}
      throw new Error(message);
    }
    cinematic?.advance("awakening");
    const data=await response.json();
    apiMS=performance.now()-apiStarted;
    clearTimeout(timeout);
    if(!simulation)rlPerf.validateSkills(data);
    if(!Array.isArray(data.Skills)) throw new Error("The API response did not contain a Skills list.");
    window.rlBoot?.mark?.("Skills decoded");
    cinematic?.advance("genjutsu-cracks");
    renderSkills(data.Skills,data);window.rlBoot?.mark?.("Stats rendered");
    success=true;rlPerf.networkResult(diagnosticPath,diagnosticStatus,"OK",apiMS);
    stale=Boolean(data.StatsStale);
    const fetched=new Date(data.StatsFetchedAt||Date.now());
    const time=Number.isNaN(fetched.getTime())?"unknown":fetched.toLocaleTimeString();
    status.textContent=(data.StatsStale?"Cached statistics (live update unavailable)":"Updated")+" "+time+" \u00b7 "+data.Skills.length+" playlists loaded";
  } catch(err) {
    rlPerf.networkResult(diagnosticPath,diagnosticStatus,err.name==="AbortError"?"Timeout":diagnosticStatus>=400?"HTTP failure":"Response or render failure",performance.now()-apiStarted);
    if(!simulation)rlPerf.fault("Skills API failure",err);
    error.appendChild(createElement("div","error","Could not load statistics: "+(err.name==="AbortError"?"Request timed out.":err.message)));
    status.textContent="Statistics unavailable. Try refreshing.";
  } finally {
    clearTimeout(timeout);
    rlPerf.taskEnd(diagnosticTask);window.rlBoot?.api(apiMS??performance.now()-apiStarted);
    button.disabled=false;
    if(initial&&!sessionExpired) {try{await finishInitialLoading(success,stale);}catch(_){window.rlBoot?.recover("Loading animation failed");}}
  }
  return {success,status:diagnosticStatus,simulation};
}

async function loadProfile() {
  const img=document.getElementById("avatarImg");
  try {
    const response=await fetch("/player-profile",{cache:"default"});
    if(!response.ok) return;
    const info=await response.json();
    if(info.name) document.getElementById("playerName").textContent=info.name;
    if(info.avatar)img.src=info.avatar;
  } catch (_) { /* keep the built-in name and avatar */ }
  finally {if(img&&!img.hasAttribute("src"))img.src=img.dataset.src;}
}

initAppearance();
initSocials();
(function initRankAnimationSample(){
  const host=document.getElementById("rankAnimationSample"),buttons=document.getElementById("rankAnimationExamples");if(!host||!buttons||document.documentElement.classList.contains("debug-entry"))return;
  const mock=(tier,mmr)=>({Playlist:11,Tier:tier,Division:0,MMR:(mmr-100)/20,MatchesPlayed:120,WinStreak:3});
  function render(tier,mmr){const card=makeModeCard(mock(tier,mmr),0,null,0,"");card.classList.add("no-enter");card.querySelector(".mode-peak")?.remove();host.replaceChildren(card);return card;}
  const examples={league:[18,19,1420,1445],tier:[19,20,1560,1585],down:[20,19,1585,1555],leagueDown:[22,21,1870,1845],ssl:[21,22,1860,1885,"coronation"],sslUltimate:[21,22,1860,1885,"ultimate"],sslAchievement:[21,22,1860,1885,"achievement"],sslBeyond:[21,22,1860,1885,"beyond"],sslDiamond:[21,22,1860,1885,"diamond"],sslFinal:[21,22,1860,1885,"final"]};
  const chooser=document.getElementById("rankDemotionChoice"),playChoice=document.getElementById("rankDemotionPlay");
  for(let oldTier=2;oldTier<=22;oldTier++){const newTier=oldTier-1,option=document.createElement("option");option.value=String(oldTier);option.textContent=rankNames[oldTier]+" → "+rankNames[newTier];chooser?.appendChild(option);}if(chooser)chooser.value="20";
  render(18,1420);
  let previewTimer=0;
  function playExample([oldTier,newTier,oldMMR,newMMR,sslStyle]){rlPerf.cancelTracked(previewTimer);render(oldTier,oldMMR);previewTimer=rlPerf.trackedTimeout("Rank preview delay",()=>{const card=render(newTier,newMMR);animateRankCard(card,oldMMR,newMMR,oldTier,newTier,sslStyle);},350);}
  rlPerf.listen(buttons,"click",e=>{const button=e.target.closest("[data-rank-example]");if(!button||!buttons.contains(button))return;const example=examples[button.dataset.rankExample];if(example)playExample(example);},false,"Rank preview");
  playChoice?.addEventListener("click",()=>{const oldTier=Number(chooser?.value);if(!Number.isInteger(oldTier)||oldTier<2||oldTier>22)return;const thresholds=[0,0,155,215,275,335,395,455,515,575,635,695,755,815,875,935,995,1075,1195,1435,1575,1700,1875];const oldMMR=thresholds[oldTier]+5;playExample([oldTier,oldTier-1,oldMMR,oldMMR-12]);});
})();

rlPerf.listen(document.getElementById("refresh"),"click",()=>loadStats(false),false,"Stats refresh");
let extrasStarted=false;
function startDashboardExtras(){
  if(extrasStarted||document.documentElement.classList.contains("debug-entry"))return;
  extrasStarted=true;
  requestAnimationFrame(()=>requestAnimationFrame(()=>{
    try{initHistoryPreview();}catch(err){rlPerf.fault("History initialization failed",err);}
    void loadProfile();
    void updateTwitchLive();
  }));
}
if(!document.documentElement.classList.contains("debug-entry"))void loadStats(true);
else if(!document.documentElement.classList.contains("login-required"))window.rlBoot?.ready();

/* Isolated illustrative MMR chart. Never writes or mixes in real history. */
function initHistoryPreview(){
  const root=document.getElementById("mmrPreview");
  if(!root)return;
  const svg=document.getElementById("historySvg"),plot=document.getElementById("historyPlot"),tip=document.getElementById("historyTooltip"),scrub=document.getElementById("historyScrubber"),detail=document.getElementById("historyDetail");
  const ns="http://www.w3.org/2000/svg",day=86400000;
  const offsets=[0,55,112,76,-35,-92,25,145,218,130,65,190,275,160,35,-65,95,230,320,185,70,155,285,390,250,105,-45,90,210,345,190,50,160,315,420,255,115,20,180,340,465,280,145,60,220,395,260,335];
  const base={10:1130,11:1430,13:1290};
  // Preview peak belongs to an actual sample in the generated range, never a fictional off-curve value.
  let demoPeakIndex=0;
  function demoPeakValue(){return fullPoints[demoPeakIndex]?.v??0;}
  let peakFull=false,customWindow=null,customTab="duration";
  const customLimits={minutes:1440,hours:720,days:3650,months:120,years:10};
  const customCount=document.getElementById("historyCustomCount"),customUnit=document.getElementById("historyCustomUnit"),customPanel=document.getElementById("historyCustomPanel"),customButton=document.getElementById("historyCustomButton"),customHint=document.getElementById("historyCustomHint");
  const customFrom=document.getElementById("historyCustomFrom"),customTo=document.getElementById("historyCustomTo");
  const dateText=d=>[d.getFullYear(),String(d.getMonth()+1).padStart(2,"0"),String(d.getDate()).padStart(2,"0")].join("-");
  const today=new Date(),oldest=new Date(today);oldest.setFullYear(oldest.getFullYear()-10);
  customFrom.min=customTo.min=dateText(oldest);customFrom.max=customTo.max=dateText(today);
  customTo.value=dateText(today);const initialFrom=new Date(today);initialFrom.setMonth(initialFrom.getMonth()-3);customFrom.value=dateText(initialFrom);
  function setLimit(){customCount.max=customLimits[customUnit.value];customCount.value=Math.min(customLimits[customUnit.value],Math.max(1,Math.floor(Number(customCount.value)||1)));customHint.textContent="Maximum "+customLimits[customUnit.value]+" "+customUnit.value+" · preview data only.";}
  customUnit.addEventListener("change",setLimit);
  const closeCustom=()=>{customPanel.hidden=true;customButton.setAttribute("aria-expanded","false");};
  customButton.addEventListener("click",()=>{customPanel.hidden=!customPanel.hidden;customButton.setAttribute("aria-expanded",String(!customPanel.hidden));});
  document.getElementById("historyCustomClose").addEventListener("click",closeCustom);
  document.addEventListener("pointerdown",e=>{if(!customPanel.hidden&&!customPanel.contains(e.target)&&!customButton.contains(e.target))closeCustom();});
  customPanel.addEventListener("keydown",e=>{if(e.key==="Escape"){closeCustom();customButton.focus();}});
  function switchCustomTab(tab){customTab=tab;document.getElementById("historyCustomDurationPane").hidden=tab!=="duration";document.getElementById("historyCustomDatesPane").hidden=tab!=="dates";document.getElementById("historyCustomDurationTab").setAttribute("aria-selected",String(tab==="duration"));document.getElementById("historyCustomDatesTab").setAttribute("aria-selected",String(tab==="dates"));customHint.textContent=tab==="duration"?"Maximum "+customLimits[customUnit.value]+" "+customUnit.value+" · preview data only.":"Select any dates within the last 10 years · preview data.";}
  document.getElementById("historyCustomDurationTab").addEventListener("click",()=>switchCustomTab("duration"));
  document.getElementById("historyCustomDatesTab").addEventListener("click",()=>switchCustomTab("dates"));
  customPanel.querySelectorAll("[data-custom-preset]").forEach(btn=>btn.addEventListener("click",()=>{const months=Number(btn.dataset.customPreset);customUnit.value=months>=12?"years":"months";customCount.value=months>=12?months/12:months;setLimit();customPanel.querySelectorAll("[data-custom-preset]").forEach(b=>b.setAttribute("aria-pressed",String(b===btn)));}));
  function activateCustom(label){const before=rangeSnapshot();clearSelection();range="custom";root.querySelectorAll("[data-history-range]").forEach(b=>b.setAttribute("aria-pressed","false"));customButton.setAttribute("aria-pressed","true");customButton.textContent="Custom · "+label;zoom=1;viewStart=0;document.getElementById("historyResetZoom").hidden=true;closeCustom();draw(true);updateNavigator();animateRangeChange(before);}
  document.getElementById("historyCustomApply").addEventListener("click",()=>{
    if(customTab==="duration"){
      const unit=customUnit.value,n=Number(customCount.value);
      if(!Number.isInteger(n)||n<1||n>customLimits[unit]){customHint.textContent="Enter a whole number between 1 and "+customLimits[unit];return;}
      const end=Date.now(),start=new Date(end);
      if(unit==="minutes")start.setTime(end-n*60000);
      else if(unit==="hours")start.setTime(end-n*3600000);
      else if(unit==="days")start.setTime(end-n*86400000);
      else if(unit==="months")start.setMonth(start.getMonth()-n);
      else start.setFullYear(start.getFullYear()-n);
      customWindow={start:start.getTime(),end};activateCustom(n+({minutes:"min",hours:"h",days:"d",months:"mo",years:"y"}[unit]));return;
    }
    const start=new Date(customFrom.value+"T00:00:00"),finish=new Date(customTo.value+"T23:59:59.999"),now=Date.now(),limit=new Date(now);limit.setFullYear(limit.getFullYear()-10);
    if(!Number.isFinite(start.getTime())||!Number.isFinite(finish.getTime())||start>finish||start.getTime()<new Date(dateText(limit)+"T00:00:00").getTime()||start.getTime()>now||finish.getTime()-start.getTime()>10*366*86400000){customHint.textContent="Choose valid dates within the last 10 years.";return;}
    customWindow={start:start.getTime(),end:Math.min(now,finish.getTime())};activateCustom(customFrom.value.slice(0,7)+" – "+customTo.value.slice(0,7));
  });
  setLimit();
  let mode=11,range="7",points=[],fullPoints=[],viewStart=0,coords=[],active=0,width=0,height=0,marker,line,circle,comparisonSeries=[],comparisonMarkers=[],segmentLines=[],colors=true,ranks=true,compare=false,zoom=1;
  const signed=n=>(n>0?"+":"")+n;
  const changeDirection=n=>n>0?"gain":n<0?"loss":"flat";
  const demoRanks={10:[[1150,"GC I"],[1250,"GC II"],[1350,"GC III"]],11:[[1435,"GC I"],[1575,"GC II"],[1700,"GC III"]],13:[[1435,"GC I"],[1575,"GC II"],[1700,"GC III"]]};
  const demoRankTiers={"GC I":19,"GC II":20,"GC III":21};
  function makeRankZones(parent){
    const g=node("g",{"pointer-events":"none","aria-hidden":"true","class":"history-rank-icons"},parent);
    const badges=Array.from({length:3},()=>node("image",{width:32,height:32,opacity:".98"},g));
    return {g,badges};
  }
  function paintRankZones(z,min,max,l,r,t,b){
    z.g.setAttribute("visibility",ranks?"visible":"hidden");if(!ranks)return;
    const guides=demoRanks[mode],y=v=>b-(v-min)/(max-min||1)*(b-t);
    let previous=-Infinity;
    z.badges.forEach((el,i)=>{const [v,name]=guides[guides.length-1-i],yy=y(v),visible=v>min&&v<max&&yy-previous>=34;el.setAttribute("visibility",visible?"visible":"hidden");if(visible){previous=yy;const url=rankBadgeURL(demoRankTiers[name]);if(el.getAttribute("href")!==url)el.setAttribute("href",url);el.setAttribute("x",r-35);el.setAttribute("y",Math.max(t,Math.min(b-32,yy-16)));}});
  }
  function annotationPosition(x,y,w,h,above,l,r,t,b,occupied){
    const clamp=(n,a,b)=>Math.max(a,Math.min(Math.max(a,b),n));
    const candidates=[];
    for(const dy of (above?[-27,10,-48,31,-69,52]:[10,-27,31,-48,52,-69])){
      for(const dx of [0,-w*.65,w*.65,-w*1.25,w*1.25]){
        const box={x:clamp(x-w/2+dx,l+2,r-w-2),y:clamp(y+dy,t+2,b-h-2),w,h};
        const collides=occupied.some(o=>box.x<o.x+o.w+4&&box.x+box.w+4>o.x&&box.y<o.y+o.h+3&&box.y+box.h+3>o.y);
        if(!collides)candidates.push({...box,cost:Math.abs(box.x+w/2-x)+Math.abs(box.y-(y+(above?-27:10)))});
      }
    }
    candidates.sort((a,b)=>a.cost-b.cost);
    if(!candidates.length)return null;
    const result=candidates[0];occupied.push(result);return result;
  }
  function makePeakGuide(parent){
    const g=node("g",{"pointer-events":"none","aria-hidden":"true",visibility:"hidden"},parent);
    node("circle",{r:8,fill:"#e8b95b","fill-opacity":".17"},g);
    node("circle",{r:5,fill:"#f6c75f",stroke:"var(--panel)","stroke-width":"1.5"},g);
    return g;
  }
  function paintPeakGuide(guide,point,l,r,t,b){
    const inside=point&&point.x>=l-.01&&point.x<=r+.01&&point.y>=t-.01&&point.y<=b+.01;
    guide.setAttribute("visibility",inside?"visible":"hidden");
    if(inside)guide.setAttribute("transform","translate("+point.x+" "+point.y+")");
    const state=document.getElementById("historyLifetimeRange"),text=inside?"In view":"Outside view";
    if(state&&state.textContent!==text)state.textContent=text;
  }
  function makeMovingExtrema(parent){
    return ["HIGH","LOW"].map((kind,i)=>{const g=node("g",{"pointer-events":"none","class":"history-moving-extreme"},parent),glyph=node("path",{d:i?"M-4.8 -2.4 L4.8 -2.4 L0 4.8 Z":"M0 -4.8 L4.8 0 L0 4.8 L-4.8 0 Z",fill:i?"var(--panel)":"var(--history-line)",stroke:i?"var(--history-line)":"var(--bg)","stroke-width":i?1.8:1.5},g),tag=node("g",{},g),rect=node("rect",{height:18,rx:6,fill:"var(--panel)",stroke:"var(--history-line)","stroke-opacity":".32"},tag),text=node("text",{"text-anchor":"middle",fill:"var(--history-line)","font-size":10,"font-weight":650,y:12},tag);return {g,glyph,tag,rect,text,kind,position:null};});
  }
  function paintMovingExtrema(markers,targets,l,r,t,b,blend=1){
    const occupied=[];
    if(ranks)occupied.push({x:r-37,y:t,w:37,h:b-t});
    markers.forEach((m,i)=>{const q=targets[i];if(!q)return;const old=m.position||q,xx=old.x+(q.x-old.x)*blend,yy=old.y+(q.y-old.y)*blend,val=old.v+(q.v-old.v)*blend;m.position={x:xx,y:yy,v:val};
      const x=Math.max(l,Math.min(r,xx)),y=Math.max(t,Math.min(b,yy)),caption=m.kind+" · "+Math.round(val),w=Math.max(61,caption.length*5.8+14);
      const box=annotationPosition(x,y,w,18,!i,l,r,t,b,occupied);
      m.g.setAttribute("transform","translate("+x+" "+y+")");m.tag.setAttribute("visibility",box?"visible":"hidden");
      if(box){m.tag.setAttribute("transform","translate("+(box.x+w/2-x)+" "+(box.y-y)+")");m.rect.setAttribute("x",-w/2);m.rect.setAttribute("width",w);m.text.textContent=caption;}
    });
  }
  function extremaTargets(values,ys,xAt,first=0,last=values.length-1){
    let high=first,low=first;for(let i=first+1;i<=last;i++){if(values[i]>values[high])high=i;if(values[i]<values[low])low=i;}return [high,low].map(i=>({x:xAt(i),y:ys(i),v:values[i]}));
  }
  const compareColors={10:"#72b8f5",11:"#eebc62",13:"#a996fa"};
  const names={10:"1v1",11:"2v2",13:"3v3"};
  function seriesFor(m,span,count,now){return Array.from({length:count},(_,i)=>{const trend=170*Math.sin(i/Math.max(12,count/9)+m)+95*Math.sin(i/Math.max(5,count/33)+m*.6);const noise=22*Math.sin(i*1.73+m)+14*Math.cos(i*2.91+m*.4);const drift=135*i/Math.max(1,count-1);return {t:now-span*day+(i/Math.max(1,count-1))*span*day,v:Math.round(base[m]+trend+noise+drift)};});}
  function historyRenderIndices(data,first,last,budget,value){
    const count=last-first+1;
    if(count<=budget)return Array.from({length:count},(_,i)=>first+i);
    const buckets=Math.max(1,Math.floor((budget-2)/2)),result=[first];
    for(let k=0;k<buckets;k++){
      const a=first+1+Math.floor(k*(count-2)/buckets),b=first+Math.floor((k+1)*(count-2)/buckets);
      if(b<a)continue;
      let low=a,high=a;
      for(let i=a+1;i<=b;i++){if(value(data[i])<value(data[low]))low=i;if(value(data[i])>value(data[high]))high=i;}
      result.push(Math.min(low,high));if(low!==high)result.push(Math.max(low,high));
    }
    result.push(last);return result;
  }
  let historyQuality=1,historySlowFrames=0,historyFastFrames=0,historyLastPaint=0;
  function historyRenderBudget(pixelWidth){return Math.max(80,Math.floor(pixelWidth*2*historyQuality));}
  // Selection indices refer to the full dataset, never the rendered sample.
  let selection=null,selectionEnabled=false,selectionPointer=null,selectionFrameId=0,selectionShape=null,rangeAnimation=null;
  const selectionPanel=document.getElementById("historySelection"),selectionToggle=document.getElementById("historySelectRange"),selectionStart=document.getElementById("historySelectionStart"),selectionEnd=document.getElementById("historySelectionEnd"),selectionHint=document.getElementById("historySelectionHint"),selectionStats=document.getElementById("historySelectionStats");
  const selectionFields=["Start MMR","End MMR","Net change","Matches","Highest","Lowest","Average","Best streak","Worst streak","Duration"];
  const selectionValues=selectionFields.map(name=>{const box=document.createElement("div"),label=document.createElement("small"),value=document.createElement("strong");label.textContent=name;value.textContent="—";box.append(label,value);selectionStats.appendChild(box);return value;});
  function selectionSummary(data,a,b){
    const lo=Math.min(a,b),hi=Math.max(a,b),rows=data.slice(lo,hi+1),values=rows.map(p=>p.v);
    let up=0,down=0,best=0,worst=0;
    for(let i=1;i<values.length;i++){const d=values[i]-values[i-1];up=d>0?up+d:0;down=d<0?down+d:0;best=Math.max(best,up);worst=Math.min(worst,down);}
    return {first:values[0],last:values.at(-1),change:values.at(-1)-values[0],matches:hi-lo,high:Math.max(...values),low:Math.min(...values),average:Math.round(values.reduce((a,b)=>a+b,0)/values.length),best,worst,duration:rows.at(-1).t-rows[0].t};
  }
  function selectionDuration(ms){const minutes=Math.round(ms/60000),days=Math.floor(minutes/1440),hours=Math.floor(minutes%1440/60),mins=minutes%60;return (days?days+"d ":"")+(hours?hours+"h ":"")+(mins||!days&&!hours?mins+"m":"");}
  function refreshSelection(){
    if(!selection||!selectionEnabled||!fullPoints.length){if(selectionShape)selectionShape.setAttribute("visibility","hidden");return;}
    const a=Math.min(...selection),b=Math.max(...selection),start=Math.round(viewStart*(fullPoints.length-points.length));
    selectionStart.max=selectionEnd.max=fullPoints.length-1;selectionStart.value=a;selectionEnd.value=b;
    const stats=selectionSummary(fullPoints,a,b);
    const values=[stats.first,stats.last,signed(stats.change),stats.matches,stats.high,stats.low,stats.average,signed(stats.best),signed(stats.worst),selectionDuration(stats.duration)];
    values.forEach((v,i)=>selectionValues[i].textContent=v);
    selectionHint.textContent=new Date(fullPoints[a].t).toLocaleString()+" – "+new Date(fullPoints[b].t).toLocaleString();
    if(!coords.length)return;
    if(!selectionShape||!selectionShape.isConnected){selectionShape=node("g",{"class":"history-range-shade","pointer-events":"none"});node("rect",{fill:"var(--history-line)","fill-opacity":".11"},selectionShape);for(let i=0;i<2;i++)node("line",{stroke:"var(--history-line)","stroke-width":"1.5","stroke-dasharray":"4 3"},selectionShape);}
    const left=Math.max(0,a-start),right=Math.min(points.length-1,b-start),visible=left<=right&&a<=start+points.length-1&&b>=start;
    selectionShape.setAttribute("visibility",visible?"visible":"hidden");if(!visible)return;
    const x1=coords[left].x,x2=coords[right].x,rect=selectionShape.children[0];
    for(const [k,v] of Object.entries({x:x1,y:13,width:Math.max(2,x2-x1),height:height-42}))rect.setAttribute(k,v);
    [x1,x2].forEach((x,i)=>{const l=selectionShape.children[i+1];l.setAttribute("x1",x);l.setAttribute("x2",x);l.setAttribute("y1",13);l.setAttribute("y2",height-29);});
  }
  function clearSelection(){selection=null;selectionEnabled=false;selectionPointer=null;cancelAnimationFrame(selectionFrameId);selectionFrameId=0;selectionToggle.setAttribute("aria-pressed","false");selectionPanel.hidden=true;plot.classList.remove("is-selecting");if(selectionShape)selectionShape.remove();selectionShape=null;}
  selectionToggle.addEventListener("click",()=>{if(selectionEnabled){clearSelection();return;}if(!points.length||zoomAnim||rangeAnimation)return;stopReplay();selectionEnabled=true;selectionToggle.setAttribute("aria-pressed","true");selectionPanel.hidden=false;plot.classList.add("is-selecting");const first=Math.round(viewStart*(fullPoints.length-points.length));selection=[first,first+points.length-1];refreshSelection();});
  document.getElementById("historySelectionClear").addEventListener("click",clearSelection);
  selectionStart.addEventListener("input",()=>{if(selection){selection=[Math.min(Number(selectionStart.value),Math.max(...selection)),Math.max(...selection)];refreshSelection();}});
  selectionEnd.addEventListener("input",()=>{if(selection){selection=[Math.min(...selection),Math.max(Number(selectionEnd.value),Math.min(...selection))];refreshSelection();}});
  document.getElementById("historySelectionZoom").addEventListener("click",()=>{if(!selection)return;const a=Math.min(...selection),b=Math.max(...selection),z=Math.max(1,Math.min(64,fullPoints.length/Math.max(3,b-a+1)));const n=Math.min(fullPoints.length,Math.max(3,Math.ceil(fullPoints.length/z)));setZoom(z,undefined,n===fullPoints.length?0:Math.max(0,Math.min(1,((a+b)/2-(n-1)/2)/(fullPoints.length-n))));});
  function selectAt(e){const rect=svg.getBoundingClientRect(),x=(e.clientX-rect.left)*width/Math.max(1,rect.width);return Math.round(viewStart*(fullPoints.length-points.length))+nearestHistoryIndex(x);}
  svg.addEventListener("pointerdown",e=>{if(!selectionEnabled||zoomAnim||rangeAnimation||!coords.length||!e.isPrimary)return;e.preventDefault();e.stopImmediatePropagation();selectionPointer=e.pointerId;const idx=selectAt(e),old=selection;let anchor=idx;if(old&&old[0]!==old[1]){const edge=coords[0].x,step=(coords.at(-1).x-edge)/Math.max(1,coords.length-1),tolerance=Math.max(1,12/Math.max(1,step));if(Math.abs(idx-old[0])<=tolerance)anchor=old[1];else if(Math.abs(idx-old[1])<=tolerance)anchor=old[0];}selection=[anchor,idx];svg.setPointerCapture(e.pointerId);refreshSelection();},true);
  svg.addEventListener("pointermove",e=>{if(selectionPointer!==e.pointerId)return;e.preventDefault();e.stopImmediatePropagation();selection[1]=selectAt(e);if(!selectionFrameId)selectionFrameId=requestAnimationFrame(()=>{selectionFrameId=0;refreshSelection();});},true);
  for(const name of ["pointerup","pointercancel","lostpointercapture"])svg.addEventListener(name,e=>{if(selectionPointer!==e.pointerId)return;selectionPointer=null;cancelAnimationFrame(selectionFrameId);selectionFrameId=0;refreshSelection();});
  function timeOfDayStats(data){
    const groups=Array.from({length:4},(_,i)=>({label:["12 AM – 6 AM","6 AM – 12 PM","12 PM – 6 PM","6 PM – 12 AM"][i],count:0,net:0}));
    for(let i=1;i<data.length;i++){const g=groups[Math.floor(new Date(data[i].t).getHours()/6)];g.count++;g.net+=data[i].v-data[i-1].v;}
    return groups.map(g=>({...g,average:g.count?g.net/g.count:null}));
  }
  function refreshTimeAnalysis(){
    const rows=document.getElementById("historyTimeRows"),best=document.getElementById("historyTimeBest"),groups=timeOfDayStats(points);
    const winner=groups.filter(g=>g.count).sort((a,b)=>b.average-a.average)[0];
    best.textContent=winner?"Best average change: "+winner.label+" · "+signed(Number(winner.average.toFixed(1)))+" MMR/match":"Not enough matches";
    rows.replaceChildren(...groups.map(g=>{const row=createElement("div","history-time-row");row.append(createElement("span","",g.label),createElement("span","",g.count+" matches"),createElement("strong","",g.count?signed(g.net)+" MMR":"—"),createElement("small","",g.average===null?"—":signed(Number(g.average.toFixed(1)))+"/match"));return row;}));
  }
  function extraStats(){refreshTimeAnalysis();
    const now=Date.now(),today=seriesFor(mode,1,12,now),week=seriesFor(mode,7,20,now),session=today.slice(-5),vals=points.map(p=>p.v),changes=vals.slice(1).map((v,i)=>v-vals[i]);
    const data={historyToday:signed(today.at(-1).v-today[0].v),historyWeek:signed(week.at(-1).v-week[0].v),historySession:signed(session.at(-1).v-session[0].v),historyGain:signed(Math.max(0,...changes)),historyLoss:signed(Math.min(0,...changes)),historyLow:Math.min(...vals)};
    Object.entries(data).forEach(([id,v])=>document.getElementById(id).textContent=v);
  }
  function node(tag,attrs,parent=svg){const n=document.createElementNS(ns,tag);Object.entries(attrs).forEach(([k,v])=>n.setAttribute(k,v));parent.appendChild(n);return n;}
  function label(x,y,t,anchor="start"){const n=node("text",{x,y,fill:"var(--muted)","font-size":"11","text-anchor":anchor});n.textContent=t;return n;}
  let replayFrame=0,replayStart=0,replayDuration=1800,replaying=false,pausedAt=0,animationClip=null,miniStart=0,playbackProgress=0,lastReplayTime=0,clipRect=null,miniProgressEl=null,miniLineEl=null,miniDotsEl=null,animatedCounter=0,selectionFrame=0;
  const replayStatus=document.getElementById("historyReplayStatus"),playPause=document.getElementById("historyPlayPause"),speedControl=document.getElementById("historySpeed");
  const motionReduced=document.documentElement.classList.contains("debug-safe")?{matches:true}:window.matchMedia("(prefers-reduced-motion: reduce)");


  const playGlyph=[[7,5,12.5,8.5,12.5,15.5,7,19],[12.5,8.5,18,12,18,12,12.5,15.5]];
  const pauseGlyph=[[7,5,11,5,11,19,7,19],[13,5,17,5,17,19,13,19]];
  const morphPath=playPause.querySelector("[data-playback-morph]");
  let playbackMorphFrame=0,playbackMorphProgress=0,playbackMorphTarget=0,playbackMorphTime=0;
  function paintPlaybackGlyph(p){
    p=Math.max(0,Math.min(1,p));playbackMorphProgress=p;
    if(p===0){morphPath.setAttribute("d","M7 5 L18 12 L7 19 Z");return;}
    if(p===1){morphPath.setAttribute("d","M7 5 H11 V19 H7 Z M13 5 H17 V19 H13 Z");return;}
    morphPath.setAttribute("d",playGlyph.map((part,i)=>{const v=part.map((n,k)=>(n+(pauseGlyph[i][k]-n)*p).toFixed(3));return "M"+v[0]+" "+v[1]+" L"+v[2]+" "+v[3]+" L"+v[4]+" "+v[5]+" L"+v[6]+" "+v[7]+" Z";}).join(" "));
  }
  function playbackMorphTick(now){
    playbackMorphFrame=0;
    const dt=Math.max(0,Math.min(40,now-playbackMorphTime));playbackMorphTime=now;
    const delta=playbackMorphTarget-playbackMorphProgress;
    // Keep a single clock when the direction changes; never reset geometry or position.
    const step=Math.max(.003,dt/300);
    paintPlaybackGlyph(Math.abs(delta)<=step?playbackMorphTarget:playbackMorphProgress+Math.sign(delta)*step);
    if(playbackMorphProgress!==playbackMorphTarget)playbackMorphFrame=requestAnimationFrame(playbackMorphTick);
  }
  function setPlayState(playing){
    playPause.classList.toggle("is-playing",playing);
    playPause.setAttribute("aria-label",playing?"Pause history":pausedAt?"Resume history":"Play history");
    playbackMorphTarget=playing?1:0;
    if(motionReduced.matches){cancelAnimationFrame(playbackMorphFrame);playbackMorphFrame=0;paintPlaybackGlyph(playbackMorphTarget);return;}
    if(!playbackMorphFrame&&playbackMorphProgress!==playbackMorphTarget){playbackMorphTime=performance.now();playbackMorphFrame=requestAnimationFrame(playbackMorphTick);}
  }
  const baseDuration=()=>range==="1"?2400:range==="7"?3000:range==="30"?3600:4400;
  playbackMorphTick=rlPerf.wrap("Playback button morph",playbackMorphTick);
  let counterTarget=null;
  function displayMMR(value){
    const el=document.getElementById("historyCurrent"),target=Math.round(value);
    if(animatedCounter&&counterTarget===target)return;
    cancelAnimationFrame(animatedCounter);
    animatedCounter=0;
    counterTarget=target;
    const from=Number(el.textContent.replace(/,/g,""));
    if(motionReduced.matches||!Number.isFinite(from)||from===target){
      el.textContent=target;
      return;
    }
    const started=performance.now();
    function tick(t){
      const p=clamp01((t-started)/230);
      const text=String(Math.round(from+(target-from)*(1-Math.pow(1-p,3))));
      if(el.textContent!==text)el.textContent=text;
      animatedCounter=p<1?requestAnimationFrame(tick):0;
    }
    animatedCounter=requestAnimationFrame(tick);
  }
  function clearReplayVisuals(){svg.querySelectorAll("[data-history-animated]").forEach(n=>n.removeAttribute("clip-path"));if(animationClip){animationClip.remove();animationClip=null;}clipRect=null;if(miniLineEl)miniLineEl.style.clipPath="";if(miniDotsEl)miniDotsEl.style.clipPath="";if(miniProgressEl)miniProgressEl.style.width="100%";}
  function stopReplay(){cancelAnimationFrame(replayFrame);replaying=false;pausedAt=0;playbackProgress=0;clearReplayVisuals();setPlayState(false);replayStatus.textContent="Ready";}
  let replayVertices=[],miniScale=[0,1];
  function pointOnRenderedLine(vertices,x){
    if(!vertices.length)return null;
    if(x<=vertices[0].x)return vertices[0];if(x>=vertices.at(-1).x)return vertices.at(-1);
    let lo=0,hi=vertices.length-1;
    while(hi-lo>1){const m=(lo+hi)>>1;if(vertices[m].x<=x)lo=m;else hi=m;}
    const a=vertices[lo],b=vertices[hi],f=(x-a.x)/(b.x-a.x||1);
    return {x,y:a.y+(b.y-a.y)*f};
  }
  function updateMiniCursor(index){
    const halo=document.getElementById("historyMiniHalo");if(!halo||!fullPoints.length)return;
    const i=Math.max(0,Math.min(fullPoints.length-1,index)),a=Math.floor(i),b=Math.min(fullPoints.length-1,a+1),v=fullPoints[a].v+(fullPoints[b].v-fullPoints[a].v)*(i-a);
    halo.setAttribute("cx",(width*i/Math.max(1,fullPoints.length-1)).toFixed(2));halo.setAttribute("cy",(49-(v-miniScale[0])/miniScale[1]*42).toFixed(2));
  }
  function applyReplayProgress(){
    const p=Math.min(1,Math.max(0,playbackProgress)),eased=p*p*(3-2*p);
    if(!coords.length)return;
    const index=eased*(points.length-1),x=coords[0].x+(coords.at(-1).x-coords[0].x)*eased;
    if(clipRect)clipRect.setAttribute("width",x);
    const start=Math.round(viewStart*(fullPoints.length-points.length)),fullIndex=start+index,percent=100*fullIndex/Math.max(1,fullPoints.length-1);
    if(miniProgressEl)miniProgressEl.style.width=percent+"%";
    const inset="inset(0 "+(100-percent)+"% 0 0)";if(miniLineEl)miniLineEl.style.clipPath=inset;if(miniDotsEl)miniDotsEl.style.clipPath=inset;
    show(Math.min(points.length-1,Math.floor(index)),false,true);
    const pos=pointOnRenderedLine(replayVertices,x);if(pos){line.setAttribute("x1",pos.x);line.setAttribute("x2",pos.x);circle.setAttribute("cx",pos.x);circle.setAttribute("cy",pos.y);}
    for(const item of comparisonMarkers){const q=pointOnRenderedLine(item.replayVertices||[],x);if(q){item.dot.setAttribute("cx",q.x);item.dot.setAttribute("cy",q.y);}}
    updateMiniCursor(fullIndex);
    if(zoom===1)document.getElementById("historyMiniWindow")?.style.setProperty("--history-cursor",percent+"%");
    document.getElementById("historyCurrent").textContent=points[active].v;replayStatus.textContent=Math.round(p*100)+"%";
  }
  function replayTick(now){if(!replaying)return;const elapsed=Math.min(.08,Math.max(0,(now-lastReplayTime)/1000));lastReplayTime=now;playbackProgress=Math.min(1,playbackProgress+elapsed*1000*Number(speedControl.value)/baseDuration());applyReplayProgress();if(playbackProgress<1)replayFrame=requestAnimationFrame(replayTick);else{replaying=false;pausedAt=0;setPlayState(false);replayStatus.textContent="Finished";clearReplayVisuals();const dot=document.getElementById("historyMiniHalo");if(dot&&!motionReduced.matches){dot.classList.remove("history-finish-pulse");void dot.getBoundingClientRect();dot.classList.add("history-finish-pulse");}}}
  replayTick=rlPerf.wrap("History playback",replayTick);
  function replay(){rlPerf.begin("History playback",baseDuration()/Math.max(.5,Number(speedControl.value))+200);if(rangeAnimation){cancelRangeAnimation();renderViewport();}if(zoomAnim){const destination=zoomAnim;zoom=destination.targetZoom;viewStart=destination.targetStart;renderViewport();}stopReplay();if(!coords.length)return;if(motionReduced.matches){show(points.length-1);return;}playbackProgress=0;pausedAt=0;const defs=svg.querySelector("defs");animationClip=node("clipPath",{id:"historyReplayClip"},defs);clipRect=node("rect",{x:0,y:0,width:0,height:height},animationClip);miniProgressEl=document.getElementById("historyMiniProgress");miniLineEl=document.getElementById("historyMiniLine");miniDotsEl=document.getElementById("historyMiniDots");svg.querySelectorAll("[data-history-animated]").forEach(n=>n.setAttribute("clip-path","url(#historyReplayClip)"));replaying=true;setPlayState(true);lastReplayTime=performance.now();applyReplayProgress();replayFrame=requestAnimationFrame(replayTick);}
  document.getElementById("historyReplay").addEventListener("click",replay);
  playPause.addEventListener("click",()=>{if(replaying){cancelAnimationFrame(replayFrame);replaying=false;pausedAt=1;setPlayState(false);replayStatus.textContent="Paused";}else if(pausedAt){pausedAt=0;replaying=true;lastReplayTime=performance.now();setPlayState(true);replayFrame=requestAnimationFrame(replayTick);}else replay();});
  speedControl.addEventListener("change",()=>{replayDuration=baseDuration()/Number(speedControl.value);});
  const speedToggle=document.getElementById("historySpeedToggle"),speedOptions=document.getElementById("historySpeedOptions");
  speedToggle.addEventListener("click",()=>{const expanded=speedToggle.getAttribute("aria-expanded")==="true";speedToggle.setAttribute("aria-expanded",String(!expanded));speedToggle.classList.toggle("expanded",!expanded);});
  speedOptions.querySelectorAll("[data-speed]").forEach(btn=>btn.addEventListener("click",()=>{speedControl.value=btn.dataset.speed;speedToggle.firstChild.textContent=btn.textContent+" ";speedOptions.querySelectorAll("[data-speed]").forEach(b=>{const on=b===btn;b.classList.toggle("selected",on);b.setAttribute("aria-pressed",String(on));});speedControl.dispatchEvent(new Event("change",{bubbles:true}));speedToggle.setAttribute("aria-expanded","false");speedToggle.classList.remove("expanded");}));
  document.addEventListener("pointerdown",e=>{if(!e.target.closest(".history-speed-control")){speedToggle.setAttribute("aria-expanded","false");speedToggle.classList.remove("expanded");}});

  function makePoints(){
    const now=range==="custom"&&customWindow?customWindow.end:Date.now(),span=range==="custom"&&customWindow?Math.max(1/1440,(customWindow.end-customWindow.start)/day):range==="all"?60:Number(range),count=range==="1"?24:range==="7"?140:range==="30"?480:range==="all"?1800:Math.min(1800,Math.max(24,Math.round(span*16)));
    fullPoints=seriesFor(mode,span,count,now);demoPeakIndex=fullPoints.reduce((best,p,i)=>p.v>fullPoints[best].v?i:best,0);return visiblePoints();
  }
  function visiblePoints(){const n=Math.max(3,Math.ceil(fullPoints.length/zoom)),start=Math.round(viewStart*(fullPoints.length-n));return fullPoints.slice(start,start+n);}
  let lastPulseIndex=-1,tipCacheKey="",tipTitle=null,tipRows=[],lastHighlightedSegment=null;const historyDateFormatter=new Intl.DateTimeFormat(undefined,{month:"short",day:"numeric",hour:"numeric",minute:"2-digit"});
  function show(i,hover=false,fromReplay=false){
    active=Math.max(0,Math.min(coords.length-1,i));if(!coords.length)return;
    const p=points[active],c=coords[active],delta=active?p.v-points[active-1].v:0;
    line.setAttribute("x1",c.x);line.setAttribute("x2",c.x);circle.setAttribute("cx",c.x);circle.setAttribute("cy",c.y);if(!fromReplay&&!motionReduced.matches&&active!==lastPulseIndex){lastPulseIndex=active;if(circle.animate){circle.getAnimations().forEach(a=>a.cancel());circle.animate([{opacity:.55},{opacity:1}],{duration:160,easing:"ease-out"});}}
    const movement=active?p.v-points[active-1].v:0;
    circle.setAttribute("fill",colors&&!compare?(movement>0?"var(--history-gain)":movement<0?"var(--history-loss)":"var(--history-line)"):"var(--history-line)");
    marker.setAttribute("visibility","visible");scrub.value=active;const miniIndicator=document.getElementById("historyMiniWindow");if(miniIndicator&&zoom===1)miniIndicator.style.setProperty("--history-cursor",(active/Math.max(1,points.length-1)*100)+"%");const miniHalo=document.getElementById("historyMiniHalo");const fullIndex=Math.max(0,Math.round(viewStart*(fullPoints.length-points.length)))+active;updateMiniCursor(fullIndex);
    if(lastHighlightedSegment)lastHighlightedSegment.setAttribute("stroke-width","3");lastHighlightedSegment=hover?segmentLines[active-1]?.line:null;if(lastHighlightedSegment)lastHighlightedSegment.setAttribute("stroke-width","3.7");
    const stamp=historyDateFormatter.format(new Date(p.t));
    detail.textContent=stamp+" · "+p.v+" MMR"+(active?" · "+(delta>0?"+":"")+delta:"");
    const entries=compare?[{m:mode,points},...comparisonSeries].sort((a,b)=>a.m-b.m):[{m:mode,points}];
    if(hover){
      const key=entries.map(e=>e.m).join("|");
      if(key!==tipCacheKey||!tipTitle||!tipTitle.isConnected){
        tipCacheKey=key;tip.replaceChildren();tipTitle=document.createElement("div");tipTitle.style.opacity=".75";tipTitle.style.marginBottom="5px";tip.appendChild(tipTitle);
        tipRows=entries.map(entry=>{const row=document.createElement("div"),badge=document.createElement("span"),deltaBadge=document.createElement("span");row.style.color=entry.m===mode?"var(--history-line)":compareColors[entry.m];deltaBadge.className="history-change-badge";row.append(badge,deltaBadge);tip.appendChild(row);return {badge,deltaBadge};});
      }
      tipTitle.textContent=stamp;
      entries.forEach((entry,i)=>{const value=entry.points[active].v,movement=active?value-entry.points[active-1].v:0,{badge,deltaBadge}=tipRows[i];badge.textContent=names[entry.m]+" · "+value+" MMR";deltaBadge.hidden=!active;deltaBadge.dataset.direction=changeDirection(movement);deltaBadge.textContent=" "+(movement>0?"▲ ":movement<0?"▼ ":"• ")+signed(movement);});
    }
    for(const item of comparisonMarkers){item.dot.setAttribute("cx",c.x);item.dot.setAttribute("cy",item.y(item.series.points[active].v));}
    if(compare)detail.textContent=stamp+" · "+entries.map(e=>names[e.m]+" "+e.points[active].v).join(" / ");
    tip.hidden=!hover;
    if(hover){const half=Math.min(width/2,tip.offsetWidth/2+4);tip.style.left=Math.max(half,Math.min(width-half,c.x))+"px";tip.style.top=Math.max(tip.offsetHeight+5,c.y-10)+"px";}
  }
  function rangeSnapshot(){
    if(rangeAnimation)return rangeAnimation.snapshot;
    if(!coords.length||width<100||height<100)return null;
    const l=44,r=13,t=13,b=height-29;
    const values=points.map(p=>p.v),minY=coords.reduce((n,p)=>Math.min(n,p.y),Infinity),maxY=coords.reduce((n,p)=>Math.max(n,p.y),-Infinity);
    const scale=values.reduce((a,v,i)=>v>values[a]?i:a,0),low=values.reduce((a,v,i)=>v<values[a]?i:a,0);
    const dy=coords[low].y-coords[scale].y,per=dy>0?(values[scale]-values[low])/dy:1;
    const max=values[scale]+(minY-t)*per,min=values[low]-(b-maxY)*per;
    return {width,height,series:[{m:mode,ys:coords.map(p=>p.y),values},...comparisonSeries.map(row=>({m:row.m,ys:row.points.map(p=>b-(p.v-min)/(max-min||1)*(b-t)),values:row.points.map(p=>p.v)}))],min,max,times:points.map(p=>p.t)};
  }
  function cancelRangeAnimation(){if(!rangeAnimation)return;cancelAnimationFrame(rangeAnimation.frame);if(rangeAnimation.mini&&rangeAnimation.miniTarget)rangeAnimation.mini.setAttribute("d",rangeAnimation.miniTarget);if(rangeAnimation.miniDots)rangeAnimation.miniDots.style.visibility="";rangeAnimation.layer.remove();rangeAnimation.originals.forEach(([el,v])=>{if(v===null)el.removeAttribute("visibility");else el.setAttribute("visibility",v);});rangeAnimation=null;}
  function animateRangeChange(before){
    rlPerf.begin("History range morph",500);
    if(!before||motionReduced.matches||!coords.length)return;
    const after=rangeSnapshot();if(!after)return;
    const l=44,r=13,t=13,b=height-29,w=width-l-r;
    const layer=node("g",{"pointer-events":"none","aria-hidden":"true"}),originals=[...svg.children].filter(el=>el!==layer&&el.tagName.toLowerCase()!=="defs").map(el=>[el,el.getAttribute("visibility")]);
    originals.forEach(([el])=>el.setAttribute("visibility","hidden"));
    const defs=node("defs",{},layer),clip=node("clipPath",{id:"historyRangeMorphClip"},defs);node("rect",{x:l,y:t,width:w,height:b-t},clip);
    const transitionZones=makeRankZones(layer);
    const grids=Array.from({length:5},(_,i)=>{const yy=t+(b-t)*i/4;node("line",{x1:l,x2:width-r,y1:yy,y2:yy,stroke:"var(--border)","stroke-dasharray":"3 5"},layer);return node("text",{x:l-7,y:yy+4,fill:"var(--muted)","font-size":"11","text-anchor":"end"},layer);});
    const area=node("g",{"clip-path":"url(#historyRangeMorphClip)"},layer),fill=node("path",{fill:"url(#historyArea)"},area);
    const paths=after.series.map(row=>node("path",{fill:"none",stroke:row.m===mode?"var(--history-line)":compareColors[row.m],"stroke-width":row.m===mode?(colors&&!compare?"3.5":"2.3"):"1.7","stroke-linejoin":"round","stroke-linecap":"round",...(row.m===mode?{}:{"stroke-dasharray":"5 3"})},area));
    const transitionExtrema=makeMovingExtrema(layer);
    const labels=Array.from({length:5},(_,i)=>node("text",{x:l+w*i/4,y:height-8,fill:"var(--muted)","font-size":"11","text-anchor":i===0?"start":i===4?"end":"middle"},layer));
    const mix=(a,b,p)=>a+(b-a)*p,sample=(arr,f)=>{const k=f*(arr.length-1),i=Math.floor(k);return mix(arr[i],arr[Math.min(arr.length-1,i+1)],k-i);};
    const n=Math.max(24,Math.min(900,Math.floor(w*1.5))),started=performance.now();
    const current={width,height,series:[],min:before.min,max:before.max,times:before.times.slice()};
    const mini=document.getElementById("historyMiniLine"),miniTarget=mini?.getAttribute("d"),miniDots=document.getElementById("historyMiniDots");
    // Minimap uses the full-range values with independently normalized height.
    function miniPath(values){const lo=Math.min(...values),hi=Math.max(...values),span=Math.max(1,hi-lo);return Array.from({length:n},(_,i)=>49-(sample(values,i/(n-1))-lo)/span*42);}
    const oldMini=miniPath(before.series[0].values),newMini=miniPath(after.series[0].values);
    if(miniDots)miniDots.style.visibility="hidden";
    const oldNumber=before.series[0].values.at(-1),newNumber=after.series[0].values.at(-1);
    function tick(now){
      if(!rangeAnimation||rangeAnimation.layer!==layer)return;
      const p=Math.max(0,Math.min(1,(now-started)/460)),e=p*p*(3-2*p);
      current.min=mix(before.min,after.min,e);current.max=mix(before.max,after.max,e);
      current.times=Array.from({length:5},(_,i)=>mix(sample(before.times,i/4),sample(after.times,i/4),e));
      current.series=after.series.map((row,k)=>{const old=before.series.find(x=>x.m===row.m)||before.series[0],ys=[],values=[];let d="";
        for(let i=0;i<n;i++){const f=i/(n-1),yy=mix(sample(old.ys,f)*height/before.height,sample(row.ys,f),e);ys.push(yy);values.push(mix(sample(old.values,f),sample(row.values,f),e));d+=(i?"L":"M")+(l+w*f).toFixed(1)+" "+yy.toFixed(1)+" ";}
        paths[k].setAttribute("d",d);if(k===0)fill.setAttribute("d",d+"L"+(width-r)+" "+b+" L"+l+" "+b+" Z");return {m:row.m,ys,values};});
      paintRankZones(transitionZones,current.min,current.max,l,width-r,t,b);
      const prior=extremaTargets(before.series[0].values,i=>before.series[0].ys[i]*height/before.height,i=>l+w*i/Math.max(1,before.series[0].values.length-1));
      const next=extremaTargets(after.series[0].values,i=>after.series[0].ys[i],i=>l+w*i/Math.max(1,after.series[0].values.length-1));
      paintMovingExtrema(transitionExtrema,prior.map((q,i)=>({x:mix(q.x,next[i].x,e),y:mix(q.y,next[i].y,e),v:mix(q.v,next[i].v,e)})),l,width-r,t,b);
      grids.forEach((el,i)=>el.textContent=Math.round(mix(current.max,current.min,i/4)));
      labels.forEach((el,i)=>el.textContent=new Date(current.times[i]).toLocaleDateString(undefined,{month:"short",day:"numeric"}));
      if(mini)mini.setAttribute("d",oldMini.map((y,i)=>(i?"L":"M")+(width*i/(n-1)).toFixed(1)+" "+mix(y,newMini[i],e).toFixed(1)).join(" "));
      document.getElementById("historyCurrent").textContent=Math.round(mix(oldNumber,newNumber,e));
      if(p<1)rangeAnimation.frame=requestAnimationFrame(tick);
      else{cancelRangeAnimation();if(mini&&miniTarget)mini.setAttribute("d",miniTarget);if(miniDots)miniDots.style.visibility="";document.getElementById("historyCurrent").textContent=after.series[0].values.at(-1);}
    }
    rangeAnimation={layer,originals,snapshot:current,frame:0,mini,miniTarget,miniDots};tick(started);
  }
  function draw(reset=false){if(rangeAnimation)cancelRangeAnimation();
    if(zoomAnim){cancelAnimationFrame(zoomFrame);zoomAnim=null;}
    if(reset)stopReplay();
    width=Math.floor(plot.clientWidth);height=Math.floor(svg.clientHeight);if(width<100||height<100)return;
    if(reset||!fullPoints.length)points=makePoints();else points=visiblePoints();
    const vals=points.map(p=>p.v),first=vals[0],last=vals[vals.length-1],delta=last-first;
    document.getElementById("historyCurrent").textContent=last;
    const d=document.getElementById("historyDelta");d.textContent=(delta>0?"+":"")+delta;d.dataset.direction=delta>0?"up":delta<0?"down":"flat";
    document.getElementById("historyPeak").textContent=Math.max(...vals);
    segmentLines=[];svg.replaceChildren();svg.setAttribute("viewBox","0 0 "+width+" "+height);
    const l=44,r=13,t=13,b=height-29;
    const span=range==="custom"&&customWindow?Math.max(1/1440,(customWindow.end-customWindow.start)/day):range==="all"?60:Number(range),count=range==="1"?24:range==="7"?140:range==="30"?480:range==="all"?1800:Math.min(1800,Math.max(24,Math.round(span*16))),now=points.at(-1).t;
    const others=compare?[10,11,13].filter(m=>m!==mode).map(m=>{const all=seriesFor(m,span,count,fullPoints.at(-1).t),start=Math.round(viewStart*(all.length-points.length));return {m,points:all.slice(start,start+points.length)};}):[];
    comparisonSeries=others;comparisonMarkers=[];
    const allVals=vals.concat(others.flatMap(s=>s.points.map(p=>p.v)));
    const lifetime=demoPeakValue(),gap=Math.max(0,lifetime-last);
    document.getElementById("historyLifetimeValue").textContent=lifetime.toLocaleString()+" MMR · demo";
    document.getElementById("historyLifetimeGap").textContent=gap?("↑ "+gap.toLocaleString()+" MMR to peak"):"At all-time peak!";
    const low=peakFull?0:Math.min(...allVals)-15,high=Math.max(...allVals,peakFull?lifetime:-Infinity)+15;
    const rawStep=(high-low)/4, magnitude=10**Math.floor(Math.log10(rawStep));
    const step=([1,2,2.5,5,10].find(n=>n*magnitude>=rawStep)||10)*magnitude;
    const min=Math.floor(low/step)*step,max=Math.ceil(high/step)*step;
    extraStats();
    // Recovery from the latest significant local drawdown, using only visible preview points.
    const peakSoFar=vals.reduce((acc,v,i)=>{acc.push(i?Math.max(acc[i-1],v):v);return acc;},[]);
    let trough=-1,drawdown=0;
    for(let i=1;i<vals.length;i++){const drop=peakSoFar[i]-vals[i];if(drop>=60&&drop>=drawdown){drawdown=drop;trough=i;}}
    const recovery=document.getElementById("historyRecovery");
    if(trough<0){recovery.textContent="Recovery: no major drop in this period · demo";}
    else{let priorPeak=vals[0];for(let i=0;i<=trough;i++)priorPeak=Math.max(priorPeak,vals[i]);
      const recovered=Math.max(0,Math.min(priorPeak-vals[trough],last-vals[trough])),total=priorPeak-vals[trough];
      recovery.textContent="↗ Recovery: +"+recovered+" / "+total+" MMR ("+Math.round(100*recovered/total)+"%) · demo";
    }
    const legend=document.getElementById("historyLegend");legend.hidden=!compare;legend.replaceChildren();
    if(compare)[mode,...others.map(s=>s.m)].forEach(m=>{const el=document.createElement("span");el.textContent="● "+names[m];el.style.color=m===mode?"var(--history-line)":compareColors[m];legend.appendChild(el);});
    const x=i=>l+(width-l-r)*i/(points.length-1),y=v=>b-(v-min)/(max-min)*(b-t);
    const defs=node("defs",{}),gradient=node("linearGradient",{id:"historyArea",x1:"0",x2:"0",y1:"0",y2:"1"},defs);
    node("stop",{offset:"0%","stop-color":"var(--history-line)","stop-opacity":".22"},gradient);
    node("stop",{offset:"100%","stop-color":"var(--history-line)","stop-opacity":"0"},gradient);
    const rankZones=makeRankZones(svg);paintRankZones(rankZones,min,max,l,width-r,t,b);
    for(let v=min;v<=max+step/1000;v+=step){const yy=y(v);node("line",{x1:l,x2:width-r,y1:yy,y2:yy,stroke:"var(--border)","stroke-dasharray":"3 5"});label(l-7,yy+4,Math.round(v),"end");}
    const annotationObstacles=[];
    if(ranks)annotationObstacles.push({x:width-r-37,y:t,w:37,h:b-t});

    if(ranks){
      const guides=new Map();
      for(const m of (compare?[10,11,13]:[mode]))for(const [v,name] of demoRanks[m])if(v>min&&v<max){
        const key=v+"|"+name; if(!guides.has(key))guides.set(key,{v,name,modes:[]});guides.get(key).modes.push(m);
      }
      let previous=-Infinity;
      for(const guide of [...guides.values()].sort((a,b)=>b.v-a.v)){
        const yy=y(guide.v),color=guide.modes.includes(mode)?"var(--history-line)":compareColors[guide.modes[0]];
        node("line",{"class":"history-rank-guide",x1:l,x2:width-r,y1:yy,y2:yy,stroke:color,"stroke-opacity":".48","stroke-dasharray":"7 5"});
        const ly=Math.max(t+9,yy-5,previous+12);previous=ly;
        if(ly<b-2){const txt=label(l+5,ly,guide.name+(compare?" · "+guide.modes.map(m=>names[m]).join("/"):"")+" · demo"); /* label is created directly */ svg.lastElementChild.setAttribute("fill",color);annotationObstacles.push({x:l+3,y:ly-11,w:Math.min(width-l-r,Math.max(75,(txt.textContent||"").length*6.2)),h:14});}
      }
    }
    if(range==="all"&&zoom===1){const k=Math.floor(points.length/3),xx=x(k);node("line",{x1:xx,x2:xx,y1:t,y2:b,stroke:"var(--muted)","stroke-dasharray":"4 5"});label(xx+4,t+12,"Season reset · demo");}
    coords=points.map((p,i)=>({x:x(i),y:y(p.v)}));
    const renderIndices=historyRenderIndices(coords,0,coords.length-1,Math.max(80,Math.floor((width-l-r)*2)),p=>p.y);replayVertices=renderIndices.map(i=>coords[i]);const path=renderIndices.map((idx,i)=>(i?"L":"M")+coords[idx].x+" "+coords[idx].y).join(" ");
    node("path",{"data-history-animated":"",d:path+" L"+x(points.length-1)+" "+b+" L"+l+" "+b+" Z",fill:"url(#historyArea)"});
    if(colors&&!compare&&!zoomAnim&&renderIndices.length===coords.length&&coords.length<=350){
      for(let i=1;i<coords.length;i++){
        const a=coords[i-1],c=coords[i],delta=vals[i]-vals[i-1];
        const main="var(--history-line)";
        const lineSeg=node("line",{"data-history-animated":"",x1:a.x,y1:a.y,x2:c.x,y2:c.y,stroke:main,"stroke-width":"3.5","stroke-linecap":"round","class":"history-mmr-segment"});
        segmentLines.push({index:i,line:lineSeg});
      }
    }else node("path",{"data-history-animated":"",d:path,fill:"none",stroke:"var(--history-line)","stroke-width":colors&&!compare?"3.5":"2.3","stroke-linejoin":"round","stroke-linecap":"round"});
        for(const s of others)node("path",{"data-history-animated":"",d:historyRenderIndices(s.points,0,s.points.length-1,Math.max(80,Math.floor((width-l-r)*2)),p=>p.v).map((idx,i)=>(i?"L":"M")+x(idx)+" "+y(s.points[idx].v)).join(" "),fill:"none",stroke:compareColors[s.m],"stroke-width":"1.7","stroke-dasharray":"5 3","stroke-linejoin":"round"});
    const peakIndex=vals.indexOf(Math.max(...vals)),peak=coords[peakIndex],lowIndex=vals.indexOf(Math.min(...vals)),lowCoord=coords[lowIndex];
    // Compact, distinct extrema: diamond for peak, inverted triangle for trough.
    // Labels float above/below the graph line and avoid overlapping each other.
    const markerSize=4.8;
    node("path",{d:`M ${peak.x} ${peak.y-markerSize} L ${peak.x+markerSize} ${peak.y} L ${peak.x} ${peak.y+markerSize} L ${peak.x-markerSize} ${peak.y} Z`,fill:"var(--history-line)",stroke:"var(--bg)","stroke-width":"1.5","class":"history-extreme-glyph","data-history-animated":""});
    node("path",{d:`M ${lowCoord.x-markerSize} ${lowCoord.y-markerSize/2} L ${lowCoord.x+markerSize} ${lowCoord.y-markerSize/2} L ${lowCoord.x} ${lowCoord.y+markerSize} Z`,fill:"var(--panel)",stroke:"var(--history-line)","stroke-width":"1.8","class":"history-extreme-glyph","data-history-animated":""});
    function extremeTag(point,value,kind,above){
      const caption=kind+" · "+value,w=Math.max(61,caption.length*5.8+14),h=18;
      const box=annotationPosition(point.x,point.y,w,h,above,l,width-r,t,b,annotationObstacles);
      if(!box)return;
      const g=node("g",{"class":"history-extreme-tag","pointer-events":"none"});
      if(Math.abs(box.x+w/2-point.x)>12||Math.abs(box.y+h/2-point.y)>29)node("line",{x1:point.x,y1:point.y,x2:Math.max(box.x,Math.min(box.x+w,point.x)),y2:Math.max(box.y,Math.min(box.y+h,point.y)),stroke:"var(--history-line)","stroke-opacity":".4"},g);
      node("rect",{x:box.x,y:box.y,width:w,height:h,rx:6,fill:"var(--panel)",stroke:"var(--history-line)","stroke-opacity":".32","stroke-width":".8"},g);
      node("text",{x:box.x+w/2,y:box.y+12,"text-anchor":"middle",fill:"var(--history-line)","font-size":"10","font-weight":"650"},g).textContent=caption;
    }
    const demoIndex=demoPeakIndex-Math.round(viewStart*(fullPoints.length-points.length));
    if(demoIndex!==peakIndex)extremeTag(peak,vals[peakIndex],"HIGH",true);
    paintPeakGuide(makePeakGuide(svg),coords[demoIndex],l,width-r,t,b);
    extremeTag(lowCoord,vals[lowIndex],"LOW",false);
    const marks=Math.max(3,Math.min(7,Math.floor(width/95)));
    for(let i=0;i<marks;i++){const k=Math.round(i*(points.length-1)/(marks-1)),date=new Date(points[k].t);label(x(k),height-8,(range==="1"||(range==="custom"&&span<=2))?date.toLocaleTimeString(undefined,{hour:"numeric",minute:"2-digit"}):date.toLocaleDateString(undefined,{month:"short",day:"numeric",year:span>365?"2-digit":undefined}),i===0?"start":i===marks-1?"end":"middle");}
    marker=node("g",{visibility:"hidden","class":"history-marker"});line=node("line",{y1:t,y2:b,stroke:"var(--history-line)","stroke-opacity":".5","stroke-dasharray":"3 4"},marker);circle=node("circle",{r:"4.5",fill:"var(--history-line)",stroke:"var(--bg)","stroke-width":"2"},marker);
    for(const series of others)comparisonMarkers.push({series,y,replayVertices:historyRenderIndices(series.points,0,series.points.length-1,Math.max(80,Math.floor((width-l-r)*2)),p=>p.v).map(i=>({x:x(i),y:y(series.points[i].v)})),dot:node("circle",{r:"4.5",fill:compareColors[series.m],stroke:"var(--bg)","stroke-width":"2"},marker)});
    scrub.max=points.length-1;show(reset?points.length-1:active);
    const mini=document.getElementById("historyMiniSvg");const miniCacheKey=mode+"|"+range+"|"+width+"|"+fullPoints.length+"|"+(fullPoints[0]?.t||0);if(mini.dataset.cacheKey!==miniCacheKey){mini.replaceChildren();mini.dataset.cacheKey=miniCacheKey;mini.setAttribute("viewBox","0 0 "+width+" 55");const overviewVals=fullPoints.map(p=>p.v),minV=Math.min(...overviewVals),maxV=Math.max(...overviewVals),spread=Math.max(1,maxV-minV);miniScale=[minV,spread];const miniPath=overviewVals.map((v,i)=>(i?"L":"M")+(i/(overviewVals.length-1)*width).toFixed(1)+" "+(49-(v-minV)/spread*42).toFixed(1)).join(" ");const miniLine=document.createElementNS(ns,"path");miniLine.setAttribute("id","historyMiniLine");miniLine.setAttribute("d",miniPath);miniLine.setAttribute("fill","none");miniLine.setAttribute("stroke","var(--history-line)");miniLine.setAttribute("stroke-width","2");mini.appendChild(miniLine);const dots=document.createElementNS(ns,"g");dots.setAttribute("id","historyMiniDots");const showMiniDots=width/Math.max(1,overviewVals.length-1)>=14;dots.style.display=showMiniDots?"":"none";if(showMiniDots)overviewVals.forEach((v,i)=>{const dot=document.createElementNS(ns,"circle");dot.setAttribute("cx",(i/(overviewVals.length-1)*width).toFixed(1));dot.setAttribute("cy",(49-(v-minV)/spread*42).toFixed(1));dot.setAttribute("r",width<420?"2.3":"2.8");dot.setAttribute("fill","var(--history-line)");dot.setAttribute("opacity",".7");dot.setAttribute("data-mini-point",i);dots.appendChild(dot);});mini.appendChild(dots);const halo=document.createElementNS(ns,"circle");halo.setAttribute("id","historyMiniHalo");halo.setAttribute("r","6");halo.setAttribute("fill","var(--history-line)");halo.setAttribute("stroke","var(--bg)");halo.setAttribute("stroke-width","2");halo.setAttribute("pointer-events","none");mini.appendChild(halo);}const miniLine=mini.querySelector("#historyMiniLine");updateMiniCursor(Math.round(viewStart*(fullPoints.length-points.length))+active);
    let progressEl=document.getElementById("historyMiniProgress");if(!progressEl){progressEl=document.createElement("div");progressEl.id="historyMiniProgress";document.getElementById("historyMinimap").appendChild(progressEl);}progressEl.style.width=replaying?"0%":"100%";miniLine.style.clipPath="inset(0 0 0 0)";
    const windowEl=document.getElementById("historyMiniWindow");windowEl.style.left=(viewStart*(100-100/zoom))+"%";windowEl.style.width=(100/zoom)+"%";windowEl.classList.toggle("history-mini-zoomed",zoom>1);windowEl.style.pointerEvents=zoom>1?"auto":"none";
    refreshSelection();const milestones=document.getElementById("historyMilestones");milestones.replaceChildren();const thresholds=demoRanks[mode];for(const [threshold,name] of thresholds){const i=vals.findIndex((v,k)=>k>0&&v>=threshold&&vals[k-1]<threshold);if(i>=0){const badge=document.createElement("span");badge.textContent="🏆 "+name+" · "+new Date(points[i].t).toLocaleDateString()+" · demo";milestones.appendChild(badge);}}

  }

  const minimap=document.getElementById("historyMinimap");document.getElementById("historyLatest").addEventListener("click",()=>{if(!fullPoints.length)return;setZoom(zoom,undefined,zoom<=1?0:1);});let pendingMiniTarget=null,miniDragging=false,dragOffset=0,miniResize=null,dragVelocity=0,lastDragFraction=0,lastDragTime=0,momentumFrame=0;
  const zoomIn=document.getElementById("historyZoomIn"),zoomOut=document.getElementById("historyZoomOut"),zoomReset=document.getElementById("historyZoomReset");
  function updateNavigator(){document.getElementById("historyZoomLevel").textContent=zoom.toFixed(zoom%1?1:0)+"×";zoomOut.disabled=zoom<=1;zoomIn.disabled=zoom>=64;zoomReset.disabled=zoom<=1;if(points.length){const fmt=p=>new Date(p.t).toLocaleDateString(undefined,{month:"short",day:"numeric",year:"numeric"});document.getElementById("historyNavDates").textContent=fmt(points[0])+" – "+fmt(points.at(-1))+" · "+points.length+" matches";const ruler=document.getElementById("historyMiniRuler");if(ruler&&fullPoints.length){ruler.firstElementChild.textContent=fmt(fullPoints[0]);ruler.children[1].textContent=fmt(fullPoints[Math.floor(fullPoints.length/2)]);ruler.lastElementChild.textContent=fmt(fullPoints.at(-1));}}}
  zoomIn.addEventListener("click",()=>setZoom((zoomAnim?.targetZoom??zoom)*2));zoomOut.addEventListener("click",()=>setZoom((zoomAnim?.targetZoom??zoom)/2));zoomReset.addEventListener("click",()=>setZoom(1));
  function seekMini(e){if(!fullPoints.length)return;const rect=minimap.getBoundingClientRect(),fraction=Math.max(0,Math.min(1,(e.clientX-rect.left)/rect.width));if(replaying||pausedAt)stopReplay();if(zoom>1){if(miniResize){const left=viewStart*(1-1/zoom),right=left+1/zoom,minWidth=1/64;const newLeft=miniResize==="left"?Math.min(right-minWidth,Math.max(0,fraction)):left,newRight=miniResize==="right"?Math.max(left+minWidth,Math.min(1,fraction)):right;const nextZoom=Math.min(64,1/(newRight-newLeft));pendingMiniTarget=[nextZoom,nextZoom<=1?0:newLeft/(1-1/nextZoom)];cancelAnimationFrame(dragFrame);dragFrame=requestAnimationFrame(()=>{const target=pendingMiniTarget;pendingMiniTarget=null;if(target)setZoom(target[0],undefined,target[1]);});}else{const next=Math.max(0,Math.min(1,(fraction-dragOffset)/(1-1/zoom)));const now=performance.now(),dt=now-lastDragTime;if(dt>0&&dt<120)dragVelocity=(next-lastDragFraction)/dt;lastDragFraction=next;lastDragTime=now;pendingMiniTarget=[zoom,next];cancelAnimationFrame(dragFrame);dragFrame=requestAnimationFrame(()=>{const target=pendingMiniTarget;pendingMiniTarget=null;if(target)setZoom(target[0],undefined,target[1]);});}}else{show(Math.round(fraction*(points.length-1)),true);displayMMR(points[active].v);}}
  minimap.addEventListener("pointerdown",e=>{minimap.classList.add("is-dragging");cancelAnimationFrame(zoomFrame);cancelAnimationFrame(momentumFrame);dragVelocity=0;const rect=minimap.getBoundingClientRect(),fraction=Math.max(0,Math.min(1,(e.clientX-rect.left)/rect.width)),left=viewStart*(1-1/zoom);const edgeTolerance=Math.min(.025,10/rect.width);miniResize=zoom>1&&Math.abs(fraction-left)<edgeTolerance?"left":zoom>1&&Math.abs(fraction-left-1/zoom)<edgeTolerance?"right":null;dragOffset=zoom>1&&fraction>=left&&fraction<=left+1/zoom?fraction-left:1/(2*zoom);lastDragFraction=viewStart;lastDragTime=performance.now();miniDragging=true;minimap.setPointerCapture(e.pointerId);seekMini(e);});
  minimap.addEventListener("pointermove",e=>{if(miniDragging)seekMini(e);});
  for(const ev of ["pointerup","pointercancel","lostpointercapture"])minimap.addEventListener(ev,()=>{if(!miniDragging)return;cancelAnimationFrame(dragFrame);if(pendingMiniTarget){const target=pendingMiniTarget;pendingMiniTarget=null;setZoom(target[0],undefined,target[1]);}miniDragging=false;minimap.classList.remove("is-dragging");miniResize=null;if(zoomAnim){const dest=zoomAnim;setZoom(dest.targetZoom,undefined,dest.targetStart);}});
  minimap.addEventListener("dblclick",()=>setZoom(zoom*2));
  minimap.addEventListener("wheel",e=>{if(!e.ctrlKey&&!e.metaKey)return;e.preventDefault();const rect=minimap.getBoundingClientRect();setZoom(zoom*(e.deltaY<0?2:.5),Math.max(0,Math.min(1,(e.clientX-rect.left)/rect.width)));},{passive:false});
  root.querySelectorAll("[data-history-mode],[data-history-range]").forEach(btn=>btn.addEventListener("click",()=>{
    const key=btn.hasAttribute("data-history-mode")?"mode":"range";const before=rangeSnapshot();clearSelection();
    if(key==="mode")mode=Number(btn.dataset.historyMode);else {range=btn.dataset.historyRange;customButton.setAttribute("aria-pressed","false");}
    root.querySelectorAll("[data-history-"+key+"]").forEach(b=>b.setAttribute("aria-pressed",String(b===btn)));
    zoom=1;viewStart=0;document.getElementById("historyResetZoom").hidden=true;draw(true);updateNavigator();animateRangeChange(before);
  }));
  for(const [id,change] of [["historyColors",()=>colors=!colors],["historyRanks",()=>ranks=!ranks],["historyCompare",()=>compare=!compare]]){const btn=document.getElementById(id);btn.addEventListener("click",()=>{btn.setAttribute("aria-pressed",String(change()));draw();});}
  const peakScale=document.getElementById("historyPeakScale");
  peakScale.addEventListener("click",()=>{peakFull=!peakFull;peakScale.setAttribute("aria-pressed",String(peakFull));peakScale.textContent=peakFull?"Peak: Full scale":"Peak: Smart";const before=rangeSnapshot();draw();animateRangeChange(before);});
  const resetZoom=document.getElementById("historyResetZoom");
  let zoomFrame=0,dragFrame=0,zoomTransition=null,zoomAnim=null;
  // Keep the live chart DOM intact during zoom; animate a clipped, persistent preview.
  draw=rlPerf.wrap("History full draw",draw);
  function renderViewport(){draw();updateNavigator();}
  function zoomBounds(z,start){
    const n=Math.min(fullPoints.length,Math.max(3,Math.ceil(fullPoints.length/z)));
    const first=start*(fullPoints.length-n);
    return [first,first+n-1];
  }
  function setZoom(z,focus,panTarget,gesture=false){rlPerf.begin(gesture?"History gesture":"History zoom / pan",gesture?100:480);if(rangeAnimation){cancelRangeAnimation();renderViewport();}
    if(fullPoints.length<3||width<100||height<100)return;
    const targetZoom=Math.max(1,Math.min(64,z));
    const center=focus===undefined?viewStart*(1-1/zoom)+1/(2*zoom):focus;
    const targetStart=targetZoom===1?0:Math.max(0,Math.min(1,panTarget===undefined?(center-1/(2*targetZoom))/(1-1/targetZoom):panTarget));
    if(Math.abs(targetZoom-zoom)<.001&&Math.abs(targetStart-viewStart)<.00001&&!zoomAnim)return;
    if(replaying||pausedAt)stopReplay();
    cancelAnimationFrame(zoomFrame);cancelAnimationFrame(dragFrame);cancelAnimationFrame(momentumFrame);
    const previous=zoomAnim;
    const from=previous&&previous.layer.isConnected?previous.bounds:zoomBounds(zoom,viewStart);
    const oldScale=previous&&previous.layer.isConnected?previous.scale:null;
    if(previous&&!previous.layer.isConnected)zoomAnim=null;
    if(motionReduced.matches){zoom=targetZoom;viewStart=targetStart;resetZoom.hidden=zoom===1;renderViewport();return;}
    const directDrag=(miniDragging&&panTarget!==undefined)||gesture;
    const to=zoomBounds(targetZoom,targetStart),fromZoom=zoom,fromStart=viewStart;if(!directDrag){to[0]=Math.round(to[0]);to[1]=Math.round(to[1]);}
    const l=44,r=13,t=13,b=height-29,w=width-l-r;
    const span=range==="custom"&&customWindow?Math.max(1/1440,(customWindow.end-customWindow.start)/day):range==="all"?60:Number(range);
    const series=[{m:mode,data:fullPoints}];
    if(compare)for(const m of [10,11,13])if(m!==mode)series.push({m,data:seriesFor(m,span,fullPoints.length,fullPoints.at(-1).t)});
    function scaleFor(bounds){
      let lo=Infinity,hi=-Infinity;
      for(const row of series)for(let i=Math.floor(bounds[0]);i<=Math.ceil(bounds[1]);i++){const v=row.data[i]?.v;if(Number.isFinite(v)){lo=Math.min(lo,v);hi=Math.max(hi,v);}}
      lo=peakFull?0:lo-15;hi=Math.max(hi,peakFull?demoPeakValue():-Infinity)+15;
      const raw=(hi-lo)/4,mag=10**Math.floor(Math.log10(raw)),step=([1,2,2.5,5,10].find(n=>n*mag>=raw)||10)*mag;
      return [Math.floor(lo/step)*step,Math.ceil(hi/step)*step];
    }
    const fromScale=oldScale||scaleFor(from),naturalScale=scaleFor(to);
    let toScale=naturalScale;
    if(directDrag&&!gesture){
      // A horizontal gesture must not repeatedly resize the vertical camera.
      // Use the same scale until visible values approach its edges.
      let actualLow=Infinity,actualHigh=-Infinity;
      for(const row of series)for(let i=Math.max(0,Math.floor(to[0]));i<=Math.min(row.data.length-1,Math.ceil(to[1]));i++){
        actualLow=Math.min(actualLow,row.data[i].v);actualHigh=Math.max(actualHigh,row.data[i].v);
      }
      if(peakFull){actualLow=0;actualHigh=Math.max(actualHigh,demoPeakValue());}
      const spanY=Math.max(fromScale[1]-fromScale[0],actualHigh-actualLow+30,100);
      const lowLimit=actualHigh+15-spanY,highLimit=actualLow-15;
      const bottom=Math.max(lowLimit,Math.min(highLimit,fromScale[0]));
      toScale=[bottom,bottom+spanY];
    }
    const reusable=previous&&previous.layer.isConnected&&previous.key===`${mode}|${range}|${width}|${height}|${compare}|${colors}`;if(previous&&!reusable&&previous.layer.isConnected){previous.layer.remove();previous.originals.forEach(([el,v])=>v===null?el.removeAttribute("visibility"):el.setAttribute("visibility",v));}const layer=reusable?previous.layer:node("g",{"pointer-events":"none","aria-hidden":"true"});
    let gridRows,fill,strokes,dates,originalVisibility,zoomZones,zoomExtrema,zoomPeak;if(reusable){({gridRows,fill,strokes,dates,originals:originalVisibility,zoomZones,zoomExtrema,zoomPeak}=previous);}else{const defs=node("defs",{},layer),clip=node("clipPath",{id:"historyZoomViewportClip"},defs);
    node("rect",{x:l,y:t,width:w,height:b-t},clip);
    zoomZones=makeRankZones(layer);
    const grid=node("g",{},layer);gridRows=Array.from({length:5},()=>({line:node("line",{x1:l,x2:width-r,stroke:"var(--border)","stroke-dasharray":"3 5"},grid),text:node("text",{x:l-7,fill:"var(--muted)","font-size":"11","text-anchor":"end"},grid)}));
    const graph=node("g",{"clip-path":"url(#historyZoomViewportClip)"},layer);
    fill=node("path",{fill:"url(#historyArea)"},graph);
    strokes=series.map(row=>node("path",{fill:"none",stroke:row.m===mode?"var(--history-line)":compareColors[row.m],"stroke-width":row.m===mode?(colors&&!compare?"3.5":"2.3"):"1.7","stroke-linejoin":"round","stroke-linecap":"round",...(row.m===mode?{}:{"stroke-dasharray":"5 3"})},graph));
    zoomExtrema=makeMovingExtrema(layer);zoomPeak=makePeakGuide(layer);
    dates=Array.from({length:Math.max(3,Math.min(7,Math.floor(width/95)))},(_,i)=>node("text",{x:l+w*i/(Math.max(3,Math.min(7,Math.floor(width/95)))-1),y:height-8,fill:"var(--muted)","font-size":"11","text-anchor":i===0?"start":i===Math.max(3,Math.min(7,Math.floor(width/95)))-1?"end":"middle"},layer));
    const originals=[...svg.children].filter(el=>el!==layer&&el.tagName.toLowerCase()!=="defs");
    originalVisibility=originals.map(el=>[el,el.getAttribute("visibility")]);originals.forEach(el=>el.setAttribute("visibility","hidden"));}
    const miniWindow=document.getElementById("historyMiniWindow");
    const formatDate=new Intl.DateTimeFormat(undefined,range==="1"||(range==="custom"&&span<=2)?{hour:"numeric",minute:"2-digit"}:{month:"short",day:"numeric",year:span>365?"2-digit":undefined});
    const mix=(a,b,p)=>a+(b-a)*p;
    function paint(p){
      const paintStart=performance.now();
      const left=mix(from[0],to[0],p),right=mix(from[1],to[1],p),lo=mix(fromScale[0],toScale[0],p),hi=mix(fromScale[1],toScale[1],p);
      zoomAnim.bounds=[left,right];zoomAnim.scale=[lo,hi];
      const x=i=>l+w*(i-left)/Math.max(.001,right-left),y=v=>b-(v-lo)/(hi-lo)*(b-t);
      for(let k=0;k<series.length;k++){
        const data=series[k].data,first=Math.max(0,Math.floor(left)),last=Math.min(data.length-1,Math.ceil(right));
        let d="";
        const indices=historyRenderIndices(data,first,last,historyRenderBudget(w),p=>p.v);for(const i of indices)d+=(i===first?"M":"L")+x(i).toFixed(2)+" "+y(data[i].v).toFixed(2)+" ";
        strokes[k].setAttribute("d",d);
        if(k===0)fill.setAttribute("d",d+"L"+x(last)+" "+b+" L"+x(first)+" "+b+" Z");
      }
      paintRankZones(zoomZones,lo,hi,l,width-r,t,b);paintPeakGuide(zoomPeak,demoPeakIndex>=left&&demoPeakIndex<=right?{x:x(demoPeakIndex),y:y(demoPeakValue())}:null,l,width-r,t,b);
      const values=series[0].data,first=Math.max(0,Math.ceil(left)),last=Math.min(values.length-1,Math.floor(right));
      if(last>=first){let top=first,bottom=first;for(let i=first+1;i<=last;i++){if(values[i].v>values[top].v)top=i;if(values[i].v<values[bottom].v)bottom=i;}paintMovingExtrema(zoomExtrema,[top,bottom].map(i=>({x:x(i),y:y(values[i].v),v:values[i].v})),l,width-r,t,b,p===1&&!directDrag?1:directDrag?.40:.60);}
      gridRows.forEach((row,i)=>{const yy=t+(b-t)*i/4;row.line.setAttribute("y1",yy);row.line.setAttribute("y2",yy);row.text.setAttribute("y",yy+4);row.text.textContent=Math.round(mix(hi,lo,i/4));});
      dates.forEach((el,i)=>{const idx=Math.round(mix(left,right,i/(dates.length-1)));el.textContent=formatDate.format(new Date(fullPoints[idx].t));});
      if(miniWindow){miniWindow.style.left=(viewStart*(100-100/zoom))+"%";miniWindow.style.width=(100/zoom)+"%";}
      const cost=performance.now()-paintStart;rlPerf.cost("History zoom / pan",cost);historyLastPaint=cost;if(cost>7){historySlowFrames++;historyFastFrames=0;}else if(cost<3){historyFastFrames++;historySlowFrames=0;}else{historySlowFrames=0;historyFastFrames=0;}if(historySlowFrames>=4){historyQuality=Math.max(.35,historyQuality*.8);historySlowFrames=0;}if(historyFastFrames>=45){historyQuality=Math.min(1,historyQuality+.1);historyFastFrames=0;}
    }
    const started=performance.now();
    zoomAnim={layer,bounds:from,scale:fromScale,originals:originalVisibility,gridRows,fill,strokes,dates,zoomZones,zoomExtrema,zoomPeak,key:`${mode}|${range}|${width}|${height}|${compare}|${colors}`,targetZoom,targetStart};
    if(directDrag){zoom=targetZoom;viewStart=targetStart;paint(1);resetZoom.hidden=zoom===1;return;}
    paint(0);
    function tick(now){
      if(!zoomAnim||zoomAnim.layer!==layer)return;
      if(!layer.isConnected){zoomAnim=null;return;}
      const p=Math.min(1,Math.max(0,(now-started)/(panTarget===undefined?440:miniDragging?110:300))),e=panTarget!==undefined&&miniDragging?1-Math.pow(1-p,2):p*p*(3-2*p);
      zoom=fromZoom*Math.pow(targetZoom/fromZoom,e);viewStart=mix(fromStart,targetStart,e);
      if(p<1){paint(e);zoomFrame=requestAnimationFrame(tick);}
      else{zoom=targetZoom;viewStart=targetStart;paint(1);zoomAnim=null;resetZoom.hidden=zoom===1;renderViewport();}
    }
    zoomFrame=requestAnimationFrame(tick);
  }
  resetZoom.addEventListener("click",()=>setZoom(1));
  svg.addEventListener("wheel",e=>{if(!e.ctrlKey&&!e.metaKey)return;e.preventDefault();setZoom(zoom*(e.deltaY<0?1.25:.8));},{passive:false});
  let pinch=0,pinchZoom=1,pinchCenter=.5,pinchFrame=0,pendingPinch=null;
  svg.addEventListener("touchstart",e=>{
    if(e.touches.length!==2)return;
    pinch=Math.hypot(e.touches[0].clientX-e.touches[1].clientX,e.touches[0].clientY-e.touches[1].clientY);
    pinchZoom=zoom;pinchCenter=viewStart*(1-1/zoom)+1/(2*zoom);
    tip.hidden=true;
  },{passive:true});
  function applyPinch(){pinchFrame=0;if(pendingPinch!==null){const z=pendingPinch;pendingPinch=null;setZoom(z,pinchCenter,undefined,true);}}
  svg.addEventListener("touchmove",e=>{
    if(e.touches.length!==2||!pinch)return;
    if(e.cancelable)e.preventDefault();
    const dist=Math.hypot(e.touches[0].clientX-e.touches[1].clientX,e.touches[0].clientY-e.touches[1].clientY);
    pendingPinch=Math.max(1,Math.min(64,pinchZoom*dist/pinch));
    if(!pinchFrame)pinchFrame=requestAnimationFrame(applyPinch);
  },{passive:false});
  function finishPinch(e){
    if(!pinch||e.touches.length>=2)return;
    cancelAnimationFrame(pinchFrame);applyPinch();pinch=0;
    if(zoomAnim){const dest=zoomAnim;setZoom(dest.targetZoom,undefined,dest.targetStart);}
  }
  svg.addEventListener("touchend",finishPinch);
  svg.addEventListener("touchcancel",finishPinch);
  svg.setAttribute("tabindex","0");svg.setAttribute("role","application");svg.setAttribute("aria-label","MMR history chart. Arrow keys select matches, plus and minus zoom.");
  svg.addEventListener("keydown",e=>{if(["ArrowLeft","ArrowRight","+","=","-","_"].includes(e.key)){e.preventDefault();if(e.key==="ArrowLeft"||e.key==="ArrowRight"){show(Math.max(0,Math.min(points.length-1,active+(e.key==="ArrowRight"?1:-1))),true);displayMMR(points[active].v);}else setZoom(zoom*(e.key==="+"||e.key==="="?2:.5));}});
  svg.addEventListener("dblclick",()=>setZoom(zoom*2));
  function nearestHistoryIndex(x){const first=coords[0].x,last=coords.at(-1).x;return Math.max(0,Math.min(coords.length-1,Math.round((x-first)/Math.max(1,last-first)*(coords.length-1))));}
  svg.addEventListener("pointermove",e=>{if(!coords.length||zoomAnim||rangeAnimation||selectionEnabled)return;const x=e.clientX-svg.getBoundingClientRect().left;const best=nearestHistoryIndex(x);show(best,true);displayMMR(points[best].v);});
  svg.addEventListener("pointerdown",e=>{if(!coords.length||zoomAnim||rangeAnimation||selectionEnabled)return;const x=e.clientX-svg.getBoundingClientRect().left;const best=nearestHistoryIndex(x);show(best,true);});
  svg.addEventListener("pointerleave",e=>{if(e.pointerType!=="touch")tip.hidden=true;});
  svg.addEventListener("touchstart",e=>{if(e.touches.length!==1||!coords.length||zoomAnim||rangeAnimation||selectionEnabled)return;const x=e.touches[0].clientX-svg.getBoundingClientRect().left;const best=nearestHistoryIndex(x);show(best,true);},{passive:true});
  svg.addEventListener("touchmove",e=>{if(e.touches.length!==1||!coords.length||zoomAnim||rangeAnimation||selectionEnabled)return;const x=e.touches[0].clientX-svg.getBoundingClientRect().left;const best=nearestHistoryIndex(x);show(best,true);},{passive:true});
  scrub.addEventListener("input",()=>{show(Number(scrub.value),true);displayMMR(points[active].v);});
  scrub.addEventListener("blur",()=>{tip.hidden=true;});
  if("ResizeObserver" in window)new ResizeObserver(()=>{if(Math.floor(plot.clientWidth)!==width||Math.floor(svg.clientHeight)!==height)draw();}).observe(plot);else window.addEventListener("resize",()=>draw());
  draw(true);updateNavigator();
}
