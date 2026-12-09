// Nullable additive migration: old rows are preserved and never assigned invented stats.
const historyFields = Object.freeze({
  raw_mmr:"REAL",tier:"INTEGER",division:"INTEGER",matches_played:"INTEGER",
  win_streak:"INTEGER",placement_matches:"INTEGER",season:"TEXT",mu:"REAL",
  sigma:"REAL",reward_level:"INTEGER",reward_wins:"INTEGER"
});
const historyKeys = Object.keys(historyFields);
let historySchemaReady;
async function ensureHistorySchema(db) {
  if (!historySchemaReady) historySchemaReady=(async()=>{
    await db.prepare("CREATE TABLE IF NOT EXISTS mmr_history (id INTEGER PRIMARY KEY, player_id TEXT NOT NULL, playlist_id INTEGER NOT NULL, mmr INTEGER NOT NULL, observed_at INTEGER NOT NULL)").run();
    const columns=await db.prepare("PRAGMA table_info(mmr_history)").all();
    const existing=new Set(columns.results.map(c=>c.name));
    for(const [name,type] of Object.entries(historyFields)){
      if(existing.has(name))continue;
      try {await db.prepare("ALTER TABLE mmr_history ADD COLUMN "+name+" "+type).run();}
      catch(err){const refreshed=await db.prepare("PRAGMA table_info(mmr_history)").all();if(!refreshed.results.some(c=>c.name===name))throw err;}
    }
    await db.prepare("CREATE INDEX IF NOT EXISTS mmr_history_lookup ON mmr_history(player_id, playlist_id, observed_at DESC, id DESC)").run();
  })().catch(err=>{historySchemaReady=undefined;throw err;});
  return historySchemaReady;
}
function normalizeHistoryRecord(record){
  if(!record||![10,11,13].includes(record.playlist_id)||!Number.isInteger(record.mmr)||record.mmr<0||record.mmr>10000)throw new Error("Invalid record");
  const out={playlist_id:record.playlist_id,mmr:record.mmr};
  for(const key of historyKeys){
    const v=record[key];
    if(v===null||v===undefined){out[key]=null;continue;}
    if(key==="season"){if(typeof v!=="string"||!v.length||v.length>50)throw new Error("Invalid season");out[key]=v==="Season unknown"?null:v;continue;}
    if(historyFields[key]==="REAL"){if(typeof v!=="number"||!Number.isFinite(v))throw new Error("Invalid "+key);out[key]=v;continue;}
    if(!Number.isSafeInteger(v)||(key!=="win_streak"&&v<0)||(key==="tier"&&v>22)||(key==="division"&&v>3))throw new Error("Invalid "+key);
    out[key]=v;
  }
  return out;
}
// Atomic insert-select compares the newest row at execution time, not a stale JS read.
// Older collectors can omit added fields without erasing previously known values.
function historyInsert(db,player,record,at){
  const keys=["mmr",...historyKeys.filter(k=>record[k]!==null)],columns=["player_id","playlist_id","observed_at",...keys];
  const latest="SELECT * FROM mmr_history WHERE player_id=? AND playlist_id=? ORDER BY observed_at DESC,id DESC LIMIT 1";
  const changes=keys.map(k=>"old."+k+" IS NOT ?").join(" OR ");
  return db.prepare("INSERT INTO mmr_history ("+columns.join(",")+") SELECT "+columns.map(()=>"?").join(",")+" FROM (SELECT 1) seed LEFT JOIN ("+latest+") old ON 1=1 WHERE old.id IS NULL OR (old.observed_at < ? AND ("+changes+"))").bind(player,record.playlist_id,at,...keys.map(k=>record[k]),player,record.playlist_id,at,...keys.map(k=>record[k]));
}
function historyEvents(rows){
  const previous=new Map();
  return rows.map(row=>{
    const old=previous.get(row.playlist_id);previous.set(row.playlist_id,row);
    let event="baseline",matches=null,delta=old?row.mmr-old.mmr:null,outcome=null;
    if(old){
      if(old.season&&row.season&&old.season!==row.season)event="season_change";
      else if(old.matches_played==null||row.matches_played==null)event="unknown_interval";
      else if(row.matches_played<old.matches_played)event="counter_reset";
      else {
        matches=row.matches_played-old.matches_played;
        event=matches===1?"single_match":matches>1?"multiple_matches":"stats_change";
        if(matches===1){
          // Positive/negative MMR is evidence, not an authoritative match result.
          const rating=old.raw_mmr!=null&&row.raw_mmr!=null?row.raw_mmr-old.raw_mmr:delta;
          outcome=rating>0?"inferred_win":rating<0?"inferred_loss":"unknown";
        }
      }
    }
    return {...row,event,matches_delta:matches,mmr_delta:delta,outcome};
  });
}

async function refreshEOS(env) {
  const {EOS_CLIENT_ID, EOS_CLIENT_SECRET, EOS_DEPLOYMENT_ID} = env;
  if (!EOS_CLIENT_ID || !EOS_CLIENT_SECRET || !EOS_DEPLOYMENT_ID) throw new Error("Missing EOS environment variables");
  await env.DB.prepare("CREATE TABLE IF NOT EXISTS auth_refresh_lock (id INTEGER PRIMARY KEY, locked_until INTEGER NOT NULL, lock_token TEXT NOT NULL)").run();
  const lockToken = crypto.randomUUID();
  const lock = await env.DB.prepare("INSERT INTO auth_refresh_lock (id, locked_until, lock_token) VALUES (1, unixepoch() + 90, ?) ON CONFLICT(id) DO UPDATE SET locked_until = excluded.locked_until, lock_token = excluded.lock_token WHERE auth_refresh_lock.locked_until < unixepoch() RETURNING lock_token").bind(lockToken).first();
  if (!lock) return {success:false,status:503,error:"Another refresh is already running. Retry shortly."};
  try {
    const auth = await env.DB.prepare("SELECT refresh_token, eos_refresh_token FROM service_auth WHERE id = 1").first();
    const currentRefreshToken = auth?.refresh_token || auth?.eos_refresh_token;
    if (!currentRefreshToken) return {success:false,status:400,error:"No EOS refresh token stored"};
    const form = new URLSearchParams({grant_type:"refresh_token",refresh_token:currentRefreshToken,deployment_id:EOS_DEPLOYMENT_ID,scope:"basic_profile"});
    const credentialBytes = new TextEncoder().encode(String(EOS_CLIENT_ID).trim()+":"+String(EOS_CLIENT_SECRET).trim());
    const credentials = btoa(Array.from(credentialBytes, byte => String.fromCharCode(byte)).join(""));
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(),25000);
    let response;
    try {
      response = await fetch("https://api.epicgames.dev/epic/oauth/v2/token",{
        method:"POST",headers:{"Authorization":"Basic "+credentials,"Content-Type":"application/x-www-form-urlencoded","User-Agent":"UELauncher/11.0.1-14907503+++Portal+Release-Live Windows/10.0.19041.1.256.64bit"},body:form.toString(),signal:controller.signal
      });
    } finally {clearTimeout(timeout);}
    const responseText = await response.text();
    if (!response.ok) {
      console.error("EOS refresh failed:",response.status,responseText);
      return {success:false,status:502,error:"EOS rejected the refresh request",upstream_status:response.status};
    }
    const token = JSON.parse(responseText);
    if (!token.access_token || !token.refresh_token) return {success:false,status:502,error:"EOS returned an incomplete token response"};
    const saved = await env.DB.prepare("UPDATE service_auth SET refresh_token = ?, eos_refresh_token = ?, updated_at = unixepoch() WHERE id = 1 AND EXISTS (SELECT 1 FROM auth_refresh_lock WHERE id = 1 AND lock_token = ?)").bind(token.refresh_token,token.refresh_token,lockToken).run();
    if (saved.meta.changes !== 1) throw new Error("Could not safely save refreshed token");
    return {success:true,token};
  } finally {
    await env.DB.prepare("DELETE FROM auth_refresh_lock WHERE id = 1 AND lock_token = ?").bind(lockToken).run();
  }
}

export default {
  async fetch(request,env) {
    const url = new URL(request.url);
    const corsHeaders = {"Access-Control-Allow-Origin":"*","Access-Control-Allow-Methods":"GET, POST, OPTIONS","Access-Control-Allow-Headers":"Content-Type, Authorization"};
    const json = (data,status=200) => new Response(JSON.stringify(data),{status,headers:{"Content-Type":"application/json",...corsHeaders}});
    if (request.method === "OPTIONS") return new Response(null,{headers:corsHeaders});
    if (url.pathname === "/internal/auth") {
      const expected = env.AUTH_BRIDGE_SECRET;
      const provided = request.headers.get("Authorization") || "";
      if (!expected || provided !== "Bearer "+expected) return json({error:"Unauthorized"},401);
      if (request.method === "GET") {
        try {
          const result = await env.DB.prepare("SELECT account_id, device_id, device_secret, epic_refresh_token, eos_refresh_token, refresh_token, updated_at FROM service_auth WHERE id = 1").first();
          return json({success:true,...(result || {}),auth:result || null});
        } catch(error) {return json({success:false,error:String(error)},500);}
      }
      if (request.method === "POST") {
        let body;
        try {body = await request.json();} catch {return json({error:"Invalid JSON"},400);}
        const fields = ["account_id","device_id","device_secret","epic_refresh_token","eos_refresh_token","refresh_token"];
        for (const field of fields) {
          if (body[field] !== undefined && body[field] !== null && (typeof body[field] !== "string" || body[field].length > 8192)) return json({error:"Invalid "+field},400);
        }
        if (!fields.some(field => typeof body[field] === "string" && body[field].length > 0)) return json({error:"No authentication credentials provided"},400);
        try {
          await env.DB.prepare("INSERT INTO service_auth (id, account_id, device_id, device_secret, epic_refresh_token, eos_refresh_token, refresh_token, updated_at) VALUES (1, ?, ?, ?, ?, ?, ?, unixepoch()) ON CONFLICT(id) DO UPDATE SET account_id = COALESCE(excluded.account_id, service_auth.account_id), device_id = COALESCE(excluded.device_id, service_auth.device_id), device_secret = COALESCE(excluded.device_secret, service_auth.device_secret), epic_refresh_token = COALESCE(excluded.epic_refresh_token, service_auth.epic_refresh_token), eos_refresh_token = COALESCE(excluded.eos_refresh_token, service_auth.eos_refresh_token), refresh_token = COALESCE(NULLIF(excluded.refresh_token, ''), service_auth.refresh_token), updated_at = unixepoch()").bind(body.account_id ?? null,body.device_id ?? null,body.device_secret ?? null,body.epic_refresh_token ?? null,body.eos_refresh_token ?? null,body.refresh_token ?? "").run();
          return json({success:true,message:"Authentication credentials saved"});
        } catch(error) {return json({success:false,error:String(error)},500);}
      }
      return json({error:"Method not allowed"},405);
    }
    if (url.pathname === "/internal/refresh") {
      const expected = env.AUTH_BRIDGE_SECRET;
      const provided = request.headers.get("Authorization") || "";
      if (!expected || provided !== "Bearer "+expected) return json({error:"Unauthorized"},401);
      if (request.method !== "POST") return json({error:"Method not allowed"},405);
      try {
        const result = await refreshEOS(env);
        if (!result.success) return json(result,result.status || 500);
        return json(result);
      } catch(error) {
        console.error("Refresh error:",String(error));
        return json({success:false,error:"Token refresh failed"},500);
      }
    }
    if (url.pathname === "/internal/peaks") {
      const expected = env.AUTH_BRIDGE_SECRET;
      const provided = request.headers.get("Authorization") || "";
      if (!expected || provided !== "Bearer "+expected) return json({error:"Unauthorized"},401);
      if (request.method === "GET") {
        const playerId = url.searchParams.get("player_id");
        if (!playerId || playerId.length > 200) return json({error:"Invalid player_id"},400);
        try {
          const result = await env.DB.prepare("SELECT player_id, playlist_id, peak_mmr, tier, division, season, first_recorded_at FROM rank_peaks WHERE player_id = ? ORDER BY playlist_id").bind(playerId).all();
          return json({success:true,peaks:result.results});
        } catch(error) {return json({success:false,error:String(error)},500);}
      }
      if (request.method === "POST") {
        let body;
        try {body = await request.json();} catch {return json({error:"Invalid JSON"},400);}
        const {player_id,records} = body || {};
        if (typeof player_id !== "string" || player_id.length === 0 || player_id.length > 200) return json({error:"Invalid player_id"},400);
        if (!Array.isArray(records) || records.length === 0 || records.length > 20) return json({error:"Invalid records array"},400);
        const statements = [];
        for (const record of records) {
          const {playlist_id,mmr,tier,division,season} = record || {};
          if (![10,11,13].includes(playlist_id)) return json({error:"Unsupported playlist: "+playlist_id},400);
          if (typeof mmr !== "number" || !Number.isFinite(mmr) || mmr < 0 || mmr > 10000) return json({error:"Invalid MMR"},400);
          if (!Number.isInteger(tier) || tier < 0 || tier > 22 || !Number.isInteger(division) || division < 0 || division > 3) return json({error:"Invalid rank information"},400);
          const safeSeason = typeof season === "string" && season.length > 0 && season.length <= 50 ? season : "Unknown season";
          statements.push(env.DB.prepare("INSERT INTO rank_peaks (player_id,playlist_id,peak_mmr,tier,division,season,first_recorded_at) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(player_id,playlist_id) DO UPDATE SET peak_mmr = excluded.peak_mmr, tier = excluded.tier, division = excluded.division, season = excluded.season, first_recorded_at = excluded.first_recorded_at WHERE excluded.peak_mmr > rank_peaks.peak_mmr").bind(player_id,playlist_id,mmr,tier,division,safeSeason,new Date().toISOString()));
        }
        try {
          const results = await env.DB.batch(statements);
          const changed = results.reduce((total,result) => total + (result.meta?.changes || 0),0);
          return json({success:true,records_received:records.length,changed});
        } catch(error) {return json({success:false,error:String(error)},500);}
      }
      return json({error:"Method not allowed"},405);
    }
    if (url.pathname === "/internal/history") {
      const expected = env.AUTH_BRIDGE_SECRET;
      if (!expected || request.headers.get("Authorization") !== "Bearer " + expected) return json({error:"Unauthorized"},401);
      try {
        if(request.method==="GET"){
          const player=url.searchParams.get("player_id");
          if(!player||player.length>200)return json({error:"Invalid player"},400);
          await ensureHistorySchema(env.DB);
          const result=await env.DB.prepare("SELECT playlist_id,mmr,observed_at,"+historyKeys.join(",")+" FROM mmr_history WHERE player_id=? ORDER BY observed_at DESC,id DESC LIMIT 10000").bind(player).all();
          return json({success:true,schema_version:2,history:historyEvents(result.results.reverse())});
        }
        if(request.method!=="POST")return json({error:"Method not allowed"},405);
        let body;try{body=await request.json();}catch{return json({error:"Invalid JSON"},400);}
        const {player_id,records,observed_at}=body||{};
        if(typeof player_id!=="string"||!player_id.length||player_id.length>200||!Number.isSafeInteger(observed_at)||Math.abs(Date.now()/1000-observed_at)>600||!Array.isArray(records)||records.length<1||records.length>3)return json({error:"Invalid snapshot"},400);
        const seen=new Set();let normalized;
        try{normalized=records.map(normalizeHistoryRecord);for(const rec of normalized){if(seen.has(rec.playlist_id))throw new Error("Duplicate playlist");seen.add(rec.playlist_id);}}catch(err){return json({error:err.message},400);}
        await ensureHistorySchema(env.DB);
        const results=await env.DB.batch(normalized.map(rec=>historyInsert(env.DB,player_id,rec,observed_at)));
        return json({success:true,schema_version:2,changed:results.reduce((n,r)=>n+(r.meta?.changes||0),0)});
      }catch(error){console.error("MMR history:",String(error));return json({error:"History unavailable"},500);}
    }
    if (url.pathname === "/") return json({status:"online",service:"Rocket League API"});
    if (url.pathname === "/test-db") {
      try {
        const result = await env.DB.prepare("SELECT name FROM sqlite_master WHERE type='table'").all();
        return json({success:true,tables:result.results});
      } catch(error) {return json({success:false,error:String(error)},500);}
    }
    if (url.pathname === "/add-player") {
      const name = url.searchParams.get("name");
      if (!name) return json({error:"Missing player name"},400);
      try {
        await env.DB.prepare("INSERT INTO players (platform,player_id,player_name) VALUES ('epic', ?, ?) ON CONFLICT(platform,player_id) DO UPDATE SET player_name = excluded.player_name").bind(name,name).run();
        return json({success:true,player:name});
      } catch(error) {return json({success:false,error:String(error)},500);}
    }
    if (url.pathname === "/players") {
      try {
        const result = await env.DB.prepare("SELECT * FROM players ORDER BY added_at DESC").all();
        return json({success:true,players:result.results});
      } catch(error) {return json({success:false,error:String(error)},500);}
    }
    return json({error:"Not found"},404);
  },
  async scheduled(event,env,ctx) {
    try {
      const response = await fetch("https://rocket-league-api.onrender.com/internal/collect-mmr", {
        method:"POST", headers:{Authorization:"Bearer "+env.AUTH_BRIDGE_SECRET}, signal:AbortSignal.timeout(55000)
      });
      if (!response.ok) throw new Error("Collector HTTP "+response.status);
      console.log("MMR collection completed");
    } catch(error) {console.error("MMR collection failed:",String(error));}
  }
};
