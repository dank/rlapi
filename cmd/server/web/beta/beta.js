(() => {
  "use strict";
  const $ = id => document.getElementById(id);
  const wall = document.querySelector(".wall");
  const art = new Image();
  art.onload = () => {
    wall.style.backgroundImage = `linear-gradient(180deg,#0b080b05 0%,#0b080b35 40%,#0b080b 100%),url("${art.src}")`;
  };
  art.src = wall.dataset.art;
  const login = $("beta-login");
  if (login) {
    login.addEventListener("submit", async event => {
      event.preventDefault();
      const submit = login.querySelector("button");
      submit.disabled = true;
      $("login-status").textContent = "Signing in…";
      try {
        const { username, password } = Object.fromEntries(new FormData(login));
        const response = await fetch("/debug/login", {
          method: "POST", headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ username, password }), signal: AbortSignal.timeout(12000)
        });
        const result = await response.json();
        if (!response.ok) throw new Error(result.error || "Sign-in failed.");
        location.reload();
      } catch (error) {
        $("login-status").textContent = error instanceof TypeError ? "Unable to connect. Try again." : error.message;
        login.elements.password.value = "";
        login.elements.password.focus();
        submit.disabled = false;
      }
    });
  }
  if (!$("dashboard")) return;

  const playlistNames = new Map([[10, "1v1 Duel"], [11, "2v2 Doubles"], [13, "3v3 Standard"]]);
  const modes = [...playlistNames.keys()];
  const otherModes = new Map([[27, "Hoops"], [28, "Rumble"], [29, "Dropshot"], [30, "Snow Day"]]);
  const labelMode = id => playlistNames.get(id) || otherModes.get(id) || "Other playlist";
  const rankNames = ["Unranked", ...["Bronze","Silver","Gold","Platinum","Diamond","Champion","Grand Champion"].flatMap(name => ["I","II","III"].map(n => name+" "+n)), "Supersonic Legend"];
  const badgeNames = ["Unranked", ...["B","S","G","P","D","C","GC"].flatMap(name => [1,2,3].map(n => name+n)), "SSL"];
  const hues = ["#ff9b9b", "#ff5368", "#d586cc"];
  const paintFor = id => hues[modes.indexOf(id)];
  const num = value => typeof value === "number" && Number.isFinite(value) ? value : null;
  const numbers = new Intl.NumberFormat();
  const fmt = value => value === null || value === undefined ? "—" : numbers.format(value);
  const signed = value => value === null || value === undefined ? "—" : (value > 0 ? "+" : "") + fmt(value);
  const rank = tier => rankNames[tier] || "—";
  const division = (tier, div) => tier > 0 && Number.isInteger(div) && div >= 0 && div < 4 ? "Div. " + (div + 1) : "";
  const mmr = row => row?.Tier > 0 && num(row.MMR) !== null ? Math.round(row.MMR * 20 + 100) : null;
  const reduced = matchMedia("(prefers-reduced-motion: reduce)");
  const motionDisabled = () => reduced.matches || $("reduce-effects").checked;
  try { $("reduce-effects").checked = localStorage.getItem("rlBetaReducedMotion") === "1"; } catch {}
  document.body.classList.toggle("reduce-effects",$("reduce-effects").checked);
  $("reduce-effects").addEventListener("change",event=>{
    document.body.classList.toggle("reduce-effects",event.target.checked);
    try { localStorage.setItem("rlBetaReducedMotion",event.target.checked?"1":"0"); } catch {}
    if(event.target.checked)stopReplay();
  });
  const when = new Intl.DateTimeFormat(undefined,{month:"short",day:"numeric",hour:"numeric",minute:"2-digit"});
  const dateTick = new Intl.DateTimeFormat(undefined,{month:"short",day:"numeric"});
  const minuteTick = new Intl.DateTimeFormat(undefined,{hour:"numeric",minute:"2-digit"});
  const trace = window.betaBoot;
  const timings = [];
  const lifecycle = [];
  let snapshot = null, history = [], historyError = "", refreshing = false;
  let compare = false, zoom = 1, sortedNewest = true, page = 0, cursor = null, replayFrame = 0;
  let liveFrames = [], liveEnd = 0, liveFrame = 0, lastFrame = 0, overlayTimer = 0, overlayAnimation;
  let chartState = { points: [] };
  const previousMMR = new Map();
  let deltas = new Map();

  function element(tag, text, className) {
    const el = document.createElement(tag);
    if (text !== undefined) el.textContent = text;
    if (className) el.className = className;
    return el;
  }
  function svg(parent, tag, attrs, text) {
    const el = document.createElementNS("http://www.w3.org/2000/svg",tag);
    for (const [name,value] of Object.entries(attrs)) el.setAttribute(name,String(value));
    if (text !== undefined) el.textContent = text;
    parent.append(el);
    return el;
  }
  function logPhase(phase) {
    lifecycle.push({ phase, at: Math.round(performance.now() - trace.start) });
    if (lifecycle.length > 30) lifecycle.shift();
  }
  async function api(path, options = {}) {
    const start = performance.now();
    let status = 0;
    try {
      const response = await fetch(path,{signal:AbortSignal.timeout(35000), ...options});
      status = response.status;
      if (status === 401) {
        $("dashboard").hidden = true;
        location.reload();
        throw new Error("Owner session expired.");
      }
      if (!response.ok) throw new Error("Request failed (" + status + ").");
      return await response.json();
    } finally {
      timings.push({path,status,ms:Math.round(performance.now()-start)});
      if (timings.length > 60) timings.shift();
    }
  }

  function releaseLoader() {
    clearTimeout(overlayTimer);
    const loader = $("beta-loader");
    if (loader.hidden) return;
    logPhase("Reveal started");
    const done = () => {
      clearTimeout(overlayTimer);
      if (loader.hidden) return;
      loader.hidden = true;
      overlayAnimation?.cancel();
      overlayAnimation = undefined;
      logPhase("Loader released");
      if (!trace.end) {
        trace.end = performance.now();
        cancelAnimationFrame(trace.frame);
        clearTimeout(trace.failSafe);
        trace.observers.forEach(observer => {
          for (const entry of observer.takeRecords()) if (trace.long.length < 120) trace.long.push([entry.startTime,entry.duration]);
          observer.disconnect();
        });
      }
      renderLab();
    };
    if (motionDisabled() || !loader.animate || document.hidden) { done(); return; }
    overlayAnimation = loader.animate([{opacity:1},{opacity:0}],{duration:240,fill:"forwards"});
    overlayAnimation.finished.then(done, done);
    overlayTimer = setTimeout(done,350);
  }

  function readHistory(payload) {
    if (!Array.isArray(payload?.history)) throw new Error("Invalid history response.");
    return payload.history.filter(row => playlistNames.has(row?.playlist_id) &&
      num(row.mmr) !== null && num(row.observed_at) !== null && Math.abs(row.observed_at) < 8640000000000)
      .sort((a,b) => a.observed_at-b.observed_at);
  }
  function pointsInRange() {
    const selected = $("range").value;
    let start = -Infinity, end = Infinity;
    if (selected === "custom") {
      const from = $("from").value, to = $("to").value;
      if (from) start = new Date(from+"T00:00:00").getTime()/1000;
      if (to) {
        const next = new Date(to+"T00:00:00");
        next.setDate(next.getDate()+1);
        end = next.getTime()/1000-1;
      }
    } else if (selected !== "all") start = Date.now()/1000-Number(selected)*86400;
    return history.filter(row => row.observed_at >= start && row.observed_at <= end);
  }
  const selectedMode = () => Number($("playlist").value);
  const sideLegend = (id, text) => {
    const node = element("span");
    const dot = element("i");
    dot.style.setProperty("--dot",paintFor(id));
    node.append(dot,document.createTextNode(text));
    return node;
  };
  function renderRanks() {
    const skills = new Map((snapshot?.Skills || []).filter(row => row && typeof row === "object").map(row => [row.Playlist,row]));
    const peaks = (Array.isArray(snapshot?.HistoricalPeaks) ? snapshot.HistoricalPeaks : [])
      .filter(row => playlistNames.has(row?.playlist_id) && num(row.peak_mmr) !== null);
    const best = peaks.reduce((a,b) => !a || b.peak_mmr > a.peak_mmr ? b : a,null);
    const cards = modes.map(id => {
      const row = skills.get(id);
      return rankCard(labelMode(id),row?.Tier,row?.Division,mmr(row),deltas.get(id));
    });
    const leader=modes.map(id=>skills.get(id)).reduce((top,row)=>mmr(row)!==null&&(!top||mmr(row)>mmr(top))?row:top,null);
    cards.push(best||!leader?
      rankCard("Personal best",best?.tier,best?.division,best?.peak_mmr,null,best?labelMode(best.playlist_id):""):
      rankCard("Leading playlist",leader.Tier,leader.Division,mmr(leader),null,labelMode(leader.Playlist)));
    $("competitive").replaceChildren(...cards);
    const peakTable = makeTable(["Playlist","Best rank","Best MMR","Season","First recorded"],peaks.map(row=>[
      labelMode(row.playlist_id),[rank(row.tier),division(row.tier,row.division)].filter(Boolean).join(" · "),
      fmt(row.peak_mmr),row.season || "—",safeDate(row.first_recorded_at)
    ]));
    $("peaks").replaceChildren(peaks.length ? peakTable : element("p",snapshot?.HistoricalPeaksStatus==="syncing"?"Personal bests are syncing. Refresh to check again.":"No personal bests available."));
    $("modes").replaceChildren(skills.size ? makeTable(["Playlist","Rank","MMR","Matches played","Win streak","Placements"],[...skills.values()].map(row => [
      labelMode(row.Playlist),[rank(row.Tier),division(row.Tier,row.Division)].filter(Boolean).join(" · "),
      fmt(mmr(row)),fmt(num(row.MatchesPlayed)),fmt(num(row.WinStreak)),fmt(num(row.PlacementMatchesPlayed))
    ])) : element("p","Playlist statistics are unavailable."));
    const rewards = snapshot?.RewardLevels;
    $("rewards").textContent = rewards ?
      "Season reward level "+fmt(num(rewards.SeasonLevel))+" · "+fmt(num(rewards.SeasonLevelWins))+" reward wins" :
      "Season reward data is unavailable.";
    renderMatches(skills);
    renderRadar(skills);
  }
  function safeDate(value) {
    const date = value ? new Date(value) : null;
    return date && Number.isFinite(date.getTime()) ? date.toLocaleDateString() : "—";
  }
  function rankCard(title,tier,div,value,delta,sub="") {
    const card=element("article",undefined,"panel rank-card");
    const badge=element("span",undefined,"badge");
    if (badgeNames[tier]) {
      const img=element("img");
      img.src="/badges/"+badgeNames[tier]+".png";
      img.alt="";
      img.width=29;
      img.height=29;
      img.decoding="async";
      img.addEventListener("error",()=>img.remove(),{once:true});
      badge.append(img);
    }
    const text=element("div");
    const detail=[value == null ? "" : fmt(value)+" MMR",division(tier,div),delta ? signed(delta)+" MMR" : "",sub].filter(Boolean);
    text.append(element("p",title),element("strong",tier == null ? "Unavailable" : rank(tier)),element("small",detail.join(" · ") || "—"));
    card.append(badge,text);
    return card;
  }
  function makeTable(headings,rows) {
    const table=element("table");
    const tr=table.createTHead().insertRow();
    for (const name of headings) {
      const th=element("th",name);
      th.scope="col";
      tr.append(th);
    }
    const body=table.createTBody();
    for (const values of rows) {
      const row=body.insertRow();
      for (const value of values) row.insertCell().textContent=value;
    }
    return table;
  }
  function renderMatches(skills) {
    const values=modes.map(id=>num(skills.get(id)?.MatchesPlayed)).map(n=>n!==null&&n>=0?n:null);
    const total=values.reduce((sum,n)=>sum+(n??0),0);
    let offset=0;
    $("donut").style.background=total ? "conic-gradient("+values.flatMap((n,i)=>{
      if (!n) return [];
      const from=offset; offset+=n/total*100;
      return [hues[i]+" "+from+"% "+offset+"%"];
    }).join(",")+")" : "";
    $("match-total").textContent=fmt(values.some(v=>v!==null)?total:null);
    $("distribution-legend").replaceChildren(...modes.map((id,i)=>{
      const li=element("li");
      li.append(sideLegend(id,playlistNames.get(id).split(" ")[0]+" · "+fmt(values[i])));
      return li;
    }));
  }
  function renderRadar(skills) {
    const el=$("radar-chart"),values=modes.map(id=>mmr(skills.get(id)));
    el.replaceChildren();
    el.setAttribute("viewBox","0 0 260 132");
    const max=Math.max(0,...values.map(v=>v??0));
    const enough=max>0 && values.every(value=>value!==null && value>=0);
    $("radar-empty").hidden=enough;
    $("radar-empty").textContent="Needs MMR in all three modes";
    if (!enough) return;
    const coords=(value,index)=>{
      const angle=(index*120-90)*Math.PI/180;
      return [130+Math.cos(angle)*53*value,68+Math.sin(angle)*53*value];
    };
    for(const ring of [.25,.5,.75,1])svg(el,"polygon",{points:modes.map((_,i)=>coords(ring,i).join(",")).join(" "),fill:"none",stroke:"#583641"});
    modes.forEach((id,i)=>{
      const [x,y]=coords(1,i),[tx,ty]=coords(1.22,i);
      svg(el,"line",{x1:130,y1:68,x2:x,y2:y,stroke:"#593740"});
      svg(el,"text",{x:tx,y:ty+4,fill:"#e2bdc9","font-size":10,"text-anchor":"middle"},playlistNames.get(id).split(" ")[0]);
    });
    el.setAttribute("aria-label",modes.map((id,i)=>labelMode(id)+" "+values[i]+" MMR").join(", "));
    svg(el,"polygon",{points:values.map((v,i)=>coords(v/max,i).join(",")).join(" "),fill:"#bd24494f",stroke:"#f35165","stroke-width":2});
    values.forEach((value,i)=>{
      const [cx,cy]=coords(value/max,i);
      const marker=svg(el,"circle",{cx,cy,r:3,fill:hues[i]});
      svg(marker,"title",{},labelMode(modes[i])+" "+fmt(value)+" MMR");
    });
  }
  function stopReplay() {
    cancelAnimationFrame(replayFrame);
    replayFrame=0;
    $("play").setAttribute("aria-pressed","false");
    $("play").textContent="Replay";
  }
  function drawHistory() {
    stopReplay();
    const el=$("mmr-chart");
    const all=pointsInRange();
    const wanted=compare?modes:[selectedMode()];
    const rows=all.filter(row=>wanted.includes(row.playlist_id));
    const minTime=rows[0]?.observed_at, maxTime=rows.at(-1)?.observed_at;
    const firstTime=maxTime-(maxTime-minTime)/zoom;
    const points=rows.filter(row=>row.observed_at>=firstTime);
    const width=Math.max(290,Math.floor($("chart-box").clientWidth));
    const height=$("chart-box").clientHeight||180;
    const left=43,right=width-13,top=10,bottom=height-24;
    el.replaceChildren();
    el.setAttribute("viewBox",`0 0 ${width} ${height}`);
    chartState={points};
    $("chart-tooltip").hidden=true;
    $("chart-empty").hidden=!!points.length;
    $("chart-empty").textContent=historyError || "No recorded observations for this range.";
    $("history-summary").textContent=points.length?fmt(points.length)+" observations · "+(compare?"Competitive playlists":labelMode(selectedMode()))+(historyError?" · Showing previously loaded history":""):historyError?"Try Refresh to request history again.":"Recorded rating observations";
    $("chart-legend").replaceChildren(...(points.length?wanted.filter(id=>points.some(p=>p.playlist_id===id)).map(id=>sideLegend(id,labelMode(id))):[]));
    $("scrubber").disabled=!points.length;
    $("scrubber").max=Math.max(0,points.length-1);
    $("play").disabled=points.length<2;
    $("zoom-in").disabled=points.length<3||zoom>=16;
    $("zoom-out").disabled=zoom===1;
    $("latest").disabled=!history.length;
    const selectedPoints=points.filter(row=>row.playlist_id===selectedMode());
    const selectedRatings=selectedPoints.map(row=>row.mmr);
    $("range-stat").textContent=selectedPoints.length?
      "First to last "+signed(selectedPoints.at(-1).mmr-selectedPoints[0].mmr)+" MMR · Peak "+fmt(Math.max(...selectedRatings))+" · Low "+fmt(Math.min(...selectedRatings)):
      "No MMR summary for the selected playlist.";
    renderRecords(rows);
    renderBars(all);
    if (!points.length) return;
    const scores=points.map(p=>p.mmr);
    const low=Math.floor((Math.min(...scores)-10)/25)*25, high=Math.ceil((Math.max(...scores)+10)/25)*25;
    const elapsed=maxTime-firstTime;
    const x=t=>elapsed?left+(t-firstTime)/elapsed*(right-left):(left+right)/2;
    const y=value=>bottom-(value-low)/(high-low)*(bottom-top);
    const ticks=width<420?3:5;
    for(let i=0;i<5;i++){
      const value=Math.round(low+(high-low)*i/4),py=y(value);
      svg(el,"line",{x1:left,y1:py,x2:right,y2:py,stroke:"#573643","stroke-opacity":.62});
      svg(el,"text",{x:left-7,y:py+3,fill:"#d7b7c3","font-size":"10","text-anchor":"end"},String(value));
    }
    for(let i=0;i<(elapsed?ticks:1);i++){
      const time=firstTime+elapsed*i/(ticks-1);
      const date=elapsed<86400?minuteTick:dateTick;
      svg(el,"text",{x:x(time),y:height-5,fill:"#d7b7c3","font-size":"10","text-anchor":elapsed&&i===0?"start":elapsed&&i===ticks-1?"end":"middle"},date.format(time*1000));
    }
    const gradient=svg(svg(el,"defs",{}),"linearGradient",{id:"area-tone",x1:0,x2:0,y1:0,y2:1,gradientUnits:"objectBoundingBox"});
    svg(gradient,"stop",{offset:0,"stop-color":"#f3284d","stop-opacity":.41});
    svg(gradient,"stop",{offset:1,"stop-color":"#b91831","stop-opacity":.01});
    for (const mode of wanted) {
      const series=points.filter(row=>row.playlist_id===mode);
      if (!series.length) continue;
      const d=series.map((p,i)=>(i?"L":"M")+x(p.observed_at).toFixed(2)+","+y(p.mmr).toFixed(2)).join(" ");
      if(mode===selectedMode()&&series.length>1)svg(el,"path",{d:d+` L${x(series.at(-1).observed_at)},${bottom} L${x(series[0].observed_at)},${bottom} Z`,fill:"url(#area-tone)"});
      svg(el,"path",{d,fill:"none",stroke:paintFor(mode),"stroke-width":2.2,"stroke-linecap":"round","stroke-linejoin":"round"});
      if(series.length<=40)for(const p of series)svg(el,"circle",{cx:x(p.observed_at),cy:y(p.mmr),r:series.length===1?4:2.7,fill:paintFor(mode)});
    }
    const marker=svg(el,"g",{hidden:""});
    const line=svg(marker,"line",{y1:top,y2:bottom,stroke:"#f09ab0","stroke-dasharray":"3 4"});
    const dot=svg(marker,"circle",{r:4,fill:"#ffd7df",stroke:"#9c2642","stroke-width":2});
    chartState={points,x,y,line,dot,marker,width,firstTime,maxTime};
    $("scrubber").value=String(points.length-1);
  }
  function inspect(index) {
    const {points,x,y,line,dot,marker}=chartState;
    const row=points[index];
    if(!row)return;
    const px=x(row.observed_at);
    line.setAttribute("x1",px);line.setAttribute("x2",px);
    dot.setAttribute("cx",px);dot.setAttribute("cy",y(row.mmr));
    marker.removeAttribute("hidden");
    const tooltip=$("chart-tooltip");
    tooltip.textContent=labelMode(row.playlist_id)+" · "+fmt(row.mmr)+" MMR · "+when.format(row.observed_at*1000);
    tooltip.hidden=false;
    $("scrubber").value=String(index);
    $("scrubber").setAttribute("aria-valuetext",tooltip.textContent);
    cursor=index;
  }
  function renderRecords(rows) {
    const pageSize=6,maxPage=Math.max(0,Math.ceil(rows.length/pageSize)-1);
    page=Math.min(page,maxPage);
    $("previous-page").disabled=page===0;
    $("next-page").disabled=page===maxPage;
    $("record-count").textContent=rows.length?fmt(rows.length)+" observations · Page "+(page+1)+" of "+(maxPage+1):"No observations in this view";
    const ordered=sortedNewest?rows.slice().reverse():rows;
    const body=$("record-rows");
    body.replaceChildren();
    if(!rows.length){
      const cell=body.insertRow().insertCell();
      cell.colSpan=6;cell.textContent=historyError||"No matching records.";
    }
    const names={baseline:"First observation",season_change:"Season change",counter_reset:"Counter reset",single_match:"One match",multiple_matches:"Multiple matches",stats_change:"Stat change",unknown_interval:"Unknown interval"};
    for(const row of ordered.slice(page*pageSize,(page+1)*pageSize)){
      const tr=body.insertRow();
      for(const value of [when.format(row.observed_at*1000),labelMode(row.playlist_id),
        [rank(row.tier),division(row.tier,row.division)].filter(Boolean).join(" · "),fmt(row.mmr),signed(num(row.mmr_delta)),names[row.event]||"Observation"]){
        tr.insertCell().textContent=value;
      }
    }
  }
  function renderBars(all) {
    const id=selectedMode(),el=$("bar-chart");
    const intervals=all.filter(v=>v.playlist_id===id && num(v.mmr_delta)!==null).slice(-12);
    $("bar-caption").textContent=labelMode(id)+" · last recorded intervals";
    $("bar-empty").hidden=!!intervals.length;
    el.replaceChildren();
    el.setAttribute("viewBox","0 0 320 122");
    if(!intervals.length)return;
    const max=Math.max(1,...intervals.map(row=>Math.abs(row.mmr_delta)));
    const negative=intervals.some(row=>row.mmr_delta<0);
    const baseline=negative?61:104;
    const sw=300/intervals.length;
    const gradient=svg(svg(el,"defs",{}),"linearGradient",{id:"bar-tone",x1:0,x2:0,y1:0,y2:1});
    svg(gradient,"stop",{offset:0,"stop-color":"#fd4560"});
    svg(gradient,"stop",{offset:1,"stop-color":"#791931"});
    for(const y of [15,40,baseline,105])svg(el,"line",{x1:6,x2:315,y1:y,y2:y,stroke:"#603541","stroke-opacity":.44});
    intervals.forEach((row,i)=>{
      const delta=row.mmr_delta,h=Math.max(1,Math.abs(delta)/max*(negative?46:88));
      const bar=svg(el,"rect",{x:12+i*sw,y:delta<0?baseline:baseline-h,width:Math.max(5,sw*.57),height:h,rx:2,fill:delta<0?"#98536c":"url(#bar-tone)"});
      svg(bar,"title",{},when.format(row.observed_at*1000)+" · "+signed(delta)+" MMR");
    });
  }

  async function refresh(initial=false) {
    if(refreshing)return;
    refreshing=true;
    $("refresh-data").disabled=true;
    $("data-status").textContent=initial?"Connecting to Rocket League…":"Refreshing statistics…";
    logPhase(initial?"Startup requests":"Refresh requests");
    const stats=api("/get-skills").then(data=>{
      if(!Array.isArray(data?.Skills))throw new Error("Invalid statistics response.");
      const next=new Map();
      if(!data.StatsStale){
        for(const row of data.Skills.filter(Boolean)){
          const value=mmr(row);
          if(value===null)continue;
          if(previousMMR.has(row.Playlist))next.set(row.Playlist,value-previousMMR.get(row.Playlist));
          previousMMR.set(row.Playlist,value);
        }
      }
      deltas=next;
      snapshot=data;
      renderRanks();
      const observed=new Date(data.StatsFetchedAt||"");
      const time=Number.isFinite(observed.getTime())?" · "+when.format(observed):"";
      $("data-status").textContent=(data.StatsStale?"Cached statistics":"Statistics updated")+time;
      logPhase("Statistics rendered");
    }).catch(()=>{
      $("data-status").textContent=snapshot?"Refresh failed. Showing the previous statistics.":"Statistics unavailable. Use Refresh to retry.";
      logPhase("Statistics unavailable");
    }).finally(()=>{if(initial)releaseLoader();});

    const records=api("/mmr-history").then(data=>{
      history=readHistory(data);
      historyError="";
      if(initial && !pointsInRange().length && history.length)$("range").value="all";
      logPhase("History available");
    }).catch(()=>{
      historyError=history.length?"History refresh failed. Showing previous observations.":"History unavailable. Use Refresh to retry.";
      logPhase("History unavailable");
    }).finally(drawHistory);
    await Promise.allSettled([stats,records]);
    $("refresh-data").disabled=false;
    refreshing=false;
    renderLab();
  }

  function framesStats(frames) {
    if(!frames.length)return null;
    const sorted=frames.slice().sort((a,b)=>a-b);
    return {samples:frames.length,averageFPS:Math.round(1000*frames.length/frames.reduce((sum,v)=>sum+v,0)),
      p95MS:+sorted[Math.ceil(sorted.length*.95)-1].toFixed(1),worstMS:+sorted.at(-1).toFixed(1),over25MS:frames.filter(v=>v>25).length};
  }
  function report() {
    const paths=new Set(["/beta/assets/beta.css","/beta/assets/beta.js","/beta/assets/background.webp","/get-skills","/mmr-history"]);
    const resources=performance.getEntriesByType("resource").flatMap(resource=>{
      const url=new URL(resource.name);
      return url.origin===location.origin&&paths.has(url.pathname)?
        [{path:url.pathname,ms:Math.round(resource.duration),transferBytes:resource.transferSize||null}]:[];
    }).slice(-35);
    return {startupMS:trace.end?Math.round(trace.end-trace.start):null,startupFrames:framesStats(trace.boot),
      liveFrames:framesStats(liveFrames),longTasks:window.PerformanceObserver?.supportedEntryTypes?.includes("longtask")?trace.long:null,
      errors:trace.errors.slice(),requests:timings.slice(),resources,lifecycle:lifecycle.slice()};
  }
  function renderLab() {
    if(!$("diagnostics").open)return;
    const info=report(), frames=liveFrames.length?liveFrames:trace.boot;
    const pacing=info.liveFrames||info.startupFrames;
    $("perf-summary").textContent=[
      "Startup "+(info.startupMS===null?"in progress":info.startupMS+" ms"),
      pacing?pacing.averageFPS+" FPS · p95 "+pacing.p95MS+" ms · "+pacing.over25MS+" intervals over 25 ms":"No frame sample",
      "Long tasks "+(info.longTasks?.length??"Unavailable")+" · Errors "+info.errors.length+" · Resources "+info.resources.length,
      ...info.requests.slice(-4).map(r=>r.path+" · "+(r.status||"network error")+" · "+r.ms+" ms"),
      ...info.lifecycle.slice(-5).map(e=>e.at+" ms · "+e.phase)
    ].join("\n");
    const chart=$("frame-chart");
    chart.replaceChildren();
    const samples=frames.slice(-120),peak=Math.max(25,...samples);
    svg(chart,"line",{x1:8,x2:492,y1:90-16.7/peak*80,y2:90-16.7/peak*80,stroke:"#a27786","stroke-dasharray":"3 5"});
    if(samples.length)svg(chart,"polyline",{points:samples.map((v,i)=>(8+i/Math.max(1,samples.length-1)*484)+","+(90-v/peak*80)).join(" "),fill:"none",stroke:"#ff677d","stroke-width":1.5});
  }
  function stopFrames() {
    cancelAnimationFrame(liveFrame);
    liveFrame=0;
    lastFrame=0;
    $("sample-frames").setAttribute("aria-pressed","false");
    $("sample-frames").textContent="Measure frames";
    renderLab();
  }
  function sampleFrames(ts) {
    if(document.hidden||ts>liveEnd){stopFrames();return;}
    if(lastFrame&&liveFrames.length<600)liveFrames.push(ts-lastFrame);
    lastFrame=ts;
    liveFrame=requestAnimationFrame(sampleFrames);
  }

  $("refresh-data").addEventListener("click",()=>void refresh());
  $("discord-copy").addEventListener("click",async()=>{
    const status=$("session-status");
    status.hidden=false;
    try { await navigator.clipboard.writeText("kui1._"); status.textContent="Discord name copied."; }
    catch { status.textContent="Discord name: kui1._"; }
  });
  addEventListener("pageshow",async event=>{
    if(!event.persisted)return;
    $("dashboard").hidden=true;
    try {
      const session=await api("/debug/session",{signal:AbortSignal.timeout(8000)});
      if(session.authenticated){$("dashboard").hidden=false;return;}
    } catch {}
    location.reload();
  });
  $("logout").addEventListener("click",async()=>{
    try {
      await api("/debug/logout",{method:"POST",signal:AbortSignal.timeout(12000)});
      location.reload();
    } catch {
      $("session-status").hidden=false;
      $("session-status").textContent="Sign-out failed. Try again.";
    }
  });
  $("diagnostics").addEventListener("toggle",()=>{
    if(!$("diagnostics").open)stopFrames();
    else renderLab();
  });
  $("sample-frames").addEventListener("click",()=>{
    if(liveFrame){stopFrames();return;}
    liveFrames=[];liveEnd=performance.now()+5000;
    $("sample-frames").setAttribute("aria-pressed","true");
    $("sample-frames").textContent="Stop measurement";
    liveFrame=requestAnimationFrame(sampleFrames);
  });
  $("replay-loader").addEventListener("click",()=>{
    const loader=$("beta-loader");
    if(!loader.hidden)return;
    $("loader-status").textContent="Sharingan loader preview";
    loader.hidden=false;
    logPhase("Diagnostic replay");
    overlayTimer=setTimeout(releaseLoader,motionDisabled()?0:900);
  });
  $("server-snapshot").addEventListener("click",async()=>{
    const output=$("server-summary");
    output.hidden=false;
    output.textContent="Requesting authorized server telemetry…";
    try {
      const data=await api("/debug/performance",{signal:AbortSignal.timeout(8000)});
      output.textContent=Object.entries(data).filter(([,value])=>typeof value==="number"||typeof value==="boolean")
        .map(([name,value])=>name.replaceAll("_"," ")+": "+value).join("\n")||"No aggregate metrics available.";
    } catch {output.textContent="Server telemetry is unavailable.";}
    renderLab();
  });
  $("export-report").addEventListener("click",()=>{
    const url=URL.createObjectURL(new Blob([JSON.stringify(report(),null,2)],{type:"application/json"}));
    const link=element("a");
    link.href=url;link.download="dark-crimson-performance.json";link.click();
    setTimeout(()=>URL.revokeObjectURL(url),1000);
  });

  for(const id of ["playlist","range","from","to"]){
    $(id).addEventListener("change",()=>{
      $("custom").hidden=$("range").value!=="custom";
      page=0;zoom=1;cursor=null;drawHistory();
    });
  }
  $("compare").addEventListener("click",()=>{
    compare=!compare;page=0;zoom=1;
    $("compare").setAttribute("aria-pressed",String(compare));drawHistory();
  });
  $("zoom-in").addEventListener("click",()=>{zoom=Math.min(16,zoom*2);drawHistory();});
  $("zoom-out").addEventListener("click",()=>{zoom=Math.max(1,zoom/2);drawHistory();});
  $("latest").addEventListener("click",()=>{$("range").value="all";$("custom").hidden=true;zoom=1;page=0;drawHistory();inspect(chartState.points.length-1);});
  const updateRecords=()=>renderRecords(pointsInRange().filter(row=>compare||row.playlist_id===selectedMode()));
  $("sort").addEventListener("click",()=>{
    sortedNewest=!sortedNewest;page=0;$("sort").textContent=sortedNewest?"Newest first":"Oldest first";updateRecords();
  });
  $("previous-page").addEventListener("click",()=>{page--;updateRecords();});
  $("next-page").addEventListener("click",()=>{page++;updateRecords();});
  $("scrubber").addEventListener("input",event=>{stopReplay();inspect(Number(event.target.value));});
  $("mmr-chart").addEventListener("pointermove",event=>{
    if(!chartState.points.length||replayFrame)return;
    const {points,x,width}=chartState;
    const rect=event.currentTarget.getBoundingClientRect();
    const position=(event.clientX-rect.left)/rect.width*width;
    let low=0,high=points.length-1;
    while(low<high){const mid=(low+high)>>1;if(x(points[mid].observed_at)<position)low=mid+1;else high=mid;}
    if(low>0&&Math.abs(x(points[low-1].observed_at)-position)<Math.abs(x(points[low].observed_at)-position))low--;
    if(low!==cursor||$("chart-tooltip").hidden)inspect(low);
  });
  $("mmr-chart").addEventListener("pointerleave",()=>{
    if(!replayFrame){$("chart-tooltip").hidden=true;chartState.marker?.setAttribute("hidden","");}
  });
  $("play").addEventListener("click",()=>{
    if(replayFrame){stopReplay();return;}
    const count=chartState.points.length;
    if(count<2)return;
    if(motionDisabled()){inspect(count-1);return;}
    const start=performance.now(),duration=Math.min(7000,Math.max(900,count*120))/Number($("speed").value);
    let last=-1;
    $("play").setAttribute("aria-pressed","true");$("play").textContent="Pause";
    function step(now){
      const index=Math.min(count-1,Math.floor((now-start)/duration*count));
      if(index!==last){inspect(index);last=index;}
      if(index<count-1)replayFrame=requestAnimationFrame(step);
      else stopReplay();
    }
    replayFrame=requestAnimationFrame(step);
  });
  if(window.ResizeObserver){
    let width=0;
    new ResizeObserver(entries=>{
      const current=Math.round(entries[0].contentRect.width);
      if(current&&current!==width){width=current;drawHistory();}
    }).observe($("chart-box"));
  }
  document.addEventListener("visibilitychange",()=>{
    if(document.hidden){stopReplay();stopFrames();}
  });
  document.querySelector(".rail-links").addEventListener("click",event=>{
    const link=event.target.closest("a");
    if(link?.hash==="#diagnostics")$("diagnostics").open=true;
  });
  function markNavigation(){
    for(const link of document.querySelectorAll(".rail-links a")){
      if(link.hash===(location.hash||"#dashboard"))link.setAttribute("aria-current","location");
      else link.removeAttribute("aria-current");
    }
    if(location.hash==="#diagnostics")$("diagnostics").open=true;
  }
  addEventListener("hashchange",markNavigation);
  markNavigation();
  logPhase("Sharingan awakened");
  void refresh(true);
  void api("/player-profile",{signal:AbortSignal.timeout(8000)}).then(profile=>{
    if(typeof profile.name==="string"&&profile.name)$("player-name").textContent=profile.name;
    if(typeof profile.avatar==="string"&&/^https:\/\//i.test(profile.avatar)){
      const avatar=$("avatar");
      avatar.referrerPolicy="no-referrer";
      avatar.addEventListener("load",()=>{avatar.hidden=false;},{once:true});
      avatar.src=profile.avatar;
    }
  }).catch(()=>{});
  void api("/twitch-live",{signal:AbortSignal.timeout(8000)}).then(status=>{
    if(status.live===true)$("twitch-link").textContent="Twitch · Live ↗";
  }).catch(()=>{});
})();
