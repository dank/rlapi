import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';
const html=fs.readFileSync('cmd/server/web/index.html','utf8');
const js=fs.readFileSync('cmd/server/web/app.js','utf8');
const guard=html.match(/<script id="rlBootGuard">([\s\S]*?)<\/script>/)[1];
function fixture(debug=false){
 const listeners={},timers=new Map(),ids={},classes=new Set(debug?["debug-entry"]:[]);let n=0;
 function element(){return {classList:{add(){}},setAttribute(){},appendChild(){},prepend(){},style:{},disabled:true};}
 for(const key of ['loadingScreen','status','refresh'])ids[key]=element();
 const body=element(),window={addEventListener:(k,fn)=>listeners[k]=fn};
 const document={body,documentElement:{classList:{add:k=>classes.add(k),remove:k=>classes.delete(k),contains:k=>classes.has(k)}},getElementById:k=>ids[k],querySelector:()=>body,createElement:element,createTextNode:x=>x,dispatchEvent(){},addEventListener(){}};
 vm.runInNewContext(guard,{window,document,location:{search:''},URLSearchParams,performance:{now:()=>100},setTimeout:fn=>{timers.set(++n,fn);return n;},clearTimeout:id=>timers.delete(id),Event:class{},ErrorEvent:class{}});
 return {window,timers,classes,ids,listeners};
}
test('application and inline scripts parse',()=>{new vm.Script(js);for(const m of html.matchAll(/<script(?:\s[^>]*)?>([\s\S]*?)<\/script>/g))new vm.Script(m[1]);});
test('startup timeout reveals dashboard and enables refresh',()=>{const f=fixture();[...f.timers.values()][0]();assert.ok(f.classes.has('boot-recovered'));assert.equal(f.ids.refresh.disabled,false);assert.equal(f.window.rlBoot.state.recovered,true);});
test('normal completion cancels watchdog',()=>{const f=fixture();f.window.rlBoot.ready();assert.equal(f.timers.size,0);assert.equal(f.classes.size,0);});
test('app syntax or resource failure releases loader',()=>{const f=fixture();f.listeners.error({filename:'https://example.test/static/app.js?v=abc'});assert.ok(f.classes.has('boot-recovered'));});
test('required chart elements exist',()=>{for(const id of ['historySvg','historyMiniSvg','historyMiniWindow','historyZoomIn','historyZoomOut','historyLatest','loadingScreen','refresh'])assert.ok(html.includes('id="'+id+'"'),id);});

test('debug entry does not arm normal startup watchdog',()=>{const f=fixture(true);assert.equal(f.timers.size,0);assert.ok(f.classes.has('debug-entry'));});
test('all lab sections and controls are present',()=>{for(const tab of ['overview','rendering','server','timeline','tools','failures','device']){assert.ok(html.includes('data-perf-tab="'+tab+'"'));assert.ok(html.includes('data-perf-page="'+tab+'"'));}for(const id of ['perfFilter','perfFrameGraph','perfBudget','perfUpdated','perfLogin','perfWorkspace','perfBench','perfCopy','perfDownload'])assert.ok(html.includes('id="'+id+'"'),id);});

test('failure diagnostics controls exist',()=>{for(const id of ['perfStartup','perfHealth','perfLifecycle','perfFaults','perfSelfTest','perfIncident','perfStress','perfStopStress'])assert.ok(html.includes('id="'+id+'"'),id);});

test('functional diagnostic fields exist',()=>{for(const id of ['perfCritical','perfHealthScore','perfAPIHealth','perfDependencies','perfUIState','perfResources','perfAnalysis'])assert.ok(html.includes('id="'+id+'"'),id);});

test('controlled debugging tools are present',()=>{for(const id of ['perfInject','perfRestore','perfFunctionalRun','perfRecord','perfReplay','perfStopReplay','perfSafe','perfNormal','perfCleanup'])assert.ok(html.includes('id="'+id+'"'),id);assert.ok(js.includes('function skillsFetch'));assert.ok(js.includes('debug-safe'));});

test('an owner entry script failure leaves the protected page unrevealed',()=>{
 const f=fixture(true);
 f.listeners.error({filename:'https://example.test/static/app.js?v=abc'});
 assert.equal(f.window.rlBoot.state.recovered,false);
 assert.equal(f.classes.has('boot-recovered'),false);
});
