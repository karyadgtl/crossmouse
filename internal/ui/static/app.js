(function(){
const cookieName='crossmouse_ui';
const errorBox=document.getElementById('error');
let active='status';

function token(){
const part=document.cookie.split('; ').find(function(item){return item.startsWith(cookieName+'=')});
return part?decodeURIComponent(part.slice(cookieName.length+1)):'';
}

function showError(err){
errorBox.textContent=err&&err.message?err.message:String(err||'');
errorBox.hidden=false;
}

function clearError(){
errorBox.hidden=true;
errorBox.textContent='';
}

async function api(path,options){
const headers=Object.assign({'X-CrossMouse-Token':token()},(options&&options.headers)||{});
if(!headers['X-CrossMouse-Token'])throw new Error('Session token missing; reload the dashboard root page');
const response=await fetch(path,Object.assign({},options,{headers:headers}));
const data=await response.json().catch(function(){return {}});
if(!response.ok)throw new Error(data.error||(response.status+' '+response.statusText));
return data;
}

function text(id,value){
document.getElementById(id).textContent=value===undefined||value===null||value===''?'—':String(value);
}

function setView(next){
active=next;
document.querySelectorAll('#tabs button').forEach(function(button){button.classList.toggle('active',button.dataset.tab===next)});
document.querySelectorAll('.view').forEach(function(view){view.classList.toggle('active',view.id===next)});
clearError();
if(next==='config'&&!document.getElementById('config-text').value)refreshConfig().catch(showError);
if(next==='events')refreshLog().catch(showError);
if(next==='peers')refreshPeers().catch(showError);
if(next==='status')refreshStatus().catch(showError);
}

async function refreshStatus(){
const status=await api('/api/status');
text('device-id',status.device_id);
text('platform',status.platform);
text('layout-version',status.layout_version);
text('active-controller',status.active_controller);
text('link-state',status.link_state);
text('handoff-mode',status.handoff_mode);
text('handoff-target',status.handoff_target);
text('handoff-path',(status.handoff_path||[]).join(' → '));
text('connected-peers',status.connected_peers);
const monitors=document.getElementById('monitors');
monitors.replaceChildren();
if(!status.monitors||!status.monitors.length){
const item=document.createElement('li');item.textContent='None configured';monitors.appendChild(item);
}
status.monitors.forEach(function(monitor){
const item=document.createElement('li');
item.textContent=monitor.id+' @ '+monitor.x+','+monitor.y+' '+monitor.width+'×'+monitor.height+' (scale '+monitor.scale+', rotation '+monitor.rotation+')';
monitors.appendChild(item);
});
const peers=await api('/api/peers');
const select=document.getElementById('handoff-target-select');
const previous=select.value;
select.replaceChildren();
const connected=(peers.peers||[]).filter(function(peer){return peer.connected&&peer.device_id!==status.device_id});
if(!connected.length){
const option=document.createElement('option');option.value='';option.textContent='No connected peers';select.appendChild(option);
}else{
connected.forEach(function(peer){
const option=document.createElement('option');option.value=peer.device_id;option.textContent=peer.device_id;select.appendChild(option);
});
if(connected.some(function(peer){return peer.device_id===previous}))select.value=previous;
}
}

async function refreshPeers(){
const data=await api('/api/peers');
const body=document.getElementById('peers-body');
body.replaceChildren();
const peers=data.peers||[];
if(!peers.length){
const row=document.createElement('tr');const cell=document.createElement('td');
cell.colSpan=5;cell.textContent='No peers discovered';row.appendChild(cell);body.appendChild(row);
return;
}
peers.forEach(function(peer){
const row=document.createElement('tr');
[peer.device_id,peer.address||'—',(peer.connected?'connected'+(peer.outbound?' · outbound':''):(peer.discovered?'discovered':'known'))+'',String(peer.layout_version||'—'),peer.last_seen||'—'].forEach(function(value){
const cell=document.createElement('td');cell.textContent=value;row.appendChild(cell);
});
body.appendChild(row);
});
}

async function refreshConfig(){
const config=await api('/api/config');
const area=document.getElementById('config-text');
if(!area.dataset.dirty)area.value=JSON.stringify(config,null,2);
}

async function refreshLog(){
const data=await api('/api/log?limit=200');
document.getElementById('log-lines').textContent=(data.lines||[]).join('\n')||'No events yet';
}

async function saveConfig(){
const message=document.getElementById('config-message');
message.textContent='Saving…';
try{
await api('/api/config',{method:'POST',headers:{'Content-Type':'application/json'},body:document.getElementById('config-text').value});
message.textContent='Saved. Restart CrossMouse for identity, port, secret or layout changes.';
document.getElementById('config-text').dataset.dirty='';
clearError();
}catch(err){
message.textContent='Not saved';
showError(err);
}
}

async function requestHandoff(){
const deviceID=document.getElementById('handoff-target-select').value;
const message=document.getElementById('handoff-message');
if(!deviceID){message.textContent='Choose a connected peer';return}
message.textContent='Starting…';
try{
await api('/api/handoff',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({device_id:deviceID})});
message.textContent='Handoff started';
clearError();
}catch(err){
message.textContent='Handoff failed';
showError(err);
}
}

document.querySelectorAll('#tabs button').forEach(function(button){
button.addEventListener('click',function(){setView(button.dataset.tab)});
});
document.getElementById('config-text').addEventListener('input',function(){this.dataset.dirty='1'});
document.getElementById('config-save').addEventListener('click',saveConfig);
document.getElementById('handoff-button').addEventListener('click',requestHandoff);
setInterval(function(){
if(active==='status')refreshStatus().catch(showError);
if(active==='peers')refreshPeers().catch(showError);
if(active==='events')refreshLog().catch(showError);
},3000);
refreshStatus().catch(showError);
refreshPeers().catch(showError);
refreshLog().catch(showError);
refreshConfig().catch(showError);
})();
